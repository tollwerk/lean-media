// Package run executes the external tools of lean-media: without a shell,
// with fixed arguments and a time limit.
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// tailLines is the number of lines of error output kept for a report.
const tailLines = 5

// Runner runs one tool call.
type Runner interface {
	Run(ctx context.Context, tool string, args ...string) (Result, error)
}

// Result is the output of a finished tool call.
type Result struct {
	Stdout []byte
	Stderr []byte
}

// ToolError reports a tool call that could not start, ran out of time or
// ended with a code other than zero.
type ToolError struct {
	Err    error
	Tool   string
	Stderr string
	Code   int
}

func (e *ToolError) Error() string {
	if e.Stderr != "" {
		return fmt.Sprintf("%s: exit code %d: %s", e.Tool, e.Code, e.Stderr)
	}

	return fmt.Sprintf("%s: exit code %d: %v", e.Tool, e.Code, e.Err)
}

func (e *ToolError) Unwrap() error { return e.Err }

// dirKey marks the working directory in a context.
type dirKey struct{}

// InDir returns a context whose tool calls run in dir, with dir as their
// temporary directory.
func InDir(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, dirKey{}, dir)
}

// Dir returns the working directory of the tool calls in ctx, or "".
func Dir(ctx context.Context) string {
	dir, _ := ctx.Value(dirKey{}).(string)

	return dir
}

// Exec runs the tools as processes of the operating system.
type Exec struct {
	// Timeout limits every call; zero means no limit beyond the context.
	Timeout time.Duration
}

// Run starts the tool and waits for it.
func (x Exec) Run(ctx context.Context, tool string, args ...string) (Result, error) {
	if x.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, x.Timeout)
		defer cancel()
	}

	var stdout, stderr bytes.Buffer
	// guidelines-approved: Joschi Kuphal, 2026-12-22: G204, the tool names are fixed in the code and no shell runs
	cmd := exec.CommandContext(ctx, tool, args...) //nolint:gosec // starting the external tools is the purpose of this package
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if dir := Dir(ctx); dir != "" {
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "TMPDIR="+dir)
	}
	err := cmd.Run()
	result := Result{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	if err == nil {
		return result, nil
	}

	code := -1
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	}
	if ctx.Err() != nil {
		err = fmt.Errorf("%w: %w", err, ctx.Err())
	}

	return result, &ToolError{Tool: tool, Code: code, Stderr: Tail(stderr.String()), Err: err}
}

// Tail returns the last lines of an error output, joined by " | ".
func Tail(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) > tailLines {
		lines = lines[len(lines)-tailLines:]
	}

	return strings.Join(lines, " | ")
}
