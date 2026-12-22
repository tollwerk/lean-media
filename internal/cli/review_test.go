package cli_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/cli"
)

func TestNegativeLimitsAreUsageErrors(t *testing.T) {
	h := newHarness(t)
	path := animation(t)
	for _, option := range []string{"--max-pixels", "--max-bytes", "--workers"} {
		if code := h.run("info", path, option, "-1"); code != cli.ExitUsage {
			t.Errorf("%s -1: exit %d", option, code)
		}
	}
	for _, option := range []string{"--timeout", "--max-duration"} {
		if code := h.run("info", path, option, "-1s"); code != cli.ExitUsage {
			t.Errorf("%s -1s: exit %d", option, code)
		}
	}
	h.env["LEAN_MEDIA_MAX_PIXELS"] = "-5"
	if code := h.run("info", path); code != cli.ExitUsage {
		t.Errorf("environment: exit %d", code)
	}
	delete(h.env, "LEAN_MEDIA_MAX_PIXELS")
	if code := h.run("info", path, "--max-pixels", "0", "--workers", "0"); code != cli.ExitOK {
		t.Errorf("zero: exit %d: %s", code, h.err)
	}
}

func TestFaststartKeepsTheLimitsAndTakesOnlyFiles(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.mp4"), filepath.Join(dir, "out.mp4")
	if err := os.WriteFile(in, mp4(true), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run("faststart", in, out, "--max-bytes", "10"); code != cli.ExitMedium || !strings.Contains(h.err.String(), "exceeds the limits") {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("output written: %v", err)
	}
	if code := h.run("faststart", dir, out); code != cli.ExitMedium || !strings.Contains(h.err.String(), "not a regular file") {
		t.Fatalf("folder: exit %d: %s", code, h.err)
	}
}

func TestInfoTakesARelativePath(t *testing.T) {
	h := newHarness(t)
	path := animation(t)
	t.Chdir(filepath.Dir(path))
	if code := h.run("info", filepath.Base(path)); code != cli.ExitOK || !strings.Contains(h.out.String(), `"kind": "animation"`) {
		t.Fatalf("exit %d: %s", code, h.err)
	}
}

func TestServeEndsWhenTheStoreIsNotWritable(t *testing.T) {
	h := newHarness(t)
	path := animation(t)
	served := false
	h.app.Serve = func(context.Context, *http.Server) error {
		served = true
		return errors.New("stopped")
	}
	h.env["LEAN_MEDIA_STORE"] = filepath.Join(path, "store")
	if code := h.run("serve", "--root", filepath.Dir(path)); code != cli.ExitMedium || served || !strings.Contains(h.err.String(), "not writable") {
		t.Fatalf("exit %d, served %v: %s", code, served, h.err)
	}
}
