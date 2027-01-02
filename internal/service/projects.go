package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tollwerk/lean-media/internal/tools"
	"github.com/tollwerk/lean-media/internal/work"
)

var projectName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// refusalTimeout bounds the time a request without a valid token takes.
const refusalTimeout = 5 * time.Second

// Token is the SHA-256 of a token and the project it belongs to.
type Token struct {
	Project string
	Hash    [sha256.Size]byte
}

// ParseTokens reads entries of the form <project>:<sha256>. The messages do not
// repeat the entry, which may hold a token by mistake.
func ParseTokens(entries []string) ([]Token, error) {
	tokens := make([]Token, 0, len(entries))
	owners := map[[sha256.Size]byte]string{}
	for i, entry := range entries {
		name, sum, _ := strings.Cut(strings.TrimSpace(entry), ":")
		if !projectName.MatchString(name) {
			return nil, fmt.Errorf("token %d: the project needs lowercase letters, digits and \"-\", at most 64", i+1)
		}
		raw, err := hex.DecodeString(sum)
		if err != nil || len(raw) != sha256.Size {
			return nil, fmt.Errorf("token %d of project %s: the part after \":\" is no SHA-256 in hex", i+1, name)
		}
		t := Token{Project: name, Hash: [sha256.Size]byte(raw)}
		if owner, ok := owners[t.Hash]; ok && owner != name {
			return nil, fmt.Errorf("token %d: projects %s and %s have the same token", i+1, owner, name)
		}
		owners[t.Hash] = name
		tokens = append(tokens, t)
	}

	return tokens, nil
}

// Projects shares one service among projects, each with a token and a store of
// its own. Their jobs take turns on the workers.
type Projects struct {
	// Service holds the tools, the log and the store the projects lie in; it has no roots.
	Service  *Service
	ready    chan struct{}
	byName   map[string]*Service
	Tokens   []Token
	services []*Service
	// MaxOriginalBytes bounds the originals of each project; zero means no limit.
	MaxOriginalBytes int64
	// UploadIdle is the longest time an upload may bring no data; zero means a minute.
	UploadIdle time.Duration
	next       int
	once       sync.Once
	mu         sync.Mutex
}

func (p *Projects) init() {
	p.once.Do(func() {
		p.Service.init()
		if p.UploadIdle <= 0 {
			p.UploadIdle = defaultUploadIdle
		}
		p.byName = map[string]*Service{}
		for _, t := range p.Tokens {
			if p.byName[t.Project] != nil {
				continue
			}
			s := &Service{
				Analyzer: p.Service.Analyzer, Optimizer: p.Service.Optimizer, Log: p.Service.Log.With("project", t.Project),
				Now: p.Service.Now, Store: p.Service.Store.Project(t.Project), QueueSize: p.Service.QueueSize,
				maxOriginalBytes: p.MaxOriginalBytes, uploads: true, uploadIdle: p.UploadIdle,
			}
			s.init()
			p.byName[t.Project] = s
			p.services = append(p.services, s)
		}
		room := 0
		for _, s := range p.services {
			room += cap(s.queue)
		}
		p.ready = make(chan struct{}, room)
		for _, s := range p.services {
			s.ready = p.ready
		}
	})
}

// Handler returns the HTTP interface. The token alone decides on the project,
// and it is checked before anything else of the request is read.
func (p *Projects) Handler(statuses []tools.Status) http.Handler {
	p.init()
	handlers := make(map[string]http.Handler, len(p.byName))
	for name, s := range p.byName {
		handlers[name] = s.Handler(statuses)
	}
	open := health(statuses)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			open(w, r)
			return
		}
		h := handlers[p.project(r)]
		if h == nil {
			p.Service.Log.Info("request without a valid token")
			// the server reads a part of the body before it answers: a stranger must not stall it
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(refusalTimeout))
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, "a valid token is required")
			return
		}
		h.ServeHTTP(w, r)
	})
}

// project returns the project of the token of a request, or "". It compares
// every hash, so the time does not tell which one fits.
func (p *Projects) project(r *http.Request) string {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return ""
	}
	scheme, token, _ := strings.Cut(values[0], " ")
	token = strings.TrimSpace(token)
	if !strings.EqualFold(scheme, "Bearer") || token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	name := ""
	for i := range p.Tokens {
		if subtle.ConstantTimeCompare(sum[:], p.Tokens[i].Hash[:]) == 1 {
			name = p.Tokens[i].Project
		}
	}

	return name
}

// Prepare does for every project what Service.Prepare does for one store.
func (p *Projects) Prepare() error {
	p.init()
	p.expire()
	for _, s := range p.services {
		if err := s.Prepare(); err != nil {
			return err
		}
	}

	return nil
}

// expire removes the expired data that belongs to no project with a token:
// that of former projects and of a former use with roots.
func (p *Projects) expire() {
	before := p.Service.Now().Add(-Retention)
	if err := p.Service.Store.Expire(before); err != nil {
		p.Service.Log.Error("expiry", "error", err)
	}
	known := make(map[string]bool, len(p.byName))
	for name := range p.byName {
		known[name] = true
	}
	expireAbandoned(p.Service.Store, known, before, p.Service.Log)
}

// Run works on the jobs of all projects with the given number of workers until
// the context ends. Prepare comes first.
func (p *Projects) Run(ctx context.Context, workers int) error {
	p.init()
	if len(p.services) == 0 {
		return errors.New("no project has a token")
	}
	var wg sync.WaitGroup
	wg.Go(func() { every(ctx, expiryInterval, p.expire) })
	for _, s := range p.services {
		wg.Go(func() { s.feed(ctx) })
		wg.Go(func() {
			every(ctx, expiryInterval, func() {
				s.expire()
				// an upload cut off by a quick restart was too young for Prepare
				if _, err := work.Sweep(s.Store.StagingDir(), ""); err != nil {
					s.Log.Error("leftovers", "error", err)
				}
			})
		})
		wg.Go(func() {
			every(ctx, originalInterval, func() { s.expireOriginals(s.Now().Add(-Retention)) })
		})
	}
	for range max(workers, 1) {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-p.ready:
					if s, id := p.turn(); s != nil {
						s.work(ctx, id)
					}
				}
			}
		})
	}
	wg.Wait()

	return nil
}

// turn takes the oldest job of the next project with a waiting one.
func (p *Projects) turn() (s *Service, id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.services {
		n := (p.next + i) % len(p.services)
		select {
		case id := <-p.services[n].queue:
			p.next = n + 1
			return p.services[n], id
		default:
		}
	}

	return nil, ""
}
