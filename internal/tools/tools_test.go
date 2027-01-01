package tools_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/tollwerk/lean-media/internal/run"
	"github.com/tollwerk/lean-media/internal/run/runtest"
	"github.com/tollwerk/lean-media/internal/tools"
)

func TestCheckReadsVersionsAndReportsFailures(t *testing.T) {
	list := []tools.Tool{
		{Name: "cjxl", Args: []string{"--version"}, Pattern: regexp.MustCompile(`v(\d+\.\d+\.\d+)`)},
		{Name: "cwebp", Args: []string{"-version"}, Pattern: regexp.MustCompile(`(\d+\.\d+\.\d+)`)},
		{Name: "primitive", Args: []string{"-i", "{dir}/sample.png"}, BuildInfo: true},
		{Name: "pngquant", Args: []string{"--version"}, Pattern: regexp.MustCompile(`(\d+)`)},
		{Name: "missing", Args: []string{"--version"}},
		{Name: "ssimulacra2", VersionOf: "cjxl"},
		{Name: "go", BuildInfo: true},
	}
	s := runtest.NewScript().
		On("cjxl", runtest.Print("cjxl v0.11.2 [AVX2]\n")).
		On("cwebp", func([]string) (run.Result, error) { return run.Result{Stderr: []byte("1.5.0\n")}, nil }).
		On("primitive", func(args []string) (run.Result, error) {
			if _, err := os.Stat(args[1]); err != nil {
				return run.Result{}, err
			}

			return run.Result{}, nil
		}).
		On("pngquant", runtest.Print("no digits")).
		On("ssimulacra2", runtest.Print("100.00000000")).
		On("go", runtest.Print(""))
	got := tools.Check(context.Background(), s, list)
	want := []tools.Status{
		{Name: "cjxl", Version: "0.11.2", OK: true},
		{Name: "cwebp", Version: "1.5.0", OK: true},
		{Name: "primitive", OK: true},
		{Name: "pngquant", OK: true},
	}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("%d: got %+v, want %+v", i, got[i], w)
		}
	}
	if got[4].OK || got[4].Error == "" {
		t.Fatalf("missing tool: %+v", got[4])
	}
	if got[5].Version != "0.11.2" || !got[6].OK {
		t.Fatalf("derived versions: %+v", got[5:])
	}
	if v := tools.Versions(got); v["cjxl"] != "0.11.2" || len(v) != 6 {
		t.Fatalf("versions = %v", v)
	}
	if tools.Summary(got) != "missing" {
		t.Fatalf("summary = %q", tools.Summary(got))
	}
}

func TestEveryToolOfTheListHasAName(t *testing.T) {
	for _, tool := range tools.All {
		if tool.Name == "" {
			t.Fatal("tool without name")
		}
	}
	if len(tools.All) != 16 {
		t.Fatalf("got %d tools", len(tools.All))
	}
}

func TestCheckReadsTheVersionFromAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cjpegli.version")
	if err := os.WriteFile(path, []byte("0.12.0-c7d342c2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := runtest.NewScript().On("cjpegli", runtest.Print("")).On("other", runtest.Print(""))
	got := tools.Check(context.Background(), s, []tools.Tool{
		{Name: "cjpegli", VersionFile: path},
		{Name: "other", VersionFile: path + ".missing"},
	})
	if got[0].Version != "0.12.0-c7d342c2" || !got[0].OK {
		t.Fatalf("with the file: %+v", got[0])
	}
	if got[1].Version != "" || !got[1].OK {
		t.Fatalf("without the file: %+v", got[1])
	}
}
