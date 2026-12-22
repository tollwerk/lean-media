// Package store keeps analyses, results and produced files on disk:
//
//	media/<sha256>/medium.json                  file and analysis
//	media/<sha256>/results/<recipe>/result.json result of one recipe
//	media/<sha256>/results/<recipe>/<file>      produced files
//	jobs/<id>.json                              jobs of the service
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
)

const (
	mediumFile = "medium.json"
	resultFile = "result.json"
	dirMode    = 0o750
	fileMode   = 0o600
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

// PutResult stores the result of a recipe; its files must already lie in ResultDir.
func (s Store) PutResult(sha string, r *report.Result) error {
	dir, err := s.ResultDir(sha, r.Recipe)
	if err != nil {
		return err
	}

	return writeJSON(filepath.Join(dir, resultFile), r)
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
	ID      string `json:"id"`
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	Recipe  string `json:"recipe"`
	State   string `json:"state"`
	Error   string `json:"error,omitempty"`
	Created string `json:"created"`
	Updated string `json:"updated"`
	// Spec is the recipe as sent, kept so the job can run again after a restart.
	Spec json.RawMessage `json:"spec"`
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
	entries, err := os.ReadDir(filepath.Join(s.Dir, "jobs"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	var jobs []Job
	for _, e := range entries {
		var j Job
		if err := readJSON(filepath.Join(s.Dir, "jobs", e.Name()), &j); err != nil {
			continue
		}
		if j.State == Queued || j.State == Running {
			jobs = append(jobs, j)
		}
	}
	sort.SliceStable(jobs, func(a, b int) bool { return jobs[a].Created < jobs[b].Created })

	return jobs, nil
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
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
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
