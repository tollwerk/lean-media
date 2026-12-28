// Package optimize produces the smallest files of a medium that keep the
// quality target: renditions with fallback and variants for images, the SVGO
// result for vector graphics, videos for animated GIF and a reordered file for
// MP4.
package optimize

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/analyze"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/recipe"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/work"
)

// Self names lean-media in the tool field of files it writes itself.
const Self = "lean-media"

// ErrInputInOutput reports an output file that is the input itself.
var ErrInputInOutput = errors.New("an output file would replace the input")

// Optimizer runs recipes on media.
type Optimizer struct {
	Runner run.Runner
	// Versions maps a tool to its version, for the tool field of the report.
	Versions map[string]string
	slots    chan struct{}
	// MaxPixels bounds the area of a rendition; zero means no limit.
	MaxPixels int64
	// Workers limits the renditions computed at the same time; zero means the number of CPUs.
	Workers int
	once    sync.Once
}

// job is the state of one optimization.
type job struct {
	o      *Optimizer
	medium *analyze.Medium
	recipe *recipe.Recipe
	work   string
	out    *os.Root
	errors []report.Failure
	mu     sync.Mutex
}

// Optimize applies the recipe to the medium and writes the produced files into out.
func (o *Optimizer) Optimize(ctx context.Context, m *analyze.Medium, r *recipe.Recipe, out string) (report.Result, error) {
	o.once.Do(func() {
		n := o.Workers
		if n <= 0 {
			n = runtime.NumCPU()
		}
		o.slots = make(chan struct{}, n)
	})
	if err := os.MkdirAll(out, 0o750); err != nil {
		return report.Result{}, fmt.Errorf("optimize: %w", err)
	}
	dir, err := work.New("", "lean-media-")
	if err != nil {
		return report.Result{}, fmt.Errorf("optimize: %w", err)
	}
	defer func() { _ = dir.Close() }()
	ctx = run.InDir(ctx, dir.Path)

	root, err := os.OpenRoot(out)
	if err != nil {
		return report.Result{}, fmt.Errorf("optimize: %w", err)
	}
	defer func() { _ = root.Close() }()
	j := &job{o: o, medium: m, recipe: r, work: dir.Path, out: root}
	result := report.Result{Recipe: r.Hash(), Created: time.Now().UTC().Format(time.RFC3339)}
	switch m.Analysis.Kind {
	case report.KindPhoto, report.KindGraphic:
		err = j.raster(ctx, &result)
	case report.KindVector:
		result.Vector, err = j.vector(ctx)
	case report.KindAnimation:
		if result.Renditions, err = j.animation(); err == nil {
			result.Video, err = j.video(ctx)
		}
	case report.KindVideo, report.KindAudio:
		result.Faststart, err = j.faststart()
	default:
		err = fmt.Errorf("unknown kind %q", m.Analysis.Kind)
	}
	if err == nil {
		// the rule holds for every caller: a changed input fails the job
		err = m.Unchanged()
	}
	if err != nil {
		return report.Result{}, fmt.Errorf("optimize %s: %w", m.File.Name, err)
	}
	result.Errors = j.errors
	if result.Errors == nil {
		result.Errors = []report.Failure{}
	}

	return result, nil
}

// tool returns the name and version of a tool for the report.
func (o *Optimizer) tool(name string) string {
	if v, ok := o.Versions[name]; ok && v != "" {
		return name + " " + v
	}

	return name
}

// call runs a tool; the context carries the working directory of the job.
func (j *job) call(ctx context.Context, tool string, args ...string) error {
	_, err := j.o.Runner.Run(ctx, tool, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", tool, err)
	}

	return nil
}

// fail records a failed tool call that does not stop the job.
func (j *job) fail(err error) {
	f := report.Failure{Tool: "", Code: -1, Message: err.Error()}
	var toolErr *run.ToolError
	if errors.As(err, &toolErr) {
		f.Tool, f.Code = toolErr.Tool, toolErr.Code
		f.Message = toolErr.Stderr
		if f.Message == "" && toolErr.Err != nil {
			f.Message = toolErr.Err.Error()
		}
	}
	j.mu.Lock()
	j.errors = append(j.errors, f)
	j.mu.Unlock()
}

// path returns a path in the working directory.
func (j *job) path(name string) string {
	return filepath.Join(j.work, name)
}

// keep copies a file from the working directory into the output directory.
func (j *job) keep(src, name string) (int64, error) {
	if err := j.notInput(name); err != nil {
		return 0, err
	}
	in, err := os.Open(filepath.Clean(src))
	if err != nil {
		return 0, fmt.Errorf("keep %s: %w", name, err)
	}
	defer func() { _ = in.Close() }()
	out, err := j.out.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, fmt.Errorf("keep %s: %w", name, err)
	}
	n, err := io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return 0, fmt.Errorf("keep %s: %w", name, err)
	}

	return n, nil
}

// notInput refuses an output name that already names the input, so writing
// it would change the input.
func (j *job) notInput(name string) error {
	existing, err := j.out.Stat(name)
	if err != nil {
		return nil
	}
	input, err := os.Stat(j.medium.Path)
	if err == nil && os.SameFile(existing, input) {
		return fmt.Errorf("%w: %s", ErrInputInOutput, name)
	}

	return nil
}

// size returns the size of a file, or -1 if it cannot be read.
func size(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}

	return info.Size()
}
