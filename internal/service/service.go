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
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/analyze"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/optimize"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/recipe"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/store"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/work"
)

const (
	// defaultQueueSize bounds the jobs waiting in memory.
	defaultQueueSize = 4096
	// Retention is the time a finished job, its result and the analysis of
	// its medium stay in the store unless the caller deletes them first.
	Retention = 24 * time.Hour
	// expiryInterval is the time between two checks for expired entries.
	expiryInterval = time.Hour
	// maxStarts is the number of starts after which a job that ended the
	// service each time fails.
	maxStarts = 3
)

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
	// queued holds the unfinished jobs with the task of each, and
	// unfinished the job that does a task, so that no second one waits for it.
	queued     map[string]string
	unfinished map[string]string
	locks      map[string]*keyLock
	Store      store.Store
	// Roots are the directories whose files jobs may name, as ResolveRoots returns them.
	Roots   []string
	pending []store.Job
	// QueueSize bounds the jobs waiting in memory; zero means 4096.
	QueueSize int
	once      sync.Once
	mu        sync.Mutex
	// submitting serializes Submit from the look for an unfinished job to the new one.
	submitting sync.Mutex
	prepared   bool
}

func (s *Service) init() {
	s.once.Do(func() {
		size := s.QueueSize
		if size <= 0 {
			size = defaultQueueSize
		}
		s.queue = make(chan string, size)
		s.queued = map[string]string{}
		s.unfinished = map[string]string{}
		s.locks = map[string]*keyLock{}
		if s.Now == nil {
			s.Now = time.Now
		}
		if s.Log == nil {
			s.Log = slog.Default()
		}
		if len(s.Roots) > 0 && s.Analyzer.Open == nil {
			s.Analyzer.Open = s.open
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
// and returns the result; a stored result is returned without new work. The
// returned medium is closed.
func (s *Service) Process(ctx context.Context, path string, r *recipe.Recipe) (analyze.Medium, report.Result, error) {
	s.init()
	m, err := s.Analyzer.Analyze(ctx, path)
	if err != nil {
		return analyze.Medium{}, report.Result{}, err
	}
	defer func() { _ = m.Close() }()
	if verifyErr := s.verify(path, &m); verifyErr != nil {
		return analyze.Medium{}, report.Result{}, verifyErr
	}
	stored := &store.Medium{SHA256: m.SHA256, File: m.File, Analysis: m.Analysis}
	if putErr := s.Store.PutMedium(stored); putErr != nil {
		return m, report.Result{}, putErr
	}
	hash := r.Hash()
	defer s.lock(m.SHA256 + hash)()
	if result, storeErr := s.Store.Result(m.SHA256, hash); storeErr == nil {
		return m, result, s.Store.Touch(m.SHA256, hash, s.Now())
	}
	staging, err := work.New(s.Store.StagingDir(), "")
	if err != nil {
		return m, report.Result{}, err
	}
	defer func() { _ = staging.Close() }()
	result, err := s.Optimizer.Optimize(ctx, &m, r, staging.Path)
	if err == nil {
		err = s.verify(path, &m)
	}
	if err == nil {
		result, err = s.Store.Install(m.SHA256, &result, staging.Path)
	}
	if err == nil {
		// a deletion of the last other result may have taken the analysis meanwhile
		err = s.Store.PutMedium(stored)
	}
	if err != nil {
		return m, report.Result{}, fmt.Errorf("process: %w", err)
	}

	return m, result, nil
}

// Delete removes a result with its files and jobs, and the analysis of its
// medium once no result is left.
func (s *Service) Delete(sha, recipeHash string) error {
	s.init()
	defer s.lock(sha + recipeHash)()

	return s.Store.DeleteResult(sha, recipeHash)
}

// Resolve cleans a path, follows its links and checks that it lies below a root.
func (s *Service) Resolve(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: %q is not absolute", ErrForbidden, path)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("%w: %s is missing", ErrForbidden, path)
	}
	if _, _, ok := s.below(resolved); ok {
		return resolved, nil
	}

	return "", fmt.Errorf("%w: %s leads to %s", ErrForbidden, path, resolved)
}

// below returns the root a resolved path lies below and the path relative to it.
func (s *Service) below(resolved string) (root, rel string, ok bool) {
	for _, root := range s.Roots {
		rel, err := filepath.Rel(root, resolved)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return root, rel, true
		}
	}

	return "", "", false
}

// open opens a resolved path through its root, so a link swapped in after
// Resolve cannot lead outside, and without waiting on a named pipe.
func (s *Service) open(resolved string) (*os.File, error) {
	root, rel, ok := s.below(resolved)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrForbidden, resolved)
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open root: %w", err)
	}
	defer func() { _ = r.Close() }()
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s: %w", ErrForbidden, resolved, err)
	}

	return f, err
}

// Submit stores a job for a file and queues it, unless its result exists. An
// unfinished job for the same file, content and recipe is returned instead of a
// second one: the caller would wait for the whole queue behind the first.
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
	f, err := s.open(resolved)
	if err != nil {
		return store.Job{}, err
	}
	defer func() { _ = f.Close() }()
	if _, err = analyze.Check(f, s.Analyzer.MaxBytes); err != nil {
		return store.Job{}, err
	}
	sum, err := analyze.HashFile(f)
	if err != nil {
		return store.Job{}, err
	}
	s.submitting.Lock()
	defer s.submitting.Unlock()
	task := taskOf(resolved, sum, r.Hash())
	if j, ok := s.unfinishedJob(task); ok {
		return j, nil
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	now := s.now()
	j := store.Job{ID: hex.EncodeToString(id), Path: resolved, SHA256: sum, Recipe: r.Hash(), State: store.Queued, Created: now, Updated: now, Spec: spec}
	if s.Store.Touch(sum, j.Recipe, s.Now()) == nil {
		j.State = store.Done
	}
	if err := s.Store.PutJob(&j); err != nil {
		return store.Job{}, err
	}
	if j.State == store.Queued {
		s.mark(j.ID, task)
		select {
		case s.queue <- j.ID:
		default:
			s.unmark(j.ID)
			j.State, j.Error = store.Failed, ErrQueueFull.Error()
			if err := s.Store.PutJob(&j); err != nil {
				return store.Job{}, err
			}

			return j, ErrQueueFull
		}
	}

	return j, nil
}

// Prepare checks that the store is writable, removes the leftovers of ended
// processes and the expired entries, and reads the unfinished jobs. serve calls
// it before it accepts requests, so no job is queued twice.
func (s *Service) Prepare() error {
	s.init()
	if err := s.Store.Writable(); err != nil {
		return err
	}
	for _, dir := range [][2]string{{s.Store.StagingDir(), ""}, {s.Analyzer.TempDir, "lean-media-"}} {
		parent := dir[0]
		if parent == "" {
			parent = os.TempDir()
		}
		if n, err := work.Sweep(parent, dir[1]); err != nil || n > 0 {
			s.Log.Info("removed what an ended process left", "dir", parent, "count", n, "error", err)
		}
	}
	s.expire()
	unfinished, err := s.Store.Unfinished()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prepared = true
	for i := range unfinished {
		j := &unfinished[i]
		s.pending = append(s.pending, *j)
		// known before the first request, although the job enters the queue later
		if task := taskOf(j.Path, j.SHA256, j.Recipe); s.unfinished[task] == "" {
			s.unfinished[task] = j.ID
		}
	}

	return nil
}

// expire removes the entries of the store older than the retention.
func (s *Service) expire() {
	if err := s.Store.Expire(s.Now().Add(-Retention)); err != nil {
		s.Log.Error("expiry", "error", err)
	}
}

// Run queues the unfinished jobs of the store and works on the queue with
// the given number of workers until the context ends. It removes expired
// entries of the store every hour.
func (s *Service) Run(ctx context.Context, workers int) error {
	s.init()
	s.mu.Lock()
	prepared := s.prepared
	s.mu.Unlock()
	if !prepared {
		if err := s.Prepare(); err != nil {
			return err
		}
	}
	s.mu.Lock()
	pending := s.pending
	s.pending = nil
	s.mu.Unlock()
	var wg sync.WaitGroup
	wg.Go(func() {
		// waits for room in the queue, so no unfinished job is lost
		for i := range pending {
			id := pending[i].ID
			if !s.mark(id, taskOf(pending[i].Path, pending[i].SHA256, pending[i].Recipe)) {
				continue // Submit queued it already
			}
			select {
			case s.queue <- id:
			case <-ctx.Done():
				return
			}
		}
	})
	wg.Go(func() {
		tick := time.NewTicker(expiryInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				s.expire()
			}
		}
	})
	for range max(workers, 1) {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case id := <-s.queue:
					s.work(ctx, id)
				}
			}
		})
	}
	wg.Wait()

	return nil
}

// taskOf names what a job does: one recipe for one content at one path. The
// path counts, as another copy of the content may outlive this one.
func taskOf(path, sha, recipeHash string) string {
	return sha + recipeHash + path
}

// unfinishedJob returns the queued or running job that does a task.
func (s *Service) unfinishedJob(task string) (store.Job, bool) {
	s.mu.Lock()
	id := s.unfinished[task]
	s.mu.Unlock()
	if id == "" {
		return store.Job{}, false
	}
	j, err := s.Store.Job(id)
	if err == nil && (j.State == store.Queued || j.State == store.Running) {
		return j, true
	}
	// ended meanwhile, or its file is gone: the new job takes its place
	s.mu.Lock()
	delete(s.unfinished, task)
	s.mu.Unlock()

	return store.Job{}, false
}

// mark notes a job as queued; it reports false if it is queued already.
func (s *Service) mark(id, task string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.queued[id]; ok {
		return false
	}
	s.queued[id] = task
	if s.unfinished[task] == "" {
		s.unfinished[task] = id
	}

	return true
}

func (s *Service) unmark(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task := s.queued[id]; s.unfinished[task] == id {
		delete(s.unfinished, task)
	}
	delete(s.queued, id)
}

// work runs one job and stores its outcome.
func (s *Service) work(ctx context.Context, id string) {
	defer s.unmark(id)
	j, err := s.Store.Job(id)
	if err != nil {
		s.Log.Error("job lost", "job", id, "error", err)
		return
	}
	if j.State == store.Done || j.State == store.Failed {
		// queued twice: by Submit and as unfinished job at the start
		return
	}
	if j.Starts >= maxStarts {
		j.State, j.Updated = store.Failed, s.now()
		j.Error = fmt.Sprintf("the service ended %d times while working on this job", j.Starts)
		s.Log.Error("job failed", "job", id, "path", j.Path, "error", j.Error)
		s.putJob(&j)
		return
	}
	// counted before the work: a crash leaves the count, an orderly stop takes it back
	j.State, j.Updated, j.Starts = store.Running, s.now(), j.Starts+1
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
		// stopped: the job runs again after the restart
		j.State, j.Starts = store.Queued, j.Starts-1
		s.putJob(&j)
		return
	}
	j.State, j.Updated = store.Done, s.now()
	if err != nil {
		j.State, j.Error = store.Failed, err.Error()
		s.Log.Error("job failed", "job", id, "path", j.Path, "error", err)
	}
	s.putJob(&j)
}

// putJob stores a job and logs a failure.
func (s *Service) putJob(j *store.Job) {
	if err := s.Store.PutJob(j); err != nil {
		s.Log.Error("job not stored", "job", j.ID, "error", err)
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
