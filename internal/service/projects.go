package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tollwerk/lean-media/internal/tools"
	"github.com/tollwerk/lean-media/internal/work"
)

var projectName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// refusalTimeout bounds the time a request without a valid token takes.
const refusalTimeout = 2 * time.Second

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
			// not the name either: a token without a project looks like one
			return nil, fmt.Errorf("token %d: the part after \":\" is no SHA-256 in hex", i+1)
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
	refusedAt time.Time
	// Service holds the tools, the log and the store the projects lie in; it has no roots.
	Service  *Service
	ready    chan struct{}
	byName   map[string]*Service
	Tokens   []Token
	services []*Service
	// MaxOriginalBytes bounds the originals and the results of each project; zero means no limit.
	MaxOriginalBytes int64
	// UploadIdle is the longest time an upload may bring no data; zero means a minute.
	UploadIdle time.Duration
	// HoldRetry is the pause before jobs held back are looked at again; zero means 5 seconds.
	HoldRetry time.Duration
	refused   int
	next      int
	once      sync.Once
	mu        sync.Mutex
}

func (p *Projects) init() {
	p.once.Do(func() {
		p.Service.init()
		if p.UploadIdle <= 0 {
			p.UploadIdle = defaultUploadIdle
		}
		if p.HoldRetry <= 0 {
			p.HoldRetry = 5 * time.Second
		}
		p.byName = map[string]*Service{}
		for _, t := range p.Tokens {
			if p.byName[t.Project] != nil {
				continue
			}
			s := &Service{
				Analyzer: p.Service.Analyzer, Optimizer: p.Service.Optimizer, Log: p.Service.Log.With("project", t.Project),
				Now: p.Service.Now, Store: p.Service.Store.Project(t.Project), QueueSize: p.Service.QueueSize,
				maxOriginalBytes: p.MaxOriginalBytes, uploads: true, uploadIdle: p.UploadIdle, maxJobTime: maxJobTime,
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
		control := http.NewResponseController(w)
		if r.ContentLength != 0 {
			// the server reads what is left of a body before it answers; an upload sets its own limits
			_ = control.SetReadDeadline(time.Now().Add(requestTimeout))
		}
		_ = control.SetWriteDeadline(time.Time{})
		w = &patientWriter{ResponseWriter: w, control: control}
		if r.URL.Path == "/health" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			open(w, r)
			return
		}
		h := handlers[p.project(r)]
		if h == nil {
			p.logRefusal()
			if r.ContentLength != 0 {
				_ = control.SetReadDeadline(time.Now().Add(refusalTimeout))
			}
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, "a valid token is required")
			return
		}
		h.ServeHTTP(w, r)
	})
}

// patientWriter gives every part of an answer its own time, so a large file may
// take long, but a caller that stops reading does not hold it open.
type patientWriter struct {
	http.ResponseWriter
	control *http.ResponseController
}

func (w *patientWriter) WriteHeader(status int) {
	_ = w.control.SetWriteDeadline(time.Now().Add(downloadTimeout))
	w.ResponseWriter.WriteHeader(status)
}

func (w *patientWriter) Write(data []byte) (int, error) {
	_ = w.control.SetWriteDeadline(time.Now().Add(downloadTimeout))

	return w.ResponseWriter.Write(data)
}

// Unwrap lets a ResponseController reach the connection.
func (w *patientWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// logRefusal counts the requests without a valid token and logs them at most
// once a minute, so a stranger cannot fill the log.
func (p *Projects) logRefusal() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refused++
	if now := time.Now(); now.Sub(p.refusedAt) >= time.Minute {
		p.Service.Log.Info("requests without a valid token", "count", p.refused)
		p.refused, p.refusedAt = 0, now
	}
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
	_, sweepErr := work.Sweep(p.Service.Store.StagingDir(), "")
	if err := errors.Join(sweepErr, p.Service.Store.ExpireAbandoned(before)); err != nil {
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
	wg.Go(func() { every(ctx, originalInterval, p.sweep) })
	for _, s := range p.services {
		wg.Go(func() { s.feed(ctx) })
		wg.Go(func() { every(ctx, expiryInterval, s.expire) })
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
					s, id, held := p.turn()
					if s != nil {
						s.work(ctx, id)
					} else if held {
						time.AfterFunc(p.HoldRetry, func() { p.ready <- struct{}{} })
					}
				}
			}
		})
	}
	wg.Wait()

	return nil
}

// sweep removes what ended processes left. After a quick restart it was too
// young for Prepare.
func (p *Projects) sweep() {
	dirs := make([][2]string, 1, 1+len(p.services))
	dirs[0] = [2]string{p.Service.Analyzer.TempDir, tempPrefix}
	if dirs[0][0] == "" {
		dirs[0][0] = os.TempDir()
	}
	for _, s := range p.services {
		dirs = append(dirs, [2]string{s.Store.StagingDir(), ""})
	}
	for _, dir := range dirs {
		if _, err := work.Sweep(dir[0], dir[1]); err != nil {
			p.Service.Log.Error("leftovers", "error", err)
		}
	}
}

// turn takes the oldest job of the next project with a waiting one. held is
// true if only projects without room for results have waiting jobs.
func (p *Projects) turn() (s *Service, id string, held bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.services {
		n := (p.next + i) % len(p.services)
		if len(p.services[n].queue) == 0 {
			continue
		}
		if p.services[n].full() {
			held = true
			continue
		}
		select {
		case id := <-p.services[n].queue:
			p.next = n + 1
			return p.services[n], id, false
		default:
		}
	}

	return nil, "", held
}
