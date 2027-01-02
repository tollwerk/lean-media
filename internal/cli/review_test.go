package cli_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tollwerk/lean-media/internal/cli"
)

func TestNegativeLimitsAreUsageErrors(t *testing.T) {
	h := newHarness(t)
	path := animation(t)
	for _, option := range []string{"--max-pixels", "--max-bytes", "--max-image-bytes", "--workers"} {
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

func TestServeTakesEitherRootsOrTokens(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	root := t.TempDir()
	for name, c := range map[string]struct {
		env  map[string]string
		want string
		args []string
	}{
		"neither":          {args: nil, want: "not both"},
		"both":             {args: []string{"--root", root, "--token", "web:" + hash}, want: "not both"},
		"both, one by env": {args: []string{"--root", root}, env: map[string]string{"LEAN_MEDIA_TOKEN": "web:" + hash}, want: "not both"},
		"bad project":      {args: []string{"--token", "../x:" + hash}, want: "lowercase letters"},
		"no hash":          {args: []string{"--token", "web:secret"}, want: "no SHA-256"},
		"token alone":      {args: []string{"--token", "secret"}, want: "no SHA-256"},
		"shared token":     {args: []string{"--token", "web:" + hash, "--token", "shop:" + hash}, want: "same token"},
		"negative limit":   {args: []string{"--token", "web:" + hash, "--max-original-bytes", "-1"}, want: "cannot be negative"},
		"bad limit":        {args: []string{"--token", "web:" + hash}, env: map[string]string{"LEAN_MEDIA_MAX_ORIGINAL_BYTES": "x"}, want: "MAX_ORIGINAL_BYTES"},
	} {
		h := newHarness(t)
		for k, v := range c.env {
			h.env[k] = v
		}
		if code := h.run(append([]string{"serve"}, c.args...)...); code != cli.ExitUsage || !strings.Contains(h.err.String(), c.want) {
			t.Errorf("%s: exit %d: %s", name, code, h.err)
		}
		if strings.Contains(h.err.String(), "secret") {
			t.Errorf("%s: the message repeats the entry", name)
		}
	}
}

func TestServeAsksProjectsForTheirToken(t *testing.T) {
	h := newHarness(t)
	var without, with int
	h.app.Serve = func(ctx context.Context, srv *http.Server) error {
		for token, status := range map[string]*int{"": &without, "Bearer second": &with} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/tools", http.NoBody)
			req.Header.Set("Authorization", token)
			srv.Handler.ServeHTTP(rec, req)
			*status = rec.Code
		}

		return errors.New("stopped")
	}
	h.env["LEAN_MEDIA_TOKEN"] = fmt.Sprintf("web:%x,web:%x", sha256.Sum256([]byte("first")), sha256.Sum256([]byte("second")))
	if code := h.run("serve"); code != cli.ExitMedium || without != http.StatusUnauthorized || with != http.StatusOK {
		t.Fatalf("exit %d, without %d, with %d: %s", code, without, with, h.err)
	}
}
