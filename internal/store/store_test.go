package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	if err := s.PutResult(sha, &report.Result{Recipe: recipe, Created: "2026-12-22T10:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutResult(sha, &report.Result{Recipe: other, Created: "2026-12-21T10:00:00Z"}); err != nil {
		t.Fatal(err)
	}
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
		s.PutResult(sha, &report.Result{Recipe: "x"}),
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
