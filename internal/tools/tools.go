// Package tools lists the external programs of lean-media, reads their
// versions and checks that each one runs.
package tools

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/tollwerk/lean-media/internal/run"
)

// Tool is one external program and the call that checks it.
type Tool struct {
	// Pattern finds the version in the output; the first group is the version.
	Pattern *regexp.Regexp
	Name    string
	// VersionOf takes the version from another tool of the same build.
	VersionOf string
	// VersionFile names a file with the version, for a program that does not tell it.
	VersionFile string
	// Args of the self-test; {dir} stands for a folder holding sample.png.
	Args []string
	// BuildInfo reads the version from the Go build information of the program.
	BuildInfo bool
}

// Status is the outcome of the self-test of one tool.
type Status struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Error   string `json:"error,omitempty"`
	OK      bool   `json:"ok"`
}

var semver = regexp.MustCompile(`v?(\d+\.\d+(?:\.\d+)?)`)

// All are the tools lean-media calls. Tools without a version option run on
// a small sample image instead.
var All = []Tool{
	{Name: "vips", Args: []string{"--version"}, Pattern: semver},
	{Name: "vipsheader", Args: []string{"--version"}, Pattern: semver},
	{Name: "cjpegli", Args: []string{"{dir}/sample.png", "{dir}/sample.jpg"}, VersionFile: "/usr/local/share/lean-media/cjpegli.version"},
	{Name: "cjxl", Args: []string{"--version"}, Pattern: semver},
	{Name: "djxl", Args: []string{"--version"}, Pattern: semver},
	{Name: "ssimulacra2", Args: []string{"{dir}/sample.png", "{dir}/sample.png"}, VersionOf: "cjxl"},
	{Name: "avifenc", Args: []string{"--version"}, Pattern: semver},
	{Name: "avifdec", Args: []string{"--version"}, Pattern: semver},
	{Name: "cwebp", Args: []string{"-version"}, Pattern: semver},
	{Name: "dwebp", Args: []string{"-version"}, Pattern: semver},
	{Name: "oxipng", Args: []string{"--version"}, Pattern: semver},
	{Name: "pngquant", Args: []string{"--version"}, Pattern: semver},
	{Name: "svgo", Args: []string{"--version"}, Pattern: semver},
	{Name: "primitive", Args: []string{"-i", "{dir}/sample.png", "-o", "{dir}/sample.svg", "-n", "1", "-s", "8"}, BuildInfo: true},
	{Name: "ffmpeg", Args: []string{"-version"}, Pattern: semver},
	{Name: "ffprobe", Args: []string{"-version"}, Pattern: semver},
}

// sampleSize is the edge of the sample image; SSIMULACRA 2 needs at least 8 pixels.
const sampleSize = 16

// Check calls every tool once and returns its version and state.
func Check(ctx context.Context, runner run.Runner, list []Tool) []Status {
	out := make([]Status, len(list))
	dir, err := sample()
	if err != nil {
		for i := range list {
			out[i] = Status{Name: list[i].Name, Error: err.Error()}
		}

		return out
	}
	defer func() { _ = os.RemoveAll(dir) }()
	var wg sync.WaitGroup
	for i := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = check(ctx, runner, &list[i], dir)
		}()
	}
	wg.Wait()
	versions := Versions(out)
	for i := range list {
		if list[i].VersionOf != "" && out[i].OK {
			out[i].Version = versions[list[i].VersionOf]
		}
	}

	return out
}

// sample writes a small image for the tools without a version option.
func sample() (string, error) {
	dir, err := os.MkdirTemp("", "lean-media-check-")
	if err != nil {
		return "", fmt.Errorf("self-test: %w", err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, sampleSize, sampleSize))
	for y := range sampleSize {
		for x := range sampleSize {
			img.Set(x, y, color.NRGBA{R: uint8(x * sampleSize & 0xff), G: uint8(y * sampleSize & 0xff), B: 128, A: 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return "", fmt.Errorf("self-test: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sample.png"), b.Bytes(), 0o600); err != nil {
		return "", fmt.Errorf("self-test: %w", err)
	}

	return dir, nil
}

func check(ctx context.Context, runner run.Runner, t *Tool, dir string) Status {
	s := Status{Name: t.Name}
	args := make([]string, len(t.Args))
	for i, a := range t.Args {
		args[i] = strings.ReplaceAll(a, "{dir}", dir)
	}
	result, err := runner.Run(ctx, t.Name, args...)
	if err != nil {
		s.Error = err.Error()
		return s
	}
	s.OK = true
	switch {
	case t.Pattern != nil:
		output := string(result.Stdout) + "\n" + string(result.Stderr)
		if m := t.Pattern.FindStringSubmatch(output); m != nil {
			s.Version = m[1]
		}
	case t.BuildInfo:
		s.Version = buildVersion(t.Name)
	case t.VersionFile != "":
		s.Version = fileVersion(t.VersionFile)
	}

	return s
}

// fileVersion reads the version the image notes for a program; without the file there is none.
func fileVersion(path string) string {
	content, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(content))
}

// buildVersion reads the module version of a Go program from its build information.
func buildVersion(name string) string {
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, dep := range info.Deps {
		if strings.HasSuffix(dep.Path, "/"+name) {
			return dep.Version
		}
	}

	return info.Main.Version
}

// Versions maps the name of every working tool to its version.
func Versions(statuses []Status) map[string]string {
	v := map[string]string{}
	for _, s := range statuses {
		if s.OK {
			v[s.Name] = s.Version
		}
	}

	return v
}

// Failing returns the names of the tools that failed their self-test.
func Failing(statuses []Status) []string {
	var names []string
	for _, s := range statuses {
		if !s.OK {
			names = append(names, s.Name)
		}
	}

	return names
}

// Summary joins the failing tools for a message.
func Summary(statuses []Status) string {
	return strings.Join(Failing(statuses), ", ")
}
