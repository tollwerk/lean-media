// Package store keeps analyses, results and produced files on disk:
//
//	media/<sha256>/medium.json                  file and analysis
//	media/<sha256>/results/<recipe>/result.json result of one recipe
//	media/<sha256>/results/<recipe>/<file>      produced files
//	jobs/<id>.json                              jobs of the service
//	staging/<unique>/                           a result or an upload until it is complete
//	originals/<sha256>/original                 uploaded file of a project
//	projects/<name>/                            store of a project, with the directories above
//
// A result appears in one rename, complete with its result.json, so two
// processes on the same store never see or remove half of one.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/tollwerk/lean-media/internal/report"
)

const (
	mediumFile = "medium.json"
	resultFile = "result.json"
	dirMode    = 0o750
	fileMode   = 0o600
	// temporary starts the name of a file that is being written.
	temporary = ".tmp-"
)

// ErrNotFound reports a medium, result, file or job the store does not hold.
var ErrNotFound = errors.New("not found")

var (
	hexName  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	jobName  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	fileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// Store is a directory of analyses, results and jobs.
type Store struct {
	Dir string
}

// Medium is the stored analysis of a medium.
type Medium struct {
	SHA256   string          `json:"sha256"`
	File     report.File     `json:"file"`
	Analysis report.Analysis `json:"analysis"`
}

func (s Store) mediumDir(sha string) (string, error) {
	if !hexName.MatchString(sha) {
		return "", fmt.Errorf("medium %q: %w", sha, ErrNotFound)
	}

	return filepath.Join(s.Dir, "media", sha), nil
}

// ResultDir returns the directory of the files of one recipe; the caller creates it.
func (s Store) ResultDir(sha, recipe string) (string, error) {
	dir, err := s.mediumDir(sha)
	if err != nil {
		return "", err
	}
	if !hexName.MatchString(recipe) {
		return "", fmt.Errorf("recipe %q: %w", recipe, ErrNotFound)
	}

	return filepath.Join(dir, "results", recipe), nil
}

// PutMedium stores the analysis of a medium.
func (s Store) PutMedium(m *Medium) error {
	dir, err := s.mediumDir(m.SHA256)
	if err != nil {
		return err
	}

	return writeJSON(filepath.Join(dir, mediumFile), m)
}

// Medium returns a stored analysis.
func (s Store) Medium(sha string) (Medium, error) {
	var m Medium
	dir, err := s.mediumDir(sha)
	if err != nil {
		return m, err
	}

	err = readJSON(filepath.Join(dir, mediumFile), &m)

	return m, err
}

// StagingDir returns the directory for results under construction. It lies
// in the store, so a complete result moves into place with one rename.
func (s Store) StagingDir() string {
	return filepath.Join(s.Dir, "staging")
}

// Install moves a complete result from its staging directory into place,
// with its result.json. If another process installed the same result first,
// that one stays and is returned; the staging directory is then left to its
// owner to remove.
func (s Store) Install(sha string, r *report.Result, staged string) (report.Result, error) {
	dir, err := s.ResultDir(sha, r.Recipe)
	if err != nil {
		return report.Result{}, err
	}
	if err := writeJSON(filepath.Join(staged, resultFile), r); err != nil {
		return report.Result{}, err
	}
	if err := os.MkdirAll(filepath.Dir(dir), dirMode); err != nil {
		return report.Result{}, fmt.Errorf("store: %w", err)
	}
	if err := os.Rename(staged, dir); err != nil {
		if existing, readErr := s.Result(sha, r.Recipe); readErr == nil {
			return existing, nil
		}
		// a directory without result.json is no result: replace it
		_ = os.RemoveAll(dir)
		if err := os.Rename(staged, dir); err != nil {
			return report.Result{}, fmt.Errorf("store: %w", err)
		}
	}

	return *r, nil
}

// Touch starts the retention of a stored result again, for a job that
// returns it without new work.
func (s Store) Touch(sha, recipe string, now time.Time) error {
	dir, err := s.ResultDir(sha, recipe)
	if err != nil {
		return err
	}
	if err := os.Chtimes(filepath.Join(dir, resultFile), now, now); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("result %s: %w", recipe, ErrNotFound)
		}
		return fmt.Errorf("store: %w", err)
	}

	return nil
}

// DeleteResult removes a result with its files and the finished jobs that
// produced or returned it. When the medium has no result left, its analysis
// goes as well.
func (s Store) DeleteResult(sha, recipe string) error {
	dir, err := s.ResultDir(sha, recipe)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(filepath.Join(dir, resultFile)); statErr != nil {
		return fmt.Errorf("result %s: %w", recipe, ErrNotFound)
	}
	if removeErr := os.RemoveAll(dir); removeErr != nil {
		return fmt.Errorf("store: %w", removeErr)
	}
	err = s.eachJob(func(j *Job) error {
		if j.SHA256 == sha && j.Recipe == recipe && j.Finished() {
			return s.RemoveJob(j.ID)
		}

		return nil
	})
	if err != nil {
		return err
	}

	return s.removeBareMedium(sha)
}

// removeBareMedium removes the analysis of a medium without results; a
// medium with results stays.
func (s Store) removeBareMedium(sha string) error {
	dir, err := s.mediumDir(sha)
	if err != nil {
		return err
	}
	results, err := os.ReadDir(filepath.Join(dir, "results"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("store: %w", err)
	}
	if len(results) > 0 {
		return nil
	}
	_ = os.Remove(filepath.Join(dir, "results"))
	if err := os.Remove(filepath.Join(dir, mediumFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("store: %w", err)
	}
	_ = os.Remove(dir)

	return nil
}

// Expire removes the entries untouched since before: finished jobs, results
// and the analyses of media without results.
func (s Store) Expire(before time.Time) error {
	return s.expire(before, false)
}

// expire removes the entries untouched since before; unfinished jobs only on
// request.
func (s Store) expire(before time.Time, unfinished bool) error {
	err := s.eachJob(func(j *Job) error {
		updated, parseErr := time.Parse(time.RFC3339, j.Updated)
		if (unfinished || j.Finished()) && (parseErr != nil || updated.Before(before)) {
			return s.RemoveJob(j.ID)
		}

		return nil
	})
	if err != nil {
		return err
	}
	expireTemporary(s.jobsDir(), before)
	media, err := os.ReadDir(filepath.Join(s.Dir, "media"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	for _, m := range media {
		if hexName.MatchString(m.Name()) {
			if err := s.expireMedium(m.Name(), before); err != nil {
				return err
			}
		}
	}

	return nil
}

func (s Store) expireMedium(sha string, before time.Time) error {
	dir := filepath.Join(s.Dir, "media", sha)
	expireTemporary(dir, before)
	results, err := os.ReadDir(filepath.Join(dir, "results"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("store: %w", err)
	}
	for _, r := range results {
		info, statErr := os.Stat(filepath.Join(dir, "results", r.Name(), resultFile))
		if statErr == nil && !info.ModTime().Before(before) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, "results", r.Name())); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	}
	if info, err := os.Stat(filepath.Join(dir, mediumFile)); err == nil && !info.ModTime().Before(before) {
		return nil
	}

	return s.removeBareMedium(sha)
}

// Result returns the stored result of a recipe.
func (s Store) Result(sha, recipe string) (report.Result, error) {
	var r report.Result
	dir, err := s.ResultDir(sha, recipe)
	if err != nil {
		return r, err
	}

	err = readJSON(filepath.Join(dir, resultFile), &r)

	return r, err
}

// Results returns every stored result of a medium, oldest first.
func (s Store) Results(sha string) ([]report.Result, error) {
	dir, err := s.mediumDir(sha)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(dir, "results"))
	if errors.Is(err, os.ErrNotExist) {
		return []report.Result{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	results := []report.Result{}
	for _, e := range entries {
		r, err := s.Result(sha, e.Name())
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].Created < results[j].Created })

	return results, nil
}

// Document returns the info document of a stored medium.
func (s Store) Document(sha string) (report.Document, error) {
	m, err := s.Medium(sha)
	if err != nil {
		return report.Document{}, err
	}
	results, err := s.Results(sha)
	if err != nil {
		return report.Document{}, err
	}

	return report.Document{SHA256: m.SHA256, File: m.File, Analysis: m.Analysis, Results: results}, nil
}

// Open opens a produced file of a recipe; the file cannot lie outside the
// directory of the recipe.
func (s Store) Open(sha, recipe, name string) (*os.File, error) {
	dir, err := s.ResultDir(sha, recipe)
	if err != nil {
		return nil, err
	}
	if !fileName.MatchString(name) || name == resultFile {
		return nil, fmt.Errorf("file %q: %w", name, ErrNotFound)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("file %q: %w", name, ErrNotFound)
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("file %q: %w", name, ErrNotFound)
	}
	if info, statErr := f.Stat(); statErr != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("file %q: %w", name, ErrNotFound)
	}

	return f, nil
}

// Job is a queued, running, finished or failed job of the service.
type Job struct {
	ID string `json:"id"`
	// Path is empty for a job of a project, which names its medium by the hash.
	Path    string `json:"path,omitempty"`
	SHA256  string `json:"sha256"`
	Recipe  string `json:"recipe"`
	State   string `json:"state"`
	Error   string `json:"error,omitempty"`
	Created string `json:"created"`
	Updated string `json:"updated"`
	// Spec is the recipe as sent, kept so the job can run again after a restart.
	Spec json.RawMessage `json:"spec"`
	// Starts counts the starts that the service did not end in order.
	Starts int `json:"starts,omitempty"`
}

// Finished is true for a job that will not change any more.
func (j *Job) Finished() bool {
	return j.State == Done || j.State == Failed
}

// States of a job.
const (
	Queued  = "queued"
	Running = "running"
	Done    = "done"
	Failed  = "failed"
)

func (s Store) jobPath(id string) (string, error) {
	if !jobName.MatchString(id) {
		return "", fmt.Errorf("job %q: %w", id, ErrNotFound)
	}

	return filepath.Join(s.Dir, "jobs", id+".json"), nil
}

// PutJob stores a job.
func (s Store) PutJob(j *Job) error {
	path, err := s.jobPath(j.ID)
	if err != nil {
		return err
	}

	return writeJSON(path, j)
}

// Job returns a stored job.
func (s Store) Job(id string) (Job, error) {
	var j Job
	path, err := s.jobPath(id)
	if err != nil {
		return j, err
	}

	err = readJSON(path, &j)

	return j, err
}

// Unfinished returns the queued and running jobs, oldest first.
func (s Store) Unfinished() ([]Job, error) {
	var jobs []Job
	err := s.eachJob(func(j *Job) error {
		if !j.Finished() {
			jobs = append(jobs, *j)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(jobs, func(a, b int) bool { return jobs[a].Created < jobs[b].Created })

	return jobs, nil
}

func (s Store) jobsDir() string {
	return filepath.Join(s.Dir, "jobs")
}

// eachJob calls a function for every stored job, one at a time: all of them at
// once may not fit into memory. Unreadable files are skipped.
func (s Store) eachJob(f func(j *Job) error) error {
	entries, err := readDir(s.jobsDir())
	if err != nil {
		return err
	}
	for _, e := range entries {
		var j Job
		if !strings.HasSuffix(e.Name(), ".json") || readJSON(filepath.Join(s.jobsDir(), e.Name()), &j) != nil {
			continue
		}
		if err := f(&j); err != nil {
			return err
		}
	}

	return nil
}

// JobCount returns the number of stored jobs.
func (s Store) JobCount() (int, error) {
	entries, err := readDir(s.jobsDir())

	return len(entries), err
}

// expireTemporary removes the files a write left when its process ended. One
// that stays is tried again with the next expiry.
func expireTemporary(dir string, before time.Time) {
	left, _ := filepath.Glob(filepath.Join(dir, temporary+"*"))
	for _, path := range left {
		if info, err := os.Stat(path); err == nil && info.ModTime().Before(before) {
			_ = os.Remove(path)
		}
	}
}

// RemoveJob removes a stored job; a missing one is fine.
func (s Store) RemoveJob(id string) error {
	path, err := s.jobPath(id)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("store: %w", err)
	}

	return nil
}

// Writable checks that the store accepts files.
func (s Store) Writable() error {
	if err := os.MkdirAll(s.Dir, dirMode); err != nil {
		return fmt.Errorf("store %s is not writable: %w", s.Dir, err)
	}
	probe, err := os.CreateTemp(s.Dir, ".probe-")
	if err != nil {
		return fmt.Errorf("store %s is not writable: %w", s.Dir, err)
	}
	_ = probe.Close()

	return os.Remove(probe.Name())
}

// writeJSON replaces a file atomically.
func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), temporary)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	_, err = tmp.Write(append(data, '\n'))
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), fileMode)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("store: %w", err)
	}

	return nil
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(filepath.Clean(path))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s: %w", filepath.Base(path), ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("store: %s: %w", path, err)
	}

	return nil
}
