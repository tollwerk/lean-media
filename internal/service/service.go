// Package service runs optimizations as stored jobs and offers them over HTTP.
package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/analyze"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/optimize"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/recipe"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/store"
)

// defaultQueueSize bounds the jobs waiting in memory.
const defaultQueueSize = 4096

// Errors of Submit.
var (
	ErrForbidden = errors.New("path outside the roots")
	ErrQueueFull = errors.New("queue full")
)

// Service processes media into the store.
type Service struct {
	Analyzer  *analyze.Analyzer
	Optimizer *optimize.Optimizer
	Log       *slog.Logger
	Now       func() time.Time
	queue     chan string
	locks     map[string]*keyLock
	Store     store.Store
	// Roots are the directories whose files jobs may name, as ResolveRoots returns them.
	Roots []string
	// QueueSize bounds the jobs waiting in memory; zero means 4096.
	QueueSize int
	once      sync.Once
	mu        sync.Mutex
}

func (s *Service) init() {
	s.once.Do(func() {
		size := s.QueueSize
		if size <= 0 {
			size = defaultQueueSize
		}
		s.queue = make(chan string, size)
		s.locks = map[string]*keyLock{}
		if s.Now == nil {
			s.Now = time.Now
		}
		if s.Log == nil {
			s.Log = slog.Default()
		}
	})
}

func (s *Service) now() string {
	return s.Now().UTC().Format(time.RFC3339)
}

// keyLock is the lock of one medium and recipe with the number of its users.
type keyLock struct {
	sync.Mutex
	users int
}

// lock serializes the work on one medium and recipe; the last user removes
// the lock again.
func (s *Service) lock(key string) func() {
	s.mu.Lock()
	l, ok := s.locks[key]
	if !ok {
		l = &keyLock{}
		s.locks[key] = l
	}
	l.users++
	s.mu.Unlock()
	l.Lock()

	return func() {
		l.Unlock()
		s.mu.Lock()
		l.users--
		if l.users == 0 {
			delete(s.locks, key)
		}
		s.mu.Unlock()
	}
}

// verify checks that the path still names the analyzed file and, in the
// service, still resolves to itself below a root.
func (s *Service) verify(path string, m *analyze.Medium) error {
	if len(s.Roots) > 0 {
		resolved, err := s.Resolve(path)
		if err != nil {
			return err
		}
		if resolved != path {
			return fmt.Errorf("%w: %s now leads to %s", analyze.ErrChanged, path, resolved)
		}
	}

	return m.Unchanged()
}

// Process analyzes a medium, stores the analysis and the result of the recipe
// and returns the result; a stored result is returned without new work.
func (s *Service) Process(ctx context.Context, path string, r *recipe.Recipe) (analyze.Medium, report.Result, error) {
	s.init()
	m, err := s.Analyzer.Analyze(ctx, path)
	if err == nil {
		err = s.verify(path, &m)
	}
	if err != nil {
		return analyze.Medium{}, report.Result{}, err
	}
	if putErr := s.Store.PutMedium(&store.Medium{SHA256: m.SHA256, File: m.File, Analysis: m.Analysis}); putErr != nil {
		return m, report.Result{}, putErr
	}
	hash := r.Hash()
	defer s.lock(m.SHA256 + hash)()
	if stored, storeErr := s.Store.Result(m.SHA256, hash); storeErr == nil {
		return m, stored, nil
	}
	dir, err := s.Store.ResultDir(m.SHA256, hash)
	if err != nil {
		return m, report.Result{}, err
	}
	staged := dir + ".staged"
	_ = os.RemoveAll(staged)
	result, err := s.Optimizer.Optimize(ctx, &m, r, staged)
	if err == nil {
		err = s.verify(path, &m)
	}
	if err == nil {
		_ = os.RemoveAll(dir)
		err = os.Rename(staged, dir)
	}
	if err == nil {
		err = s.Store.PutResult(m.SHA256, &result)
	}
	if err != nil {
		_ = os.RemoveAll(staged)
		return m, report.Result{}, fmt.Errorf("process: %w", err)
	}

	return m, result, nil
}

// Resolve cleans a path, follows its links and checks that it lies below a root.
func (s *Service) Resolve(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: %q is not absolute", ErrForbidden, path)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		// one answer for missing and outside: it reveals nothing about files outside the roots
		return "", fmt.Errorf("%w: %s is missing or not below a root", ErrForbidden, path)
	}
	for _, root := range s.Roots {
		rel, err := filepath.Rel(root, resolved)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return resolved, nil
		}
	}

	return "", fmt.Errorf("%w: %s", ErrForbidden, path)
}

// Submit stores a job for a file and queues it, unless its result exists.
func (s *Service) Submit(path string, spec json.RawMessage) (store.Job, error) {
	s.init()
	resolved, err := s.Resolve(path)
	if err != nil {
		return store.Job{}, err
	}
	r := recipe.Default()
	if len(spec) > 0 && !bytes.Equal(spec, []byte("null")) {
		if r, err = recipe.Read(bytes.NewReader(spec)); err != nil {
			return store.Job{}, err
		}
	}
	if info, statErr := os.Stat(resolved); statErr == nil && s.Analyzer.MaxBytes > 0 && info.Size() > s.Analyzer.MaxBytes {
		return store.Job{}, fmt.Errorf("%w: %d bytes", analyze.ErrTooLarge, info.Size())
	}
	sum, err := analyze.Hash(resolved)
	if err != nil {
		return store.Job{}, err
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	now := s.now()
	j := store.Job{ID: hex.EncodeToString(id), Path: resolved, SHA256: sum, Recipe: r.Hash(), State: store.Queued, Created: now, Updated: now, Spec: spec}
	if _, err := s.Store.Result(sum, j.Recipe); err == nil {
		j.State = store.Done
	}
	if err := s.Store.PutJob(&j); err != nil {
		return store.Job{}, err
	}
	if j.State == store.Queued {
		select {
		case s.queue <- j.ID:
		default:
			j.State, j.Error = store.Failed, ErrQueueFull.Error()
			if err := s.Store.PutJob(&j); err != nil {
				return store.Job{}, err
			}

			return j, ErrQueueFull
		}
	}

	return j, nil
}

// Run queues the unfinished jobs of the store and works on the queue with
// the given number of workers until the context ends.
func (s *Service) Run(ctx context.Context, workers int) error {
	s.init()
	unfinished, err := s.Store.Unfinished()
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		// waits for room in the queue, so no unfinished job is lost
		defer wg.Done()
		for i := range unfinished {
			select {
			case s.queue <- unfinished[i].ID:
			case <-ctx.Done():
				return
			}
		}
	}()
	for range max(workers, 1) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case id := <-s.queue:
					s.work(ctx, id)
				}
			}
		}()
	}
	wg.Wait()

	return nil
}

// work runs one job and stores its outcome.
func (s *Service) work(ctx context.Context, id string) {
	j, err := s.Store.Job(id)
	if err != nil {
		s.Log.Error("job lost", "job", id, "error", err)
		return
	}
	j.State, j.Updated = store.Running, s.now()
	if err = s.Store.PutJob(&j); err != nil {
		s.Log.Error("job not stored", "job", id, "error", err)
		return
	}
	r := recipe.Default()
	if len(j.Spec) > 0 && !bytes.Equal(j.Spec, []byte("null")) {
		r, err = recipe.Read(bytes.NewReader(j.Spec))
	}
	if err == nil {
		// the path is resolved again: its links may have changed since the job was queued
		_, err = s.Resolve(j.Path)
	}
	if err == nil {
		var m analyze.Medium
		m, _, err = s.Process(ctx, j.Path, &r)
		if err == nil && m.SHA256 != j.SHA256 {
			s.Log.Warn("file changed after the job was queued", "job", id, "path", j.Path)
			j.SHA256 = m.SHA256
		}
	}
	if ctx.Err() != nil {
		// stopped: the job stays running and runs again after the restart
		return
	}
	j.State, j.Updated = store.Done, s.now()
	if err != nil {
		j.State, j.Error = store.Failed, err.Error()
		s.Log.Error("job failed", "job", id, "path", j.Path, "error", err)
	}
	if err := s.Store.PutJob(&j); err != nil {
		s.Log.Error("job not stored", "job", id, "error", err)
	}
}

// ResolveRoots makes the roots absolute and follows their links.
func ResolveRoots(dirs []string) ([]string, error) {
	roots := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d == "" {
			return nil, errors.New("root: an empty entry would allow the working directory")
		}
		abs, err := filepath.Abs(d)
		if err != nil {
			return nil, fmt.Errorf("root %s: %w", d, err)
		}
		resolved, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return nil, fmt.Errorf("root %s: %w", d, err)
		}
		roots = append(roots, resolved)
	}

	return roots, nil
}
