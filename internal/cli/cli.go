// Package cli implements the command line of lean-media.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tollwerk/lean-media/internal/analyze"
	"github.com/tollwerk/lean-media/internal/mp4"
	"github.com/tollwerk/lean-media/internal/optimize"
	"github.com/tollwerk/lean-media/internal/recipe"
	"github.com/tollwerk/lean-media/internal/report"
	"github.com/tollwerk/lean-media/internal/run"
	"github.com/tollwerk/lean-media/internal/service"
	"github.com/tollwerk/lean-media/internal/store"
	"github.com/tollwerk/lean-media/internal/tools"
)

// Exit codes.
const (
	ExitOK      = 0
	ExitMedium  = 1
	ExitUsage   = 2
	ExitTooling = 3
)

const usage = `lean-media analyzes and optimizes images, vector graphics, video and audio.

Usage:
  lean-media info <file>                  print the analysis and every stored result as JSON
  lean-media optimize <file> [options]    compute variants and print the result as JSON
      --recipe <file.json>                recipe; default: one crop, the full width, all formats
      --width <px>                        shortcut for one width, may repeat
      --out <dir>                         write the files here instead of into the store
  lean-media faststart <file> <out>       write the MP4 with its index at the front
  lean-media serve [options]              run the HTTP service
      --listen <addr>                     default :8080
      --root <dir>                        directory whose files requests may name, may repeat
      --token <project>:<sha256>          project and the SHA-256 of its token, may repeat
      --max-original-bytes <n>            originals per project, default 10737418240, 0: no limit
  lean-media tools                        print every tool with its version and a self-test result
  lean-media version

Common options, each also as environment variable LEAN_MEDIA_<NAME>:
  --store <dir>          default ./.lean-media
  --workers <n>          default and 0: number of CPUs
  --timeout <duration>   per tool call, default 5m, 0: no limit
  --max-pixels <n>       default 100000000, 0: no limit
  --max-bytes <n>        default 4294967296, 0: no limit
  --max-image-bytes <n>  images and SVG, default and 0: 268435456
  --max-duration <dur>   default 4h, 0: no limit
`

// App holds what the commands need from outside; tests replace it.
type App struct {
	Stdout  io.Writer
	Stderr  io.Writer
	Runner  run.Runner
	Getenv  func(string) string
	Serve   func(ctx context.Context, srv *http.Server) error
	Version string
	Tools   []tools.Tool
}

// options are the common options.
type options struct {
	store       string
	workers     int
	timeout     time.Duration
	maxPixels   int64
	maxBytes    int64
	maxImage    int64
	maxDuration time.Duration
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// usageError reports wrong usage.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// toolError reports a missing or failing tool.
type toolError struct{ msg string }

func (e toolError) Error() string { return e.msg }

// Run executes one command and returns its exit code.
func (a *App) Run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(a.Stderr, usage)
		return ExitUsage
	}
	var err error
	switch args[0] {
	case "info":
		err = a.info(ctx, args[1:])
	case "optimize":
		err = a.optimize(ctx, args[1:])
	case "faststart":
		err = a.faststart(args[1:])
	case "serve":
		err = a.serve(ctx, args[1:])
	case "tools":
		err = a.tools(ctx, args[1:])
	case "version", "--version":
		_, _ = fmt.Fprintln(a.Stdout, "lean-media", a.Version)
	case "help", "--help", "-h":
		_, _ = fmt.Fprint(a.Stdout, usage)
	default:
		err = usageError{fmt.Sprintf("unknown command %q", args[0])}
	}

	return a.exit(err)
}

func (a *App) exit(err error) int {
	if err == nil {
		return ExitOK
	}
	_, _ = fmt.Fprintln(a.Stderr, "lean-media:", err)
	var u usageError
	var tl toolError
	switch {
	case errors.As(err, &u), errors.Is(err, flag.ErrHelp):
		_, _ = fmt.Fprint(a.Stderr, "\n"+usage)
		return ExitUsage
	case errors.As(err, &tl), errors.Is(err, exec.ErrNotFound):
		return ExitTooling
	default:
		return ExitMedium
	}
}

// parse reads the options of a command; positional arguments may stand
// between them.
func (a *App) parse(name string, args []string, setup func(*flag.FlagSet)) (options, []string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o := options{}
	var envErrs []error
	fs.StringVar(&o.store, "store", a.env("STORE", "./.lean-media"), "")
	fs.IntVar(&o.workers, "workers", int(a.envInt("WORKERS", int64(runtime.NumCPU()), &envErrs)), "")
	fs.DurationVar(&o.timeout, "timeout", a.envDuration("TIMEOUT", 5*time.Minute, &envErrs), "")
	fs.Int64Var(&o.maxPixels, "max-pixels", a.envInt("MAX_PIXELS", 100_000_000, &envErrs), "")
	fs.Int64Var(&o.maxBytes, "max-bytes", a.envInt("MAX_BYTES", 4<<30, &envErrs), "")
	fs.Int64Var(&o.maxImage, "max-image-bytes", a.envInt("MAX_IMAGE_BYTES", analyze.DefaultMaxImageBytes, &envErrs), "")
	fs.DurationVar(&o.maxDuration, "max-duration", a.envDuration("MAX_DURATION", 4*time.Hour, &envErrs), "")
	if err := errors.Join(envErrs...); err != nil {
		return o, nil, usageError{err.Error()}
	}
	if setup != nil {
		setup(fs)
	}
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return o, nil, usageError{err.Error()}
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
	if o.workers < 0 || o.timeout < 0 || o.maxPixels < 0 || o.maxBytes < 0 || o.maxImage < 0 || o.maxDuration < 0 {
		return o, nil, usageError{"workers, timeout and limits cannot be negative; 0 means the default or no limit"}
	}
	if o.workers == 0 {
		o.workers = runtime.NumCPU()
	}

	return o, positional, nil
}

func (a *App) env(name, fallback string) string {
	if v := a.Getenv("LEAN_MEDIA_" + name); v != "" {
		return v
	}

	return fallback
}

// envInt reads a whole number from the environment; an invalid value is
// added to errs.
func (a *App) envInt(name string, fallback int64, errs *[]error) int64 {
	v := a.env(name, "")
	if v == "" {
		return fallback
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("LEAN_MEDIA_%s: %q is no whole number", name, v))
		return fallback
	}

	return n
}

// envDuration reads a duration from the environment; an invalid value is
// added to errs.
func (a *App) envDuration(name string, fallback time.Duration, errs *[]error) time.Duration {
	v := a.env(name, "")
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("LEAN_MEDIA_%s: %q is no duration", name, v))
		return fallback
	}

	return d
}

func (a *App) runner(o options) run.Runner {
	if a.Runner != nil {
		return a.Runner
	}

	return run.Exec{Timeout: o.timeout}
}

func (a *App) analyzer(o options) *analyze.Analyzer {
	return &analyze.Analyzer{Runner: a.runner(o), MaxPixels: o.maxPixels, MaxBytes: o.maxBytes, MaxImageBytes: o.maxImage, MaxDuration: o.maxDuration.Seconds()}
}

// check runs the self-test and fails if any tool fails.
func (a *App) check(ctx context.Context, o options) ([]tools.Status, error) {
	statuses := tools.Check(ctx, a.runner(o), a.Tools)
	if failing := tools.Summary(statuses); failing != "" {
		return statuses, toolError{"tools failed their self-test: " + failing}
	}

	return statuses, nil
}

func (a *App) service(o options, versions map[string]string) *service.Service {
	return &service.Service{
		Analyzer:  a.analyzer(o),
		Optimizer: &optimize.Optimizer{Runner: a.runner(o), Versions: versions, Workers: o.workers, MaxPixels: o.maxPixels},
		Log:       slog.New(slog.NewJSONHandler(a.Stderr, nil)),
		Store:     store.Store{Dir: o.store},
	}
}

func (a *App) printJSON(v any) error {
	enc := json.NewEncoder(a.Stdout)
	enc.SetIndent("", "  ")

	return enc.Encode(v)
}

func (a *App) info(ctx context.Context, args []string) error {
	o, files, err := a.parse("info", args, nil)
	if err != nil {
		return err
	}
	if len(files) != 1 {
		return usageError{"info needs one file"}
	}
	m, err := a.analyzer(o).Analyze(ctx, files[0])
	if err != nil {
		return err
	}
	_ = m.Close()
	s := store.Store{Dir: o.store}
	results, err := s.Results(m.SHA256)
	if err != nil {
		return err
	}

	return a.printJSON(report.Document{SHA256: m.SHA256, File: m.File, Analysis: m.Analysis, Results: results})
}

func (a *App) optimize(ctx context.Context, args []string) error {
	var recipeFile, out string
	var widths multi
	o, files, err := a.parse("optimize", args, func(fs *flag.FlagSet) {
		fs.StringVar(&recipeFile, "recipe", "", "")
		fs.Var(&widths, "width", "")
		fs.StringVar(&out, "out", "", "")
	})
	if err != nil {
		return err
	}
	if len(files) != 1 {
		return usageError{"optimize needs one file"}
	}
	r, err := readRecipe(recipeFile, widths)
	if err != nil {
		return err
	}
	statuses, err := a.check(ctx, o)
	if err != nil {
		return err
	}
	svc := a.service(o, tools.Versions(statuses))
	var result report.Result
	if out == "" {
		_, result, err = svc.Process(ctx, files[0], &r)
	} else {
		var m analyze.Medium
		if m, err = svc.Analyzer.Analyze(ctx, files[0]); err == nil {
			result, err = svc.Optimizer.Optimize(ctx, &m, &r, out)
			_ = m.Close()
		}
	}
	if err != nil {
		return err
	}

	return a.printJSON(result)
}

func readRecipe(path string, widths []string) (recipe.Recipe, error) {
	if path != "" && len(widths) > 0 {
		return recipe.Recipe{}, usageError{"use either --recipe or --width"}
	}
	if path != "" {
		f, err := os.Open(filepath.Clean(path))
		if err != nil {
			return recipe.Recipe{}, usageError{err.Error()}
		}
		defer func() { _ = f.Close() }()
		r, err := recipe.Read(f)
		if err != nil {
			return recipe.Recipe{}, usageError{err.Error()}
		}

		return r, nil
	}
	values := make([]int, 0, len(widths))
	for _, w := range widths {
		n, err := strconv.Atoi(w)
		if err != nil || strconv.Itoa(n) != w {
			return recipe.Recipe{}, usageError{fmt.Sprintf("width %q is no plain whole number", w)}
		}
		values = append(values, n)
	}
	r, err := recipe.WithWidths(values...)
	if err != nil {
		return recipe.Recipe{}, usageError{err.Error()}
	}

	return r, nil
}

func (a *App) faststart(args []string) error {
	o, files, err := a.parse("faststart", args, nil)
	if err != nil {
		return err
	}
	if len(files) != 2 {
		return usageError{"faststart needs a file and an output file"}
	}
	in, out := files[0], files[1]
	f, err := analyze.OpenFile(in)
	if err != nil {
		return fmt.Errorf("faststart: %w", err)
	}
	defer func() { _ = f.Close() }()
	before, err := analyze.Check(f, o.maxBytes)
	if err != nil {
		return fmt.Errorf("faststart %s: %w", in, err)
	}
	if outInfo, outErr := os.Stat(out); outErr == nil && os.SameFile(before, outInfo) {
		return usageError{"the output must not be the input"}
	}
	err = optimize.Faststart(f, out)
	if errors.Is(err, mp4.ErrAlreadyFront) {
		_, _ = fmt.Fprintln(a.Stderr, "lean-media: the index is already at the front, nothing written")
		return nil
	}
	if err != nil {
		return err
	}
	// a file written meanwhile gives a copy of mixed states
	after, err := f.Stat()
	if named, namedErr := os.Stat(in); err != nil || namedErr != nil || !analyze.SameState(before, after) || !analyze.SameState(before, named) {
		_ = os.Remove(out)
		return fmt.Errorf("%w: %s", analyze.ErrChanged, in)
	}

	return nil
}

func (a *App) tools(ctx context.Context, args []string) error {
	o, rest, err := a.parse("tools", args, nil)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageError{"tools takes no arguments"}
	}
	statuses, checkErr := a.check(ctx, o)
	if err := a.printJSON(statuses); err != nil {
		return err
	}

	return checkErr
}

// server is the service with roots or the one with projects.
type server interface {
	Prepare() error
	Run(ctx context.Context, workers int) error
	Handler(statuses []tools.Status) http.Handler
}

func (a *App) serve(ctx context.Context, args []string) error {
	var listen string
	var maxOriginalBytes int64
	var roots, entries multi
	var envErrs []error
	o, rest, err := a.parse("serve", args, func(fs *flag.FlagSet) {
		fs.StringVar(&listen, "listen", a.env("LISTEN", ":8080"), "")
		fs.Var(&roots, "root", "")
		fs.Var(&entries, "token", "")
		fs.Int64Var(&maxOriginalBytes, "max-original-bytes", a.envInt("MAX_ORIGINAL_BYTES", 10<<30, &envErrs), "")
	})
	if err != nil {
		return err
	}
	if envErr := errors.Join(envErrs...); envErr != nil {
		return usageError{envErr.Error()}
	}
	if len(roots) == 0 && a.env("ROOT", "") != "" {
		roots = strings.Split(a.env("ROOT", ""), string(os.PathListSeparator))
	}
	if len(entries) == 0 && a.env("TOKEN", "") != "" {
		entries = strings.Split(a.env("TOKEN", ""), ",")
	}
	if len(rest) > 0 || (len(roots) == 0) == (len(entries) == 0) {
		return usageError{"serve needs at least one --root or at least one --token, not both, and no other arguments"}
	}
	if maxOriginalBytes < 0 {
		return usageError{"max-original-bytes cannot be negative; 0 means no limit"}
	}
	resolved, err := service.ResolveRoots(roots)
	if err != nil {
		return usageError{err.Error()}
	}
	tokens, err := service.ParseTokens(entries)
	if err != nil {
		return usageError{err.Error()}
	}
	statuses := tools.Check(ctx, a.runner(o), a.Tools)
	svc := a.service(o, tools.Versions(statuses))
	svc.Roots = resolved
	if failing := tools.Summary(statuses); failing != "" {
		svc.Log.Warn("tools failed their self-test", "tools", failing)
	}
	var jobs server = svc
	if len(tokens) > 0 {
		jobs = &service.Projects{Service: svc, Tokens: tokens, MaxOriginalBytes: maxOriginalBytes}
	}
	// before the first request: a job submitted meanwhile would be queued twice
	if prepareErr := jobs.Prepare(); prepareErr != nil {
		return prepareErr
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Addr: listen, Handler: jobs.Handler(statuses), ReadHeaderTimeout: 10 * time.Second}
	if len(tokens) > 0 {
		// several callers share the memory; with roots, the limits stay those of version 1.0
		srv.MaxHeaderBytes, srv.IdleTimeout = 16<<10, time.Minute
	}
	errs := make(chan error, 2)
	go func() { errs <- jobs.Run(ctx, o.workers) }()
	go func() { errs <- a.Serve(ctx, srv) }()
	svc.Log.Info("serving", "listen", listen, "roots", resolved, "tokens", len(tokens), "workers", o.workers)
	err = <-errs
	stop()
	// wait for the other one, so no job writes into the store after the return
	if other := <-errs; err == nil {
		err = other
	}

	return err
}

// ListenAndServe runs the server until the context ends.
func ListenAndServe(ctx context.Context, srv *http.Server) error {
	errs := make(chan error, 1)
	go func() { errs <- srv.ListenAndServe() }()
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		return srv.Shutdown(shutdown)
	}
}
