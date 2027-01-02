// Package service runs optimizations as stored jobs and offers them over HTTP.
package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tollwerk/lean-media/internal/analyze"
	"github.com/tollwerk/lean-media/internal/optimize"
	"github.com/tollwerk/lean-media/internal/recipe"
	"github.com/tollwerk/lean-media/internal/report"
	"github.com/tollwerk/lean-media/internal/store"
	"github.com/tollwerk/lean-media/internal/work"
)

const (
	// defaultQueueSize bounds the jobs waiting in memory.
	defaultQueueSize = 4096
	// Retention is the time a finished job, its result and the analysis of
	// its medium stay in the store unless the caller deletes them first.
	Retention = 24 * time.Hour
	// expiryInterval is the time between two checks for expired entries, and
	// originalInterval the one for uploaded files, whose limit is strict.
	expiryInterval   = time.Hour
	originalInterval = time.Minute
	// maxStarts is the number of starts after which a job that ended the
	// service each time fails.
	maxStarts = 3
	// largeImage is the number of pixels from which the service returns the
	// memory of the analysis before the tools start.
	largeImage = 4_000_000
	// tempPrefix starts the names of the working directories.
	tempPrefix = "lean-media-"
)

// Errors of Submit.
var (
	ErrForbidden = errors.New("path outside the roots")
	ErrQueueFull = errors.New("queue full")
	// ErrNoOriginal reports a medium the project has to upload first.
	ErrNoOriginal = errors.New("the file is missing, upload it first")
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
	// running counts the jobs at work on a medium, whose original stays meanwhile.
	running map[string]int
	// ready gets one entry for each job in the queue, if Projects shares the
	// workers among several services.
	ready chan struct{}
	Store store.Store
	// Roots are the directories whose files jobs may name, as ResolveRoots returns them.
	Roots   []string
	pending []store.Job
	// QueueSize bounds the jobs waiting in memory; zero means 4096.
	QueueSize int
	// maxOriginalBytes bounds the originals of a project, and reserved counts
	// the bytes of the uploads in progress.
	maxOriginalBytes int64
	reserved         int64
	uploadIdle       time.Duration
	// uploading counts the uploads in progress.
	uploading int
	// maxJobTime bounds the whole work on a job; zero means no limit.
	maxJobTime time.Duration
	once       sync.Once
	mu         sync.Mutex
	// submitting serializes Submit from the look for an unfinished job to the
	// new one, and every change of the set of originals with the start and end
	// of the jobs that need them.
	submitting sync.Mutex
	prepared   bool
	// uploads is true for a project: its media arrive as uploads, not as paths.
	uploads bool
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
		s.running = map[string]int{}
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
	if int64(m.Analysis.Width)*int64(m.Analysis.Height) >= largeImage {
		// the decoded image is garbage now, but would take its memory beside the tools
		debug.FreeOSMemory()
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
	if s.uploads {
		for i := range result.Errors {
			result.Errors[i].Message = s.redact(result.Errors[i].Message)
		}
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
	r, err := readRecipe(spec)
	if err != nil {
		return store.Job{}, err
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

	return s.accept(resolved, sum, &r, spec)
}

// readRecipe reads the recipe of a request; without one the default applies.
func readRecipe(spec json.RawMessage) (recipe.Recipe, error) {
	if len(spec) == 0 || bytes.Equal(spec, []byte("null")) {
		return recipe.Default(), nil
	}

	return recipe.Read(bytes.NewReader(spec))
}

// accept stores and queues the job for a medium, or returns the unfinished job
// that does the same. The path is empty for an uploaded medium.
func (s *Service) accept(path, sum string, r *recipe.Recipe, spec json.RawMessage) (store.Job, error) {
	s.submitting.Lock()
	defer s.submitting.Unlock()
	task := taskOf(path, sum, r.Hash())
	if j, ok := s.unfinishedJob(task); ok {
		return j, nil
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	now := s.now()
	j := store.Job{ID: hex.EncodeToString(id), Path: path, SHA256: sum, Recipe: r.Hash(), State: store.Queued, Created: now, Updated: now, Spec: spec}
	if s.uploads {
		if count, err := s.Store.JobCount(); err != nil {
			return store.Job{}, err
		} else if count >= maxProjectJobs {
			return store.Job{}, ErrQueueFull
		}
	}
	if s.Store.Touch(sum, j.Recipe, s.Now()) == nil {
		j.State = store.Done
		if s.uploads {
			// one job however often the project asks for the stored result
			name := sha256.Sum256([]byte(task))
			j.ID = hex.EncodeToString(name[:16])
			s.dropOriginal(sum)
		}
	} else if s.uploads && !s.Store.HasOriginal(sum) {
		return store.Job{}, ErrNoOriginal
	}
	if err := s.Store.PutJob(&j); err != nil {
		return store.Job{}, err
	}
	if j.State == store.Done {
		return j, nil
	}
	s.mark(j.ID, task)
	if s.enqueue(j.ID) {
		return j, nil
	}
	s.unmark(j.ID)
	if s.uploads {
		// the project repeats the request later: a failed job would be of no use
		return store.Job{}, errors.Join(ErrQueueFull, s.Store.RemoveJob(j.ID))
	}
	j.State, j.Error = store.Failed, ErrQueueFull.Error()
	if err := s.Store.PutJob(&j); err != nil {
		return store.Job{}, err
	}

	return j, ErrQueueFull
}

// enqueue puts a job into the queue, if there is room.
func (s *Service) enqueue(id string) bool {
	select {
	case s.queue <- id:
		s.announce()
		return true
	default:
		return false
	}
}

// announce tells shared workers of a job in the queue. It never blocks: ready
// has room for the jobs of every queue.
func (s *Service) announce() {
	if s.ready != nil {
		s.ready <- struct{}{}
	}
}

// Prepare checks that the store is writable, removes the leftovers of ended
// processes and the expired entries, and reads the unfinished jobs. serve calls
// it before it accepts requests, so no job is queued twice.
func (s *Service) Prepare() error {
	s.init()
	if err := s.Store.Writable(); err != nil {
		return err
	}
	for _, dir := range [][2]string{{s.Store.StagingDir(), ""}, {s.Analyzer.TempDir, tempPrefix}} {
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
	for i := range unfinished {
		j := &unfinished[i]
		task := taskOf(j.Path, j.SHA256, j.Recipe)
		if len(s.pending) == 0 {
			if !s.mark(j.ID, task) {
				continue // Submit queued it already
			}
			if s.enqueue(j.ID) {
				continue
			}
			s.unmark(j.ID)
		}
		// no room: it enters the queue later, but is known before the first request
		s.pending = append(s.pending, *j)
		s.mu.Lock()
		if s.unfinished[task] == "" {
			s.unfinished[task] = j.ID
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.prepared = true
	s.mu.Unlock()

	return nil
}

// expire removes the entries of the store older than the retention.
func (s *Service) expire() {
	before := s.Now().Add(-Retention)
	if err := s.Store.Expire(before); err != nil {
		s.Log.Error("expiry", "error", err)
	}
	if s.uploads {
		s.expireOriginals(before)
		return
	}
	expireAbandoned(s.Store, nil, before, s.Log)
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
	var wg sync.WaitGroup
	wg.Go(func() { s.feed(ctx) })
	wg.Go(func() { every(ctx, expiryInterval, s.expire) })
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

// feed queues the unfinished jobs Prepare had no room for. It waits for room,
// so none is lost.
func (s *Service) feed(ctx context.Context) {
	s.mu.Lock()
	pending := s.pending
	s.pending = nil
	s.mu.Unlock()
	for i := range pending {
		id := pending[i].ID
		if !s.mark(id, taskOf(pending[i].Path, pending[i].SHA256, pending[i].Recipe)) {
			continue // Submit queued it already
		}
		select {
		case s.queue <- id:
			s.announce()
		case <-ctx.Done():
			return
		}
	}
}

// every calls a function at an interval until the context ends.
func every(ctx context.Context, interval time.Duration, f func()) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			f()
		}
	}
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
	j, ok := s.begin(id)
	if !ok {
		return
	}
	path := j.Path
	r, err := readRecipe(j.Spec)
	if err == nil {
		if s.uploads {
			path, err = s.Store.OriginalPath(j.SHA256)
		} else {
			// the path is resolved again: its links may have changed since the job was queued
			_, err = s.Resolve(path)
		}
	}
	sha := j.SHA256
	if err == nil {
		var m analyze.Medium
		jobCtx, cancel := ctx, context.CancelFunc(func() {})
		if s.maxJobTime > 0 {
			jobCtx, cancel = context.WithTimeout(ctx, s.maxJobTime)
		}
		m, _, err = s.Process(jobCtx, path, &r)
		if err != nil && ctx.Err() == nil && jobCtx.Err() != nil {
			err = fmt.Errorf("the job took longer than %s", s.maxJobTime)
		}
		cancel()
		if err == nil && m.SHA256 != j.SHA256 {
			s.Log.Warn("file changed after the job was queued", "job", id, "path", path)
			j.SHA256 = m.SHA256
		}
	}
	if ctx.Err() != nil {
		// stopped: the job runs again after the restart
		j.State, j.Starts = store.Queued, j.Starts-1
		s.end(&j, sha)
		return
	}
	j.State, j.Updated = store.Done, s.now()
	if err != nil {
		j.State, j.Error = store.Failed, err.Error()
		if s.uploads {
			j.Error = s.redact(j.Error)
		}
		s.Log.Error("job failed", "job", id, "path", path, "error", err)
	}
	s.end(&j, sha)
}

// begin marks a queued job as running; it reports false if there is nothing to do.
func (s *Service) begin(id string) (store.Job, bool) {
	s.submitting.Lock()
	defer s.submitting.Unlock()
	if s.uploads {
		// without a pause between two jobs, no other check finds the original idle
		s.expireIdle(s.Now().Add(-Retention))
	}
	j, err := s.Store.Job(id)
	if err != nil {
		if s.uploads && errors.Is(err, store.ErrNotFound) {
			s.Log.Info("job went with its original", "job", id)
		} else {
			s.Log.Error("job lost", "job", id, "error", err)
		}
		s.unmark(id)
		return store.Job{}, false
	}
	if j.Finished() {
		// queued twice: by Submit and as unfinished job at the start
		s.unmark(id)
		return store.Job{}, false
	}
	if j.Starts >= maxStarts {
		j.State, j.Updated = store.Failed, s.now()
		j.Error = fmt.Sprintf("the service ended %d times while working on this job", j.Starts)
		s.Log.Error("job failed", "job", id, "path", j.Path, "error", j.Error)
		stored := s.putJob(&j)
		s.unmark(id)
		if stored {
			s.dropOriginal(j.SHA256)
		}
		return store.Job{}, false
	}
	// counted before the work: a crash leaves the count, an orderly stop takes it back
	j.State, j.Updated, j.Starts = store.Running, s.now(), j.Starts+1
	if err = s.Store.PutJob(&j); err != nil {
		s.Log.Error("job not stored", "job", id, "error", err)
		s.unmark(id)
		return store.Job{}, false
	}
	s.running[j.SHA256]++

	return j, true
}

// end stores the outcome of a job. sha is the medium the job was queued for.
func (s *Service) end(j *store.Job, sha string) {
	s.submitting.Lock()
	defer s.submitting.Unlock()
	stored := s.putJob(j)
	s.unmark(j.ID)
	s.running[sha]--
	if s.running[sha] <= 0 {
		delete(s.running, sha)
	}
	if stored && j.Finished() {
		// a job that is not stored runs again after a restart and needs the file
		s.dropOriginal(sha)
	}
	if s.uploads {
		s.expireIdle(s.Now().Add(-Retention))
	}
}

// putJob stores a job; it logs a failure and reports it.
func (s *Service) putJob(j *store.Job) bool {
	err := s.Store.PutJob(j)
	if err != nil {
		s.Log.Error("job not stored", "job", j.ID, "error", err)
	}

	return err == nil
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
