// Package runtest provides a scripted test double for run.Runner.
package runtest

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run"
)

// Handler answers one tool call of the Script.
type Handler func(args []string) (run.Result, error)

// Script is a Runner that answers each tool with a handler and records the calls.
type Script struct {
	handlers map[string]Handler
	calls    []string
	mu       sync.Mutex
}

// NewScript returns an empty Script.
func NewScript() *Script {
	return &Script{handlers: map[string]Handler{}}
}

// On sets the handler for a tool.
func (s *Script) On(tool string, h Handler) *Script {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[tool] = h

	return s
}

// Run calls the handler of the tool; a tool without handler fails like a missing program.
func (s *Script) Run(_ context.Context, tool string, args ...string) (run.Result, error) {
	s.mu.Lock()
	s.calls = append(s.calls, tool+" "+strings.Join(args, " "))
	h, ok := s.handlers[tool]
	s.mu.Unlock()
	if !ok {
		return run.Result{}, &run.ToolError{Tool: tool, Code: -1, Err: fmt.Errorf("no handler for %s", tool)}
	}

	return h(args)
}

// Calls returns every recorded call as "tool arg1 arg2 …".
func (s *Script) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.calls...)
}

// Fail returns a handler that ends with the given exit code and error output.
func Fail(code int, stderr string) Handler {
	return func([]string) (run.Result, error) {
		return run.Result{Stderr: []byte(stderr)}, &run.ToolError{Tool: "script", Code: code, Stderr: stderr}
	}
}

// Print returns a handler that succeeds with the given standard output.
func Print(stdout string) Handler {
	return func([]string) (run.Result, error) {
		return run.Result{Stdout: []byte(stdout)}, nil
	}
}
