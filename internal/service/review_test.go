package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run/runtest"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/service"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/store"
)

func TestRefusalsLookTheSameWhateverTheReason(t *testing.T) {
	s, root := newService(t)
	server := httptest.NewServer(s.Handler(nil))
	defer server.Close()
	bodies := make([]string, 0, 4)
	for _, path := range []string{"/etc/passwd", "/etc/nope", root + "/missing.gif", "relative.gif"} {
		status, body := request(t, server, "POST", "/jobs", `{"path":"`+path+`"}`)
		if status != http.StatusForbidden {
			t.Fatalf("%s: %d %s", path, status, body)
		}
		bodies = append(bodies, string(body))
	}
	for _, b := range bodies[1:] {
		if b != bodies[0] {
			t.Fatalf("answers differ: %q and %q", bodies[0], b)
		}
	}
}

func TestSubmitRefusesFoldersAndPipesAtOnce(t *testing.T) {
	s, root := newService(t)
	pipe := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s.Handler(nil))
	defer server.Close()
	for _, path := range []string{pipe, filepath.Join(root, "dir")} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			if status, body := request(t, server, "POST", "/jobs", `{"path":"`+path+`"}`); status != http.StatusBadRequest {
				t.Errorf("%s: %d %s", path, status, body)
			}
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no answer", path)
		}
	}
}

func TestDeleteRemovesAResultAndItsMedium(t *testing.T) {
	s, root := newService(t)
	m, result, err := s.Process(context.Background(), animation(t, root, "a.gif"), defaults())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s.Handler(nil))
	defer server.Close()
	target := "/media/" + m.SHA256 + "/results/" + result.Recipe
	if status, body := request(t, server, "DELETE", target, ""); status != http.StatusNoContent || len(body) != 0 {
		t.Fatalf("DELETE: %d %s", status, body)
	}
	if status, _ := request(t, server, "GET", "/media/"+m.SHA256, ""); status != http.StatusNotFound {
		t.Fatalf("medium after DELETE: %d", status)
	}
	for _, path := range []string{target, "/media/x/results/" + result.Recipe} {
		if status, _ := request(t, server, "DELETE", path, ""); status != http.StatusNotFound {
			t.Fatalf("DELETE %s: %d", path, status)
		}
	}
}

func TestAJobThatEndedTheServiceThreeTimesFails(t *testing.T) {
	s, root := newService(t)
	path := animation(t, root, "a.gif")
	crashing := store.Job{ID: strings.Repeat("1", 32), Path: path, State: store.Running, Created: "2026-12-22T10:00:00Z", Updated: "2026-12-22T10:00:00Z", Starts: 3}
	twice := store.Job{ID: strings.Repeat("2", 32), Path: path, State: store.Running, Created: "2026-12-22T10:00:01Z", Updated: "2026-12-22T10:00:01Z", Starts: 2}
	for _, j := range []*store.Job{&crashing, &twice} {
		if err := s.Store.PutJob(j); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = s.Run(ctx, 1) }()
	if j := waitFor(t, s, crashing.ID, store.Failed); !strings.Contains(j.Error, "ended 3 times") {
		t.Fatalf("job = %+v", j)
	}
	if j := waitFor(t, s, twice.ID, store.Done); j.Starts != 3 {
		t.Fatalf("job = %+v", j)
	}
}

func TestAnOrderlyStopTakesTheStartBack(t *testing.T) {
	s, root := newService(t)
	img := image.NewNRGBA(image.Rect(0, 0, 40, 30))
	for i := range img.Pix {
		img.Pix[i] = byte(i * 7)
	}
	img.Set(0, 0, color.NRGBA{A: 255})
	f, err := os.Create(filepath.Clean(filepath.Join(root, "p.png")))
	if err != nil {
		t.Fatal(err)
	}
	if encodeErr := png.Encode(f, img); encodeErr != nil {
		t.Fatal(encodeErr)
	}
	_ = f.Close()
	started, release := make(chan struct{}), make(chan struct{})
	script := runtest.NewScript().On("vips", func([]string) (run.Result, error) {
		close(started)
		<-release
		return run.Result{}, errors.New("stopped")
	})
	s.Optimizer.Runner = script
	j, err := s.Submit(f.Name(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { _ = s.Run(ctx, 1); close(stopped) }()
	<-started
	cancel()
	close(release)
	<-stopped
	after, err := s.Store.Job(j.ID)
	if err != nil || after.State != store.Queued || after.Starts != 0 {
		t.Fatalf("job = %+v, %v", after, err)
	}
}

func TestAJobQueuedBeforeTheStartRunsOnce(t *testing.T) {
	s, root := newService(t)
	j, err := s.Submit(animation(t, root, "a.gif"), nil)
	if err != nil {
		t.Fatal(err)
	}
	// the job is in the queue and among the unfinished jobs of the store
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = s.Run(ctx, 2) }()
	waitFor(t, s, j.ID, store.Done)
	time.Sleep(100 * time.Millisecond)
	if after, err := s.Store.Job(j.ID); err != nil || after.Starts != 1 {
		t.Fatalf("job = %+v, %v", after, err)
	}
}

func TestPrepareChecksTheStoreAndRemovesLeftovers(t *testing.T) {
	s, root := newService(t)
	old := time.Now().Add(-48 * time.Hour)
	leftover := filepath.Join(s.Store.StagingDir(), "left")
	if err := os.MkdirAll(leftover, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(leftover, old, old); err != nil {
		t.Fatal(err)
	}
	expired := store.Job{ID: strings.Repeat("3", 32), State: store.Done, Updated: "2026-12-20T10:00:00Z"}
	if err := s.Store.PutJob(&expired); err != nil {
		t.Fatal(err)
	}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Fatalf("leftover kept: %v", err)
	}
	if _, err := s.Store.Job(expired.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired job kept: %v", err)
	}
	blocked, _ := newService(t)
	blocked.Store.Dir = animation(t, root, "blocker")
	if err := blocked.Prepare(); err == nil || !strings.Contains(err.Error(), "not writable") {
		t.Fatalf("got %v", err)
	}
	if err := blocked.Run(context.Background(), 1); err == nil {
		t.Fatal("Run must fail without a writable store")
	}
}

func TestJobsShowTheirStarts(t *testing.T) {
	j := store.Job{ID: "x", Starts: 2}
	data, err := json.Marshal(j)
	if err != nil || !strings.Contains(string(data), `"starts":2`) {
		t.Fatalf("%s, %v", data, err)
	}
	_ = service.Retention
}
