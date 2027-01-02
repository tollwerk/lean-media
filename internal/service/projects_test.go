package service_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tollwerk/lean-media/internal/run"
	"github.com/tollwerk/lean-media/internal/run/runtest"
	"github.com/tollwerk/lean-media/internal/service"
	"github.com/tollwerk/lean-media/internal/store"
	"github.com/tollwerk/lean-media/internal/tools"
)

func hashOf(data string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
}

// svg returns a vector graphic that carries a name, so a test can follow it.
func svg(name string) string {
	return `<svg xmlns="http://www.w3.org/2000/svg" width="20" height="20"><title>` + name + `</title></svg>`
}

// newProjects returns a service for projects, each with its name as token, and
// the order in which their graphics reach SVGO.
func newProjects(t *testing.T, names ...string) (*service.Projects, *order) {
	t.Helper()
	base, _ := newService(t)
	base.Roots = nil
	o := &order{}
	base.Optimizer.Runner = runtest.NewScript().On("svgo", func(args []string) (run.Result, error) {
		for _, a := range args {
			if data, err := os.ReadFile(filepath.Clean(a)); err == nil {
				_, rest, _ := strings.Cut(string(data), "<title>")
				name, _, _ := strings.Cut(rest, "</title>")
				o.add(name)

				break
			}
		}

		return run.Result{}, os.WriteFile(args[len(args)-1], []byte("<svg/>"), 0o600)
	})
	entries := make([]string, 0, len(names))
	for _, n := range names {
		entries = append(entries, n+":"+hashOf(n))
	}
	tokens, err := service.ParseTokens(entries)
	if err != nil {
		t.Fatal(err)
	}

	return &service.Projects{Service: base, Tokens: tokens}, o
}

type order struct {
	names []string
	mu    sync.Mutex
}

func (o *order) add(name string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.names = append(o.names, name)
}

func (o *order) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()

	return strings.Join(o.names, " ")
}

func serveProjects(t *testing.T, p *service.Projects) *httptest.Server {
	t.Helper()
	if err := p.Prepare(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(p.Handler([]tools.Status{{Name: "cjxl", OK: true}}))
	t.Cleanup(server.Close)

	return server
}

func startProjects(t *testing.T, p *service.Projects) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { _ = p.Run(ctx, 1) })
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})
}

func as(t *testing.T, server *httptest.Server, token, method, path, payload string) (status int, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, server.URL+path, strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return resp.StatusCode, string(data)
}

func expect(t *testing.T, server *httptest.Server, token, method, path, payload string, want int) string {
	t.Helper()
	status, body := as(t, server, token, method, path, payload)
	if status != want {
		t.Fatalf("%s %s %s: %d %s, want %d", token, method, path, status, body, want)
	}

	return body
}

func jobFor(data string) string {
	return `{"sha256":"` + hashOf(data) + `"}`
}

func original(data string) string {
	return "/media/" + hashOf(data) + "/original"
}

// submit uploads a file and queues a job for it.
func submit(t *testing.T, server *httptest.Server, token, data string) store.Job {
	t.Helper()
	expect(t, server, token, "PUT", original(data), data, http.StatusCreated)
	var j store.Job
	if err := json.Unmarshal([]byte(expect(t, server, token, "POST", "/jobs", jobFor(data), http.StatusAccepted)), &j); err != nil {
		t.Fatal(err)
	}

	return j
}

// await waits for a job of the project web.
func await(t *testing.T, server *httptest.Server, id, state string) store.Job {
	t.Helper()
	var j store.Job
	for range 1000 {
		if err := json.Unmarshal([]byte(expect(t, server, "web", "GET", "/jobs/"+id, "", http.StatusOK)), &j); err != nil {
			t.Fatal(err)
		}
		if j.State == state {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job %s never reached %s: %+v", id, state, j)

	return j
}

func TestEveryRequestButHealthNeedsAToken(t *testing.T) {
	p, _ := newProjects(t, "web")
	server := serveProjects(t, p)
	if status, _ := request(t, server, "GET", "/health", ""); status != http.StatusOK {
		t.Fatalf("health: %d", status)
	}
	first := ""
	for _, header := range [][]string{nil, {"Bearer"}, {"Bearer "}, {"Bearer shop"}, {"Basic web"}, {"web"}, {"Bearer web", "Bearer web"}, {"Bearer " + hashOf("web")}} {
		for _, target := range []string{"GET /tools", "GET /jobs/x", "GET /nothing", "POST /health", "PUT " + original("x")} {
			method, path, _ := strings.Cut(target, " ")
			req, err := http.NewRequestWithContext(context.Background(), method, server.URL+path, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			req.Header["Authorization"] = header
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if first == "" {
				first = string(body)
			}
			if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "Bearer" || string(body) != first {
				t.Errorf("%q %s: %d %s", header, target, resp.StatusCode, body)
			}
		}
	}
	expect(t, server, "web", "GET", "/tools", "", http.StatusOK)
	if body := expect(t, server, "web", "GET", "/nothing", "", http.StatusNotFound); !strings.Contains(body, `"error"`) {
		t.Fatalf("unknown address: %s", body)
	}
}

func TestAProjectUploadsAFileAndFetchesItsResult(t *testing.T) {
	p, _ := newProjects(t, "web")
	server := serveProjects(t, p)
	data := svg("a")
	expect(t, server, "web", "POST", "/jobs", jobFor(data), http.StatusNotFound)
	j := submit(t, server, "web", data)
	if j.State != store.Queued || j.Path != "" {
		t.Fatalf("job = %+v", j)
	}
	expect(t, server, "web", "PUT", original(data), data, http.StatusNoContent)
	expect(t, server, "web", "PUT", original(data), strings.ToUpper(data), http.StatusUnprocessableEntity)
	startProjects(t, p)
	await(t, server, j.ID, store.Done)
	if body := expect(t, server, "web", "GET", "/media/"+j.SHA256, "", http.StatusOK); !strings.Contains(body, `"name": "original"`) {
		t.Fatalf("medium = %s", body)
	}
	web := p.Service.Store.Project("web")
	awaitNoOriginal(t, web, j.SHA256)
	// the stored result needs no original, another recipe does
	if body := expect(t, server, "web", "POST", "/jobs", jobFor(data), http.StatusAccepted); !strings.Contains(body, `"state": "done"`) {
		t.Fatalf("second job = %s", body)
	}
	expect(t, server, "web", "POST", "/jobs", `{"sha256":"`+j.SHA256+`","recipe":{"preview":false}}`, http.StatusNotFound)
	expect(t, server, "web", "DELETE", "/media/"+j.SHA256+"/results/"+j.Recipe, "", http.StatusNoContent)
}

func TestProjectsDoNotSeeEachOther(t *testing.T) {
	p, _ := newProjects(t, "web", "shop")
	server := serveProjects(t, p)
	data := svg("a")
	j := submit(t, server, "web", data)
	expect(t, server, "shop", "POST", "/jobs", jobFor(data), http.StatusNotFound)
	startProjects(t, p)
	await(t, server, j.ID, store.Done)
	for _, target := range []string{"GET /jobs/" + j.ID, "GET /media/" + j.SHA256, "DELETE /media/" + j.SHA256 + "/results/" + j.Recipe, "POST /jobs"} {
		method, path, _ := strings.Cut(target, " ")
		payload := ""
		if method == "POST" {
			payload = jobFor(data)
		}
		expect(t, server, "shop", method, path, payload, http.StatusNotFound)
	}
	expect(t, server, "web", "GET", "/media/"+j.SHA256, "", http.StatusOK)
}

func TestABadUploadLeavesNothing(t *testing.T) {
	p, _ := newProjects(t, "web")
	p.Service.Analyzer.MaxBytes = 1000
	p.MaxOriginalBytes = 100
	server := serveProjects(t, p)
	expect(t, server, "web", "PUT", "/media/"+strings.ToUpper(hashOf("x"))+"/original", "x", http.StatusBadRequest)
	expect(t, server, "web", "PUT", original("x"), "y", http.StatusUnprocessableEntity)
	expect(t, server, "web", "PUT", original("x"), strings.Repeat("x", 101), http.StatusRequestEntityTooLarge)
	expect(t, server, "web", "PUT", original("x"), strings.Repeat("x", 1001), http.StatusRequestEntityTooLarge)
	expect(t, server, "web", "POST", "/jobs", `{"path":"/etc/passwd"}`, http.StatusBadRequest)
	expect(t, server, "web", "POST", "/jobs", `{"sha256":"../../x"}`, http.StatusBadRequest)
	expect(t, server, "web", "POST", "/jobs", `{"sha256":"`+hashOf("x")+`","recipe":{"widths":[0]}}`, http.StatusBadRequest)

	req, err := http.NewRequestWithContext(context.Background(), "PUT", server.URL+original("x"), io.MultiReader(strings.NewReader("x")))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer web")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusLengthRequired {
		t.Fatalf("no length: %d", resp.StatusCode)
	}
	web := p.Service.Store.Project("web")
	if left, _ := os.ReadDir(web.StagingDir()); len(left) > 0 || web.HasOriginal(hashOf("x")) {
		t.Fatalf("left: %v", left)
	}
	expect(t, server, "web", "POST", "/jobs", jobFor("x"), http.StatusNotFound)
}

func TestTheOriginalsOfAProjectHaveALimit(t *testing.T) {
	p, _ := newProjects(t, "web", "shop")
	a, b := svg("a"), svg("b")
	p.MaxOriginalBytes = int64(len(a) + len(b) - 1)
	server := serveProjects(t, p)
	j := submit(t, server, "web", a)
	expect(t, server, "web", "PUT", original(b), b, http.StatusTooManyRequests)
	expect(t, server, "shop", "PUT", original(b), b, http.StatusCreated)
	startProjects(t, p)
	await(t, server, j.ID, store.Done)
	expect(t, server, "web", "PUT", original(b), b, http.StatusCreated)
}

// partialUpload starts an upload by hand that announces more bytes than it sends.
func partialUpload(t *testing.T, server *httptest.Server, data string, missing int) net.Conn {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "PUT %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer web\r\nContent-Length: %d\r\n\r\n%s", original(data), len(data)+missing, data); err != nil {
		t.Fatal(err)
	}

	return conn
}

func TestAStalledUploadEndsAndFreesItsRoom(t *testing.T) {
	p, _ := newProjects(t, "web")
	p.UploadIdle = 50 * time.Millisecond
	p.MaxOriginalBytes = 150
	server := serveProjects(t, p)
	conn := partialUpload(t, server, svg("a"), 20)
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	submit(t, server, "web", svg("b"))
}

func TestAnUploadInProgressCountsForTheLimit(t *testing.T) {
	p, _ := newProjects(t, "web")
	p.MaxOriginalBytes = 150
	server := serveProjects(t, p)
	conn := partialUpload(t, server, svg("a"), 20)
	web := p.Service.Store.Project("web")
	for range 500 {
		if entries, _ := os.ReadDir(web.StagingDir()); len(entries) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	expect(t, server, "web", "PUT", original(svg("b")), svg("b"), http.StatusTooManyRequests)
	_ = conn.Close()
	for range 500 {
		if status, _ := as(t, server, "web", "PUT", original(svg("b")), svg("b")); status == http.StatusCreated {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the room of a broken upload stays taken")
}

func TestProjectsTakeTurns(t *testing.T) {
	p, done := newProjects(t, "web", "shop", "blog")
	server := serveProjects(t, p)
	var last store.Job
	for _, name := range []string{"w1", "w2", "w3"} {
		last = submit(t, server, "web", svg(name))
	}
	submit(t, server, "blog", svg("b1"))
	submit(t, server, "blog", svg("b2"))

	// the order of a project survives a restart
	restarted := &service.Projects{Service: p.Service, Tokens: p.Tokens}
	again := serveProjects(t, restarted)
	startProjects(t, restarted)
	await(t, again, last.ID, store.Done)
	if got := done.String(); got != "w1 b1 w2 b2 w3" {
		t.Fatalf("order = %s", got)
	}
}

func TestAFullQueueOfAProjectIsNoFailedJob(t *testing.T) {
	p, _ := newProjects(t, "web", "shop")
	p.Service.QueueSize = 1
	server := serveProjects(t, p)
	submit(t, server, "web", svg("a"))
	expect(t, server, "web", "PUT", original(svg("b")), svg("b"), http.StatusCreated)
	expect(t, server, "web", "POST", "/jobs", jobFor(svg("b")), http.StatusTooManyRequests)
	if jobs, _ := os.ReadDir(filepath.Join(p.Service.Store.Project("web").Dir, "jobs")); len(jobs) != 1 {
		t.Fatalf("%d jobs", len(jobs))
	}
	submit(t, server, "shop", svg("b"))
}

func TestAnOriginalGoesAfterADayWithItsWaitingJobs(t *testing.T) {
	p, _ := newProjects(t, "web")
	server := serveProjects(t, p)
	j := submit(t, server, "web", svg("a"))
	expect(t, server, "web", "PUT", original(svg("b")), svg("b"), http.StatusCreated)
	now := p.Service.Now
	p.Service.Now = func() time.Time { return now().Add(service.Retention + time.Hour) }
	later := serveProjects(t, &service.Projects{Service: p.Service, Tokens: p.Tokens})
	expect(t, later, "web", "GET", "/jobs/"+j.ID, "", http.StatusNotFound)
	web := p.Service.Store.Project("web")
	if left, err := web.Originals(); err != nil || len(left) != 0 {
		t.Fatalf("originals = %v, %v", left, err)
	}
	if again := submit(t, later, "web", svg("a")); again.ID == j.ID {
		t.Fatal("the expired job came back")
	}
}

func TestTheDataOfAFormerProjectExpires(t *testing.T) {
	p, _ := newProjects(t, "web", "shop")
	server := serveProjects(t, p)
	submit(t, server, "web", svg("a"))
	now := p.Service.Now
	p.Service.Now = func() time.Time { return now().Add(service.Retention + time.Hour) }
	tokens, err := service.ParseTokens([]string{"shop:" + hashOf("shop")})
	if err != nil {
		t.Fatal(err)
	}
	serveProjects(t, &service.Projects{Service: p.Service, Tokens: tokens})
	web := p.Service.Store.Project("web")
	originals, err := web.Originals()
	jobs, jobsErr := web.Unfinished()
	if err != nil || jobsErr != nil || len(originals) > 0 || len(jobs) > 0 {
		t.Fatalf("left: %v, %v, %v, %v", originals, jobs, err, jobsErr)
	}
}

func TestErrorsNameNoPathOfTheService(t *testing.T) {
	p, _ := newProjects(t, "web")
	temp := os.TempDir()
	p.Service.Optimizer.Runner = runtest.NewScript().On("svgo", func(args []string) (run.Result, error) {
		return run.Result{}, &run.ToolError{Tool: "svgo", Code: 1, Stderr: "cannot read " + args[len(args)-1]}
	})
	server := serveProjects(t, p)
	broken := submit(t, server, "web", "plain text")
	failing := submit(t, server, "web", svg("a"))
	startProjects(t, p)
	if j := await(t, server, broken.ID, store.Failed); !strings.Contains(j.Error, "unsupported") || strings.Contains(j.Error, p.Service.Store.Dir) {
		t.Fatalf("error = %s", j.Error)
	}
	awaitNoOriginal(t, p.Service.Store.Project("web"), broken.SHA256)
	await(t, server, failing.ID, store.Done)
	body := expect(t, server, "web", "GET", "/media/"+failing.SHA256, "", http.StatusOK)
	if !strings.Contains(body, "cannot read") || strings.Contains(body, temp) {
		t.Fatalf("medium = %s", body)
	}
}

func TestAnOriginalStaysWhileAnotherJobNeedsIt(t *testing.T) {
	p, _ := newProjects(t, "web")
	started, release := make(chan struct{}, 2), make(chan struct{})
	p.Service.Optimizer.Runner = runtest.NewScript().On("svgo", func(args []string) (run.Result, error) {
		started <- struct{}{}
		<-release

		return run.Result{}, os.WriteFile(args[len(args)-1], []byte("<svg/>"), 0o600)
	})
	server := serveProjects(t, p)
	first := submit(t, server, "web", svg("a"))
	expect(t, server, "web", "POST", "/jobs", `{"sha256":"`+first.SHA256+`","recipe":{"preview":false}}`, http.StatusAccepted)
	startProjects(t, p)
	<-started
	release <- struct{}{}
	await(t, server, first.ID, store.Done)
	<-started
	if !p.Service.Store.Project("web").HasOriginal(first.SHA256) {
		t.Error("the original went before its last job")
	}
	release <- struct{}{}
}

func TestRootsKnowNeitherUploadsNorTokens(t *testing.T) {
	s, root := newService(t)
	path := animation(t, root, "a.gif")
	server := httptest.NewServer(s.Handler(nil))
	defer server.Close()
	if status, _ := as(t, server, "anything", "POST", "/jobs", `{"path":"`+path+`"}`); status != http.StatusAccepted {
		t.Fatalf("with a header: %d", status)
	}
	if status, _ := request(t, server, "PUT", original("x"), "x"); status != http.StatusNotFound {
		t.Fatalf("upload: %d", status)
	}
	if status, _ := request(t, server, "POST", "/jobs", jobFor("x")); status != http.StatusBadRequest {
		t.Fatalf("job by hash: %d", status)
	}
}

func TestProjectsNeedATokenAndAWritableStore(t *testing.T) {
	p, _ := newProjects(t)
	if err := p.Run(context.Background(), 1); err == nil {
		t.Fatal("no project must fail")
	}
	p, _ = newProjects(t, "web")
	p.Service.Store.Dir = animation(t, t.TempDir(), "blocker")
	if err := p.Prepare(); err == nil {
		t.Fatal("a broken store must fail")
	}
}

func TestTokensAreNeverLogged(t *testing.T) {
	p, _ := newProjects(t, "web")
	var log bytes.Buffer
	p.Service.Log = newLog(&log)
	server := serveProjects(t, p)
	expect(t, server, "wrong-secret", "GET", "/tools", "", http.StatusUnauthorized)
	expect(t, server, "wrong-secret", "GET", "/tools", "", http.StatusUnauthorized)
	if got := log.String(); !strings.Contains(got, "without a valid token") || strings.Count(got, "without a valid token") != 1 || strings.Contains(got, "wrong-secret") {
		t.Fatalf("log = %s", got)
	}
}

func newLog(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, nil))
}

func TestAStoredResultHasOneJobHoweverOftenItIsAskedFor(t *testing.T) {
	p, _ := newProjects(t, "web")
	server := serveProjects(t, p)
	j := submit(t, server, "web", svg("a"))
	startProjects(t, p)
	await(t, server, j.ID, store.Done)
	awaitNoOriginal(t, p.Service.Store.Project("web"), j.SHA256)
	expect(t, server, "web", "PUT", original(svg("a")), svg("a"), http.StatusCreated)
	first := expect(t, server, "web", "POST", "/jobs", jobFor(svg("a")), http.StatusAccepted)
	web := p.Service.Store.Project("web")
	if web.HasOriginal(j.SHA256) {
		t.Error("an original nobody needs stays")
	}
	for range 5 {
		again := expect(t, server, "web", "POST", "/jobs", jobFor(svg("a")), http.StatusAccepted)
		var a, b store.Job
		if json.Unmarshal([]byte(first), &a) != nil || json.Unmarshal([]byte(again), &b) != nil || a.ID != b.ID {
			t.Fatalf("%s and %s", first, again)
		}
	}
	if count, err := web.JobCount(); err != nil || count != 2 {
		t.Fatalf("%d jobs, %v", count, err)
	}
}

func TestARecipeOfAProjectHasLimits(t *testing.T) {
	p, _ := newProjects(t, "web")
	server := serveProjects(t, p)
	expect(t, server, "web", "PUT", original(svg("a")), svg("a"), http.StatusCreated)
	crops := func(n int) string {
		list := make([]string, n)
		for i := range list {
			list[i] = fmt.Sprintf(`{"name":"c%d","x":0,"y":0,"width":1,"height":1}`, i)
		}

		return strings.Join(list, ",")
	}
	widths := func(n int) string {
		list := make([]string, n)
		for i := range list {
			list[i] = fmt.Sprint(i + 1)
		}

		return strings.Join(list, ",")
	}
	for recipe, want := range map[string]int{
		`{"crops":[` + crops(21) + `]}`:                               http.StatusBadRequest,
		`{"widths":[` + widths(51) + `]}`:                             http.StatusBadRequest,
		`{"crops":[` + crops(20) + `],"widths":[` + widths(11) + `]}`: http.StatusBadRequest,
		`{"widths":[` + strings.Repeat("1,", maxRequest/2) + `1]}`:    http.StatusBadRequest,
		`{"crops":[` + crops(20) + `],"widths":[` + widths(10) + `]}`: http.StatusAccepted,
		`{"widths":[` + strings.Repeat("1,", 1000) + `1]}`:            http.StatusAccepted,
	} {
		body := expect(t, server, "web", "POST", "/jobs", `{"sha256":"`+hashOf(svg("a"))+`","recipe":`+recipe+`}`, want)
		if strings.Count(body, "1,") > 300 {
			t.Errorf("repetitions are stored: %d bytes", len(body))
		}
	}
}

// maxRequest is more than a project may send as JSON.
const maxRequest = 64<<10 + 1

func TestJobsWaitWhileTheResultsHaveNoRoom(t *testing.T) {
	p, done := newProjects(t, "web", "shop")
	p.HoldRetry = 10 * time.Millisecond
	// one result takes several blocks, so the first one fills the room
	p.MaxOriginalBytes = 8192
	server := serveProjects(t, p)
	first := submit(t, server, "web", svg("w1"))
	second := submit(t, server, "web", svg("w2"))
	submit(t, server, "shop", svg("s1"))
	startProjects(t, p)
	await(t, server, first.ID, store.Done)
	for range 500 {
		if strings.Contains(done.String(), "s1") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if got := done.String(); got != "w1 s1" {
		t.Fatalf("order = %s", got)
	}
	expect(t, server, "web", "DELETE", "/media/"+first.SHA256+"/results/"+first.Recipe, "", http.StatusNoContent)
	await(t, server, second.ID, store.Done)
}

func TestABodyThatNeverComesDoesNotHoldAnAnswer(t *testing.T) {
	p, _ := newProjects(t, "web")
	server := serveProjects(t, p)
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err = fmt.Fprint(conn, "POST /jobs HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestAnUploadWithoutALengthIsRefused(t *testing.T) {
	p, _ := newProjects(t, "web")
	handler := p.Handler(nil)
	req := httptest.NewRequestWithContext(context.Background(), "PUT", original(""), http.NoBody)
	req.Header.Set("Authorization", "Bearer web")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusLengthRequired {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestAnExpiredOriginalGoesBetweenTwoJobs(t *testing.T) {
	p, _ := newProjects(t, "web")
	var mu sync.Mutex
	var ahead time.Duration
	now := p.Service.Now
	p.Service.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()

		return now().Add(ahead)
	}
	p.Service.Optimizer.Runner = runtest.NewScript().On("svgo", func(args []string) (run.Result, error) {
		mu.Lock()
		ahead += service.Retention + time.Hour
		mu.Unlock()
		// the check of every minute and of a start leaves a medium at work alone
		if err := p.Prepare(); err != nil {
			return run.Result{}, err
		}
		if !p.Service.Store.Project("web").HasOriginal(hashOf(svg("a"))) {
			return run.Result{}, errors.New("the original went during the work")
		}

		return run.Result{}, os.WriteFile(args[len(args)-1], []byte("<svg/>"), 0o600)
	})
	server := serveProjects(t, p)
	first := submit(t, server, "web", svg("a"))
	var second store.Job
	body := expect(t, server, "web", "POST", "/jobs", `{"sha256":"`+first.SHA256+`","recipe":{"preview":false}}`, http.StatusAccepted)
	if err := json.Unmarshal([]byte(body), &second); err != nil {
		t.Fatal(err)
	}
	startProjects(t, p)
	await(t, server, first.ID, store.Done)
	for range 500 {
		if status, _ := as(t, server, "web", "GET", "/jobs/"+second.ID, ""); status == http.StatusNotFound {
			if p.Service.Store.Project("web").HasOriginal(first.SHA256) {
				t.Fatal("the original stays")
			}

			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the waiting job outlived its original")
}

// awaitNoOriginal waits for an original to go: its job shows the end a moment earlier.
func awaitNoOriginal(t *testing.T, project store.Store, sha string) {
	t.Helper()
	for range 500 {
		if !project.HasOriginal(sha) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the original outlived its job")
}
