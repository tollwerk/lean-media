package cli_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color/palette"
	"image/gif"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/cli"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run/runtest"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/tools"
)

var testTools = []tools.Tool{{Name: "cjxl", Args: []string{"--version"}, Pattern: nil}}

type harness struct {
	app    *cli.App
	out    *bytes.Buffer
	err    *bytes.Buffer
	env    map[string]string
	script *runtest.Script
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{out: &bytes.Buffer{}, err: &bytes.Buffer{}, env: map[string]string{"LEAN_MEDIA_STORE": t.TempDir()}, script: runtest.NewScript().On("cjxl", runtest.Print("cjxl v0.11.2"))}
	h.app = &cli.App{Stdout: h.out, Stderr: h.err, Runner: h.script, Getenv: func(k string) string { return h.env[k] }, Version: "1.2.3", Tools: testTools}

	return h
}

func (h *harness) run(args ...string) int {
	h.out.Reset()
	h.err.Reset()

	return h.app.Run(context.Background(), args)
}

func animation(t *testing.T) string {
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
	path := filepath.Join(t.TempDir(), "a.gif")
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestVersionHelpAndUsageErrors(t *testing.T) {
	h := newHarness(t)
	if code := h.run("version"); code != 0 || h.out.String() != "lean-media 1.2.3\n" {
		t.Fatalf("version: %d %q", code, h.out)
	}
	if code := h.run("help"); code != 0 || !strings.Contains(h.out.String(), "Usage:") {
		t.Fatalf("help: %d", code)
	}
	for _, args := range [][]string{{}, {"bogus"}, {"info"}, {"info", "--nope", "x"}, {"optimize"}, {"faststart", "x"}, {"tools", "x"}, {"serve"}, {"serve", "--root", "/no/such/dir"}} {
		if code := h.run(args...); code != cli.ExitUsage {
			t.Errorf("%v: exit %d, stderr %s", args, code, h.err)
		}
	}
}

func TestInfoPrintsTheAnalysisAndStoredResults(t *testing.T) {
	h := newHarness(t)
	path := animation(t)
	if code := h.run("optimize", path); code != 0 {
		t.Fatalf("optimize: %d %s", code, h.err)
	}
	if code := h.run("info", path); code != 0 {
		t.Fatalf("info: %d %s", code, h.err)
	}
	var doc struct {
		Analysis struct{ Kind string } `json:"analysis"`
		Results  []json.RawMessage     `json:"results"`
	}
	if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Analysis.Kind != "animation" || len(doc.Results) != 1 {
		t.Fatalf("document = %s", h.out)
	}
	if code := h.run("info", "/no/such/file"); code != cli.ExitMedium {
		t.Fatalf("missing file: %d", code)
	}
	h.env["LEAN_MEDIA_STORE"] = path
	if code := h.run("info", path); code != cli.ExitMedium {
		t.Fatalf("broken store: %d", code)
	}
}

func TestOptimiseReadsRecipesAndWritesIntoAFolder(t *testing.T) {
	h := newHarness(t)
	path := animation(t)
	out := t.TempDir()
	if code := h.run("optimize", path, "--width", "2", "--out", out); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if _, err := os.Stat(filepath.Join(out, "default-3.gif")); err != nil {
		t.Fatal(err)
	}
	recipeFile := filepath.Join(t.TempDir(), "r.json")
	if err := os.WriteFile(recipeFile, []byte(`{"widths":[2],"preview":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run("optimize", "--recipe", recipeFile, path); code != 0 || !strings.Contains(h.out.String(), `"recipe"`) {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	broken := filepath.Join(t.TempDir(), "b.json")
	if err := os.WriteFile(broken, []byte(`{"widths":[0]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"optimize", path, "--recipe", recipeFile, "--width", "2"},
		{"optimize", path, "--recipe", "/no/such/recipe.json"},
		{"optimize", path, "--recipe", broken},
		{"optimize", path, "--width", "wide"},
		{"optimize", path, "--width", "0"},
	} {
		if code := h.run(args...); code != cli.ExitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	text := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(text, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run("optimize", text, "--out", out); code != cli.ExitMedium {
		t.Fatalf("unsupported: exit %d", code)
	}
}

func TestToolsReportsTheSelfTest(t *testing.T) {
	h := newHarness(t)
	if code := h.run("tools"); code != 0 || !strings.Contains(h.out.String(), `"ok": true`) {
		t.Fatalf("exit %d: %s", code, h.out)
	}
	h.script.On("cjxl", runtest.Fail(127, "not found"))
	if code := h.run("tools"); code != cli.ExitTooling {
		t.Fatalf("failing tool: exit %d", code)
	}
	if code := h.run("optimize", animation(t)); code != cli.ExitTooling {
		t.Fatalf("optimize with failing tool: exit %d", code)
	}
}

func mp4(indexAtEnd bool) []byte {
	box := func(kind string, payload []byte) []byte {
		b := binary.BigEndian.AppendUint32(nil, u32(8+len(payload)))
		return append(append(b, kind...), payload...)
	}
	ftyp, mdat, moov := box("ftyp", []byte("isom")), box("mdat", []byte("xx")), box("moov", nil)
	if indexAtEnd {
		return bytes.Join([][]byte{ftyp, mdat, moov}, nil)
	}

	return bytes.Join([][]byte{ftyp, moov, mdat}, nil)
}

func TestFaststartWritesANewFile(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.mp4"), filepath.Join(dir, "out.mp4")
	if err := os.WriteFile(in, mp4(true), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run("faststart", in, out); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if got, _ := fs.ReadFile(os.DirFS(dir), "out.mp4"); !bytes.Equal(got, mp4(false)) {
		t.Fatalf("output = % x", got)
	}
	if code := h.run("faststart", out, filepath.Join(dir, "again.mp4")); code != 0 || !strings.Contains(h.err.String(), "already at the front") {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if code := h.run("faststart", in, in); code != cli.ExitUsage {
		t.Fatalf("same file: exit %d", code)
	}
	if code := h.run("faststart", filepath.Join(dir, "missing.mp4"), out); code != cli.ExitMedium {
		t.Fatalf("missing: exit %d", code)
	}
}

func TestServeRunsTheServiceUntilTheServerStops(t *testing.T) {
	h := newHarness(t)
	path := animation(t)
	root := filepath.Dir(path)
	var status int
	h.app.Serve = func(_ context.Context, srv *http.Server) error {
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/jobs", strings.NewReader(`{"path":"`+path+`"}`)))
		status = rec.Code

		return errors.New("stopped")
	}
	h.env["LEAN_MEDIA_ROOT"] = root
	if code := h.run("serve", "--listen", "127.0.0.1:0"); code != cli.ExitMedium || status != http.StatusAccepted {
		t.Fatalf("exit %d, status %d: %s", code, status, h.err)
	}
	h.script.On("cjxl", runtest.Fail(1, "broken"))
	if code := h.run("serve", "--root", root); code != cli.ExitMedium || !strings.Contains(h.err.String(), "failed their self-test") {
		t.Fatalf("exit %d: %s", code, h.err)
	}
}

func TestListenAndServeStopsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	srv := &http.Server{Addr: "127.0.0.1:0", Handler: http.NotFoundHandler()}
	done := make(chan error)
	go func() { done <- cli.ListenAndServe(ctx, srv) }()
	cancel()
	if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
		t.Fatal(err)
	}
	if err := cli.ListenAndServe(context.Background(), &http.Server{Addr: "256.0.0.1:1"}); err == nil {
		t.Fatal("an invalid address must fail")
	}
}

func TestEnvironmentSetsTheOptions(t *testing.T) {
	h := newHarness(t)
	h.env["LEAN_MEDIA_WORKERS"] = "1"
	h.env["LEAN_MEDIA_TIMEOUT"] = "1s"
	h.env["LEAN_MEDIA_MAX_BYTES"] = "10"
	h.app.Runner = nil
	if code := h.run("info", animation(t)); code != cli.ExitMedium || !strings.Contains(h.err.String(), "exceeds the limits") {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	_ = run.Exec{}
}

// u32 converts a length for a test fixture; fixtures are far below 4 GiB.
func u32(n int) uint32 {
	if n < 0 || n > math.MaxUint32 {
		panic("fixture too large")
	}

	return uint32(n)
}

func TestInvalidEnvironmentValuesAreUsageErrors(t *testing.T) {
	for name, value := range map[string]string{"LEAN_MEDIA_MAX_PIXELS": "abc", "LEAN_MEDIA_TIMEOUT": "soon"} {
		h := newHarness(t)
		h.env[name] = value
		if code := h.run("info", animation(t)); code != cli.ExitUsage || !strings.Contains(h.err.String(), name) {
			t.Fatalf("%s: exit %d: %s", name, code, h.err)
		}
	}
	h := newHarness(t)
	h.env["LEAN_MEDIA_ROOT"] = t.TempDir() + ":"
	if code := h.run("serve"); code != cli.ExitUsage || !strings.Contains(h.err.String(), "empty entry") {
		t.Fatalf("empty root: exit %d: %s", code, h.err)
	}
}

func TestWidthsMustBePlainNumbers(t *testing.T) {
	for _, w := range []string{"007", "+5", "x"} {
		h := newHarness(t)
		if code := h.run("optimize", animation(t), "--width", w); code != cli.ExitUsage || !strings.Contains(h.err.String(), "plain whole number") {
			t.Fatalf("%s: exit %d: %s", w, code, h.err)
		}
	}
	h := newHarness(t)
	if code := h.run("optimize", animation(t), "--width", "0"); code != cli.ExitUsage {
		t.Fatalf("width 0: exit %d: %s", code, h.err)
	}
}

func TestAMissingToolEndsWithTheToolingCode(t *testing.T) {
	h := newHarness(t)
	h.app.Runner = run.Exec{}
	t.Setenv("PATH", t.TempDir())
	data := mp4(false)
	path := filepath.Join(t.TempDir(), "v.mp4")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run("info", path); code != cli.ExitTooling {
		t.Fatalf("exit %d: %s", code, h.err)
	}
}
