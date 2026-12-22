package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/store"
)

var (
	sha    = strings.Repeat("a", 64)
	recipe = strings.Repeat("b", 64)
	other  = strings.Repeat("c", 64)
)

func TestDocumentCombinesTheAnalysisAndEveryResult(t *testing.T) {
	s := store.Store{Dir: t.TempDir()}
	if err := s.PutMedium(&store.Medium{SHA256: sha, File: report.File{Name: "a.jpg"}, Analysis: report.Analysis{Kind: "photo"}}); err != nil {
		t.Fatal(err)
	}
	install(t, s, &report.Result{Recipe: recipe, Created: "2026-12-22T10:00:00Z"})
	install(t, s, &report.Result{Recipe: other, Created: "2026-12-21T10:00:00Z"})
	if err := os.MkdirAll(filepath.Join(s.Dir, "media", sha, "results", "incomplete"), 0o750); err != nil {
		t.Fatal(err)
	}
	doc, err := s.Document(sha)
	if err != nil {
		t.Fatal(err)
	}
	if doc.SHA256 != sha || doc.File.Name != "a.jpg" || len(doc.Results) != 2 || doc.Results[0].Recipe != other {
		t.Fatalf("document = %+v", doc)
	}
}

func TestAMediumWithoutResultsHasAnEmptyList(t *testing.T) {
	s := store.Store{Dir: t.TempDir()}
	if err := s.PutMedium(&store.Medium{SHA256: sha}); err != nil {
		t.Fatal(err)
	}
	doc, err := s.Document(sha)
	if err != nil || doc.Results == nil || len(doc.Results) != 0 {
		t.Fatalf("document = %+v, %v", doc, err)
	}
}

func TestMissingAndInvalidNamesAreNotFound(t *testing.T) {
	s := store.Store{Dir: t.TempDir()}
	second := func(_ any, err error) error { return err }
	checks := []error{
		second(s.Document(sha)),
		second(s.Document("../etc")),
		second(s.Result(sha, "../../x")),
		second(s.Open(sha, recipe, "x.jpg")),
		second(s.Open(sha, recipe, "../result.json")),
		second(s.Open(sha, recipe, "result.json")),
		second(s.Open("x", recipe, "a.jpg")),
		second(s.Job("../x")),
		second(s.Job(strings.Repeat("0", 32))),
		s.PutJob(&store.Job{ID: "x"}),
		s.PutMedium(&store.Medium{SHA256: "x"}),
		second(s.Install(sha, &report.Result{Recipe: "x"}, t.TempDir())),
		s.Touch(sha, recipe, time.Now()),
		s.DeleteResult(sha, recipe),
		s.DeleteResult(sha, "x"),
		second(s.Results("x")),
	}
	for i, err := range checks {
		if !errors.Is(err, store.ErrNotFound) {
			t.Errorf("check %d: got %v", i, err)
		}
	}
}

func TestOpenReturnsAProducedFile(t *testing.T) {
	s := store.Store{Dir: t.TempDir()}
	dir, err := s.ResultDir(sha, recipe)
	if err != nil {
		t.Fatal(err)
	}
	if mkErr := os.MkdirAll(filepath.Join(dir, "sub"), 0o750); mkErr != nil {
		t.Fatal(mkErr)
	}
	if writeErr := os.WriteFile(filepath.Join(dir, "default-512.avif"), []byte("x"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	f, err := s.Open(sha, recipe, "default-512.avif")
	if err != nil || filepath.Base(f.Name()) != "default-512.avif" {
		t.Fatalf("file = %v, %v", f, err)
	}
	_ = f.Close()
	if _, err := s.Open(sha, recipe, "sub"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a folder: got %v", err)
	}
}

func TestUnfinishedListsQueuedAndRunningJobsOldestFirst(t *testing.T) {
	s := store.Store{Dir: t.TempDir()}
	if jobs, err := s.Unfinished(); err != nil || len(jobs) != 0 {
		t.Fatalf("empty store: %v, %v", jobs, err)
	}
	jobs := []store.Job{
		{ID: strings.Repeat("1", 32), State: store.Running, Created: "2026-12-22T10:00:02Z"},
		{ID: strings.Repeat("2", 32), State: store.Queued, Created: "2026-12-22T10:00:01Z"},
		{ID: strings.Repeat("3", 32), State: store.Done, Created: "2026-12-22T10:00:00Z"},
	}
	for i := range jobs {
		if err := s.PutJob(&jobs[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "jobs", "broken.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := s.Unfinished()
	if err != nil || len(got) != 2 || got[0].State != store.Queued {
		t.Fatalf("got %+v, %v", got, err)
	}
	j, err := s.Job(strings.Repeat("3", 32))
	if err != nil || j.State != store.Done {
		t.Fatalf("job = %+v, %v", j, err)
	}
}

func TestStoreReportsBrokenFilesAndFolders(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s := store.Store{Dir: blocker}
	if err := s.PutMedium(&store.Medium{SHA256: sha}); err == nil || errors.Is(err, store.ErrNotFound) {
		t.Fatalf("writing below a file: got %v", err)
	}
	if _, err := s.Unfinished(); err == nil {
		t.Fatal("jobs below a file must fail")
	}
	if _, err := s.Results(sha); err == nil {
		t.Fatal("results below a file must fail")
	}
	s = store.Store{Dir: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(s.Dir, "media", sha, "results", recipe), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "media", sha, "medium.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "media", sha, "results", recipe, "result.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Medium(sha); err == nil || errors.Is(err, store.ErrNotFound) {
		t.Fatalf("broken medium: got %v", err)
	}
	if _, err := s.Results(sha); err == nil {
		t.Fatal("a broken result must fail")
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "media", sha, "medium.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Document(sha); err == nil {
		t.Fatal("a broken result must fail the document")
	}
	if err := os.Remove(filepath.Join(s.Dir, "media", sha, "medium.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.Dir, "media", sha, "medium.json", "x"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := s.PutMedium(&store.Medium{SHA256: sha}); err == nil {
		t.Fatal("replacing a folder must fail")
	}
	if err := writeUnreadable(t, s); err != nil {
		t.Fatal(err)
	}
}

func writeUnreadable(t *testing.T, s store.Store) error {
	t.Helper()
	jobs := filepath.Join(s.Dir, "jobs")
	if err := os.MkdirAll(filepath.Join(jobs, strings.Repeat("4", 32)+".json"), 0o750); err != nil {
		return err
	}
	if _, err := s.Job(strings.Repeat("4", 32)); err == nil || errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a folder as job: got %v", err)
	}

	return nil
}

// install stages a result with one file and installs it.
func install(t *testing.T, s store.Store, r *report.Result) string {
	t.Helper()
	staged := filepath.Join(s.StagingDir(), r.Recipe)
	if err := os.MkdirAll(staged, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, "default-1.jpg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Install(sha, r, staged); err != nil {
		t.Fatal(err)
	}
	dir, err := s.ResultDir(sha, r.Recipe)
	if err != nil {
		t.Fatal(err)
	}

	return dir
}

func TestInstallKeepsAResultAnotherProcessInstalledFirst(t *testing.T) {
	s := store.Store{Dir: t.TempDir()}
	install(t, s, &report.Result{Recipe: recipe, Created: "first"})
	staged := filepath.Join(s.StagingDir(), "second")
	if err := os.MkdirAll(staged, 0o750); err != nil {
		t.Fatal(err)
	}
	got, err := s.Install(sha, &report.Result{Recipe: recipe, Created: "second"}, staged)
	if err != nil || got.Created != "first" {
		t.Fatalf("got %+v, %v", got, err)
	}
	// a directory without result.json, as older versions left it, is replaced
	dir, _ := s.ResultDir(sha, other)
	if err := os.MkdirAll(filepath.Join(dir, "leftover"), 0o750); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Install(sha, &report.Result{Recipe: other, Created: "new"}, staged); err != nil || got.Created != "new" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "leftover")); !os.IsNotExist(err) {
		t.Fatalf("leftover kept: %v", err)
	}
}

func TestDeleteResultRemovesItsFilesJobsAndALastMedium(t *testing.T) {
	s := store.Store{Dir: t.TempDir()}
	if err := s.PutMedium(&store.Medium{SHA256: sha}); err != nil {
		t.Fatal(err)
	}
	install(t, s, &report.Result{Recipe: recipe})
	install(t, s, &report.Result{Recipe: other})
	jobs := []store.Job{
		{ID: strings.Repeat("1", 32), SHA256: sha, Recipe: recipe, State: store.Done},
		{ID: strings.Repeat("2", 32), SHA256: sha, Recipe: recipe, State: store.Queued},
		{ID: strings.Repeat("3", 32), SHA256: sha, Recipe: other, State: store.Done},
	}
	for i := range jobs {
		if err := s.PutJob(&jobs[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteResult(sha, recipe); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Job(jobs[0].ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("finished job kept: %v", err)
	}
	for _, j := range jobs[1:] {
		if _, err := s.Job(j.ID); err != nil {
			t.Fatalf("job %s removed: %v", j.State, err)
		}
	}
	if doc, err := s.Document(sha); err != nil || len(doc.Results) != 1 {
		t.Fatalf("document = %+v, %v", doc, err)
	}
	if err := s.DeleteResult(sha, recipe); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if err := s.DeleteResult(sha, other); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "media", sha)); !os.IsNotExist(err) {
		t.Fatalf("medium kept without results: %v", err)
	}
}

func TestExpireRemovesWhatNobodyTouchedWithinTheRetention(t *testing.T) {
	s := store.Store{Dir: t.TempDir()}
	now := time.Now()
	old := now.Add(-25 * time.Hour)
	if err := s.PutMedium(&store.Medium{SHA256: sha}); err != nil {
		t.Fatal(err)
	}
	stale := install(t, s, &report.Result{Recipe: recipe})
	fresh := install(t, s, &report.Result{Recipe: other})
	if err := os.Chtimes(filepath.Join(stale, "result.json"), old, old); err != nil {
		t.Fatal(err)
	}
	bare := strings.Repeat("d", 64)
	if err := s.PutMedium(&store.Medium{SHA256: bare}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(s.Dir, "media", bare, "medium.json"), old, old); err != nil {
		t.Fatal(err)
	}
	jobs := []store.Job{
		{ID: strings.Repeat("1", 32), State: store.Done, Updated: old.UTC().Format(time.RFC3339)},
		{ID: strings.Repeat("2", 32), State: store.Failed, Updated: now.UTC().Format(time.RFC3339)},
		{ID: strings.Repeat("3", 32), State: store.Queued, Updated: old.UTC().Format(time.RFC3339)},
	}
	for i := range jobs {
		if err := s.PutJob(&jobs[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Expire(now.Add(-24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{stale: false, fresh: true, filepath.Join(s.Dir, "media", bare): false, filepath.Join(s.Dir, "media", sha, "medium.json"): true} {
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s: exists %v, want %v", path, err == nil, want)
		}
	}
	for i, want := range []bool{false, true, true} {
		if _, err := s.Job(jobs[i].ID); (err == nil) != want {
			t.Errorf("job %d: kept %v, want %v", i, err == nil, want)
		}
	}
	// Touch sets the start of the retention
	if err := s.Touch(sha, other, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(s.Dir, "media", sha, "medium.json"), old, old); err != nil {
		t.Fatal(err)
	}
	if err := s.Expire(now.Add(-24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "media", sha)); !os.IsNotExist(err) {
		t.Fatalf("medium kept: %v", err)
	}
	if err := (store.Store{Dir: t.TempDir()}).Expire(now); err != nil {
		t.Fatalf("empty store: %v", err)
	}
}

func TestWritableProbesTheStore(t *testing.T) {
	if err := (store.Store{Dir: filepath.Join(t.TempDir(), "new")}).Writable(); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (store.Store{Dir: filepath.Join(blocker, "store")}).Writable(); err == nil {
		t.Fatal("a store below a file must fail")
	}
}
