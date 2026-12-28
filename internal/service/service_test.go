package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color/palette"
	"image/gif"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/analyze"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/optimize"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/recipe"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run/runtest"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/service"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/store"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/tools"
)

// animation writes an animated GIF, which needs no tool to analyze or optimize.
func animation(t *testing.T, dir, name string) string {
	t.Helper()
	all := &gif.GIF{}
	for i := range 2 {
		p := image.NewPaletted(image.Rect(0, 0, 3, 2), palette.Plan9)
		p.SetColorIndex(0, 0, uint8(i))
		all.Image = append(all.Image, p)
		all.Delay = append(all.Delay, 5)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, all); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func defaults() *recipe.Recipe {
	r := recipe.Default()

	return &r
}

func newService(t *testing.T) (svc *service.Service, root string) {
	t.Helper()
	roots, err := service.ResolveRoots([]string{t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	script := runtest.NewScript()
	var mu sync.Mutex
	clock := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(time.Second)

		return clock
	}

	return &service.Service{
		Analyzer:  &analyze.Analyzer{Runner: script},
		Optimizer: &optimize.Optimizer{Runner: script},
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:       now,
		Store:     store.Store{Dir: t.TempDir()},
		Roots:     roots,
	}, roots[0]
}

func TestProcessStoresTheResultAndReusesIt(t *testing.T) {
	s, root := newService(t)
	path := animation(t, root, "a.gif")
	m, first, err := s.Process(context.Background(), path, defaults())
	if err != nil {
		t.Fatal(err)
	}
	stored := filepath.Join(s.Store.Dir, "media", m.SHA256, "results", first.Recipe, "result.json")
	marked := strings.Replace(mustRead(t, stored), first.Created, "marker", 1)
	if err = os.WriteFile(stored, []byte(marked), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if err = os.Chtimes(stored, past, past); err != nil {
		t.Fatal(err)
	}
	_, second, err := s.Process(context.Background(), path, defaults())
	if err != nil || second.Created != "marker" {
		t.Fatalf("computed twice: %+v, %v", second, err)
	}
	if info, statErr := os.Stat(stored); statErr != nil || !info.ModTime().After(past) {
		t.Fatalf("retention not started again: %v, %v", info, statErr)
	}
	doc, err := s.Store.Document(m.SHA256)
	if err != nil || len(doc.Results) != 1 || doc.Analysis.Frames != 2 {
		t.Fatalf("document = %+v, %v", doc, err)
	}
	f, err := s.Store.Open(m.SHA256, first.Recipe, "default-3.gif")
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, _, err := s.Process(context.Background(), filepath.Join(root, "missing.gif"), defaults()); err == nil {
		t.Fatal("a missing file must fail")
	}
}

func TestProcessReportsAFailingOptimization(t *testing.T) {
	s, root := newService(t)
	t.Setenv("TMPDIR", animation(t, t.TempDir(), "tmp"))
	if _, _, err := s.Process(context.Background(), animation(t, root, "a.gif"), defaults()); err == nil {
		t.Fatal("expected an error")
	}
	s, root = newService(t)
	s.Store.Dir = animation(t, root, "blocker")
	if _, _, err := s.Process(context.Background(), animation(t, root, "a.gif"), defaults()); err == nil {
		t.Fatal("expected a store error")
	}
}

func TestResolveKeepsJobsInsideTheRoots(t *testing.T) {
	s, root := newService(t)
	inside := animation(t, root, "a.gif")
	outside := animation(t, t.TempDir(), "b.gif")
	link := filepath.Join(root, "link.gif")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Resolve(inside); err != nil || got != inside {
		t.Fatalf("inside: %s, %v", got, err)
	}
	for _, p := range []string{outside, link, "a.gif", root + "/../" + filepath.Base(filepath.Dir(outside))} {
		if _, err := s.Resolve(p); !errors.Is(err, service.ErrForbidden) {
			t.Fatalf("%s: got %v", p, err)
		}
	}
	// a missing file looks like a file outside the roots
	if _, err := s.Resolve(filepath.Join(root, "missing")); !errors.Is(err, service.ErrForbidden) {
		t.Fatalf("missing: got %v", err)
	}
	if _, err := service.ResolveRoots([]string{"/no/such/root"}); err == nil {
		t.Fatal("a missing root must fail")
	}
	if _, err := service.ResolveRoots([]string{root, ""}); err == nil {
		t.Fatal("an empty root must fail")
	}
}

func TestJobsRunAndFailInTheQueue(t *testing.T) {
	s, root := newService(t)
	good, err := s.Submit(animation(t, root, "a.gif"), json.RawMessage(`{"formats":["avif"]}`))
	if err != nil || good.State != store.Queued {
		t.Fatalf("job = %+v, %v", good, err)
	}
	text := filepath.Join(root, "notes.txt")
	if writeErr := os.WriteFile(text, []byte("plain"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	bad, err := s.Submit(text, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- s.Run(ctx, 2) }()
	waitFor(t, s, good.ID, store.Done)
	failed := waitFor(t, s, bad.ID, store.Failed)
	if !strings.Contains(failed.Error, "unsupported format") {
		t.Fatalf("error = %q", failed.Error)
	}
	again, err := s.Submit(animation(t, root, "a.gif"), json.RawMessage(`{"formats":["avif"]}`))
	if err != nil || again.State != store.Done {
		t.Fatalf("second job = %+v, %v", again, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, s *service.Service, id, state string) store.Job {
	t.Helper()
	// up to 10 seconds: the race detector on a busy machine is slow
	for range 1000 {
		j, err := s.Store.Job(id)
		if err == nil && j.State == state {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job %s never reached %s", id, state)

	return store.Job{}
}

// start runs the service until the test ends and waits for it, as it writes
// into the folder of the test until it has stopped.
func start(t *testing.T, s *service.Service, workers int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { _ = s.Run(ctx, workers) })
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})
}

func TestUnfinishedJobsRunAfterARestart(t *testing.T) {
	s, root := newService(t)
	j, err := s.Submit(animation(t, root, "a.gif"), nil)
	if err != nil {
		t.Fatal(err)
	}
	restarted := &service.Service{Analyzer: s.Analyzer, Optimizer: s.Optimizer, Log: s.Log, Store: s.Store, Roots: s.Roots, QueueSize: 1}
	if err := s.Store.PutJob(&store.Job{ID: strings.Repeat("e", 32), State: store.Running, Path: "/gone", Spec: json.RawMessage(`{"widths":[0]}`)}); err != nil {
		t.Fatal(err)
	}
	start(t, restarted, 1)
	waitFor(t, restarted, j.ID, store.Done)
}

func TestSubmitReturnsTheUnfinishedJobOfTheSameWork(t *testing.T) {
	s, root := newService(t)
	path := animation(t, root, "a.gif")
	first, err := s.Submit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.Submit(path, json.RawMessage(`null`)); err != nil || again.ID != first.ID {
		t.Fatalf("same work: %+v, %v", again, err)
	}
	if other, err := s.Submit(path, json.RawMessage(`{"preview":false}`)); err != nil || other.ID == first.ID {
		t.Fatalf("another recipe: %+v, %v", other, err)
	}
	if other, err := s.Submit(animation(t, root, "b.gif"), nil); err != nil || other.ID == first.ID {
		t.Fatalf("another path: %+v, %v", other, err)
	}

	restarted := &service.Service{Analyzer: s.Analyzer, Optimizer: s.Optimizer, Log: s.Log, Store: s.Store, Roots: s.Roots}
	if prepareErr := restarted.Prepare(); prepareErr != nil {
		t.Fatal(prepareErr)
	}
	if again, err := restarted.Submit(path, nil); err != nil || again.ID != first.ID {
		t.Fatalf("same work after a restart: %+v, %v", again, err)
	}
	start(t, restarted, 1)
	waitFor(t, restarted, first.ID, store.Done)
	if err := restarted.Delete(first.SHA256, first.Recipe); err != nil {
		t.Fatal(err)
	}
	if again, err := restarted.Submit(path, nil); err != nil || again.ID == first.ID {
		t.Fatalf("same work after the result is gone: %+v, %v", again, err)
	}
}

func TestConcurrentSubmitsShareOneJob(t *testing.T) {
	s, root := newService(t)
	path := animation(t, root, "a.gif")
	ids := make([]string, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			if j, err := s.Submit(path, nil); err == nil {
				ids[i] = j.ID
			}
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("jobs = %v", ids)
		}
	}
}

func TestSubmitRejectsBadJobs(t *testing.T) {
	s, root := newService(t)
	s.QueueSize = 1
	path := animation(t, root, "a.gif")
	if _, err := s.Submit(path, json.RawMessage(`{"widths":[0]}`)); !errors.Is(err, recipe.ErrInvalid) {
		t.Fatalf("invalid recipe: got %v", err)
	}
	if _, err := s.Submit(path, json.RawMessage(`null`)); err != nil {
		t.Fatal(err)
	}
	j, err := s.Submit(path, json.RawMessage(`{"preview":false}`))
	if !errors.Is(err, service.ErrQueueFull) || j.State != store.Failed {
		t.Fatalf("full queue: %+v, %v", j, err)
	}
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(path, 0o600) }()
	if os.Getuid() != 0 {
		if _, err := s.Submit(path, nil); err == nil {
			t.Fatal("an unreadable file must fail")
		}
	}
	_ = os.Chmod(path, 0o600)
	s.Store.Dir = path
	if _, err := s.Submit(path, nil); err == nil {
		t.Fatal("a broken store must fail")
	}
}

func TestHTTPInterface(t *testing.T) {
	s, root := newService(t)
	path := animation(t, root, "a.gif")
	ok := []tools.Status{{Name: "cjxl", Version: "0.11.2", OK: true}}
	server := httptest.NewServer(s.Handler(ok))
	defer server.Close()

	status, body := request(t, server, http.MethodPost, "/jobs", `{"path":"`+path+`"}`)
	if status != http.StatusAccepted {
		t.Fatalf("POST /jobs: %d %s", status, body)
	}
	var j store.Job
	if err := json.Unmarshal(body, &j); err != nil {
		t.Fatal(err)
	}
	start(t, s, 1)
	waitFor(t, s, j.ID, store.Done)

	checks := []struct {
		method, path, body, contains string
		status                       int
	}{
		{"GET", "/jobs/" + j.ID, "", `"state": "done"`, 200},
		{"GET", "/jobs/" + strings.Repeat("0", 32), "", "not found", 404},
		{"GET", "/media/" + j.SHA256, "", `"kind": "animation"`, 200},
		{"GET", "/media/" + strings.Repeat("0", 64), "", "not found", 404},
		{"GET", "/media/" + j.SHA256 + "/files/" + j.Recipe + "/default-3.gif", "", "GIF89a", 200},
		{"GET", "/media/" + j.SHA256 + "/files/" + j.Recipe + "/result.json", "", "not found", 404},
		{"GET", "/tools", "", `"version": "0.11.2"`, 200},
		{"GET", "/health", "", `"ok": true`, 200},
		{"POST", "/jobs", `{"path":"` + root + `"}`, "no regular file", 400},
		{"POST", "/jobs", `{"path":"` + path + `","recipe":{"widths":[0]}}`, "invalid recipe", 400},
		{"POST", "/jobs", `{"file":"x"}`, "body must be", 400},
		{"POST", "/jobs", `{}`, "body must be", 400},
	}
	for _, c := range checks {
		status, body := request(t, server, c.method, c.path, c.body)
		if status != c.status || !strings.Contains(string(body), c.contains) {
			t.Errorf("%s %s: %d %s", c.method, c.path, status, body)
		}
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+"/media/"+j.SHA256+"/files/"+j.Recipe+"/default-3.gif", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.Header.Get("Content-Type") != "image/gif" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers = %v", resp.Header)
	}

	failing := httptest.NewServer(s.Handler([]tools.Status{{Name: "ffprobe"}}))
	defer failing.Close()
	if status, body := request(t, failing, "GET", "/health", ""); status != 503 || !strings.Contains(string(body), "ffprobe") {
		t.Fatalf("health: %d %s", status, body)
	}
}

func TestHTTPReportsStoreErrors(t *testing.T) {
	s, root := newService(t)
	blocker := animation(t, root, "a.gif")
	sha := strings.Repeat("a", 64)
	if err := os.MkdirAll(filepath.Join(s.Store.Dir, "media", sha), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Store.Dir, "media", sha, "medium.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s.Handler(nil))
	defer server.Close()
	if status, _ := request(t, server, "GET", "/media/"+sha, ""); status != 500 {
		t.Fatalf("broken medium: %d", status)
	}
	s.Store.Dir = blocker
	if status, _ := request(t, server, "POST", "/jobs", `{"path":"`+blocker+`"}`); status != 500 {
		t.Fatalf("broken store: %d", status)
	}
	s.QueueSize = 1
	full, _ := newService(t)
	full.QueueSize = 1
	full.Roots = s.Roots
	fullServer := httptest.NewServer(full.Handler(nil))
	defer fullServer.Close()
	request(t, fullServer, "POST", "/jobs", `{"path":"`+blocker+`"}`)
	if status, _ := request(t, fullServer, "POST", "/jobs", `{"path":"`+blocker+`","recipe":{"preview":false}}`); status != 503 {
		t.Fatalf("full queue: %d", status)
	}
}

func request(t *testing.T, server *httptest.Server, method, path, payload string) (status int, body []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, server.URL+path, strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return resp.StatusCode, data
}

func TestAJobFollowsNoLinkPlacedAfterItWasQueued(t *testing.T) {
	s, root := newService(t)
	path := animation(t, root, "a.gif")
	j, err := s.Submit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	outside := animation(t, t.TempDir(), "secret.gif")
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, 1) }()
	got := waitFor(t, s, j.ID, store.Failed)
	cancel()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Error, "outside the roots") {
		t.Fatalf("job = %+v", got)
	}
}

func TestProcessRefusesAFileReplacedDuringTheWork(t *testing.T) {
	s, root := newService(t)
	path := filepath.Join(root, "v.svg")
	if err := os.WriteFile(path, []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="20" height="20"><rect width="20" height="20"/></svg>`), 0o600); err != nil {
		t.Fatal(err)
	}
	script := runtest.NewScript()
	script.On("svgo", func(args []string) (run.Result, error) {
		// another program replaces the file while the job runs
		if err := os.WriteFile(path, []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), 0o600); err != nil {
			return run.Result{}, err
		}

		return run.Result{}, os.WriteFile(args[len(args)-1], []byte("<svg/>"), 0o600)
	})
	s.Optimizer.Runner = script
	m, _, err := s.Process(context.Background(), path, defaults())
	if !errors.Is(err, analyze.ErrChanged) {
		t.Fatalf("got %v", err)
	}
	if results, _ := s.Store.Results(m.SHA256); len(results) != 0 {
		t.Fatalf("stored %d results under the old hash", len(results))
	}
}

func TestSubmitRefusesAFileAboveTheByteLimit(t *testing.T) {
	s, root := newService(t)
	s.Analyzer.MaxBytes = 10
	if _, err := s.Submit(animation(t, root, "a.gif"), nil); !errors.Is(err, analyze.ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}
