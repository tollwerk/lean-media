package run_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run"
)

func TestExecReturnsOutputOfASuccessfulCall(t *testing.T) {
	result, err := run.Exec{}.Run(context.Background(), "echo", "hello")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.TrimSpace(string(result.Stdout)) != "hello" {
		t.Fatalf("stdout = %q", result.Stdout)
	}
}

func TestExecReportsExitCodeAndErrorOutput(t *testing.T) {
	_, err := run.Exec{}.Run(context.Background(), "sh", "-c", "echo broken >&2; exit 3")
	var toolErr *run.ToolError
	if !errors.As(err, &toolErr) {
		t.Fatalf("expected ToolError, got %v", err)
	}
	if toolErr.Code != 3 || toolErr.Stderr != "broken" {
		t.Fatalf("got code %d, stderr %q", toolErr.Code, toolErr.Stderr)
	}
	if !strings.Contains(toolErr.Error(), "exit code 3: broken") {
		t.Fatalf("message = %q", toolErr.Error())
	}
}

func TestExecStopsACallAfterTheTimeout(t *testing.T) {
	start := time.Now()
	_, err := run.Exec{Timeout: 50 * time.Millisecond}.Run(context.Background(), "sleep", "5")
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline error, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("call was not stopped")
	}
}

func TestExecReportsAMissingTool(t *testing.T) {
	_, err := run.Exec{}.Run(context.Background(), "lean-media-no-such-tool")
	var toolErr *run.ToolError
	if !errors.As(err, &toolErr) || toolErr.Code != -1 {
		t.Fatalf("expected ToolError with code -1, got %v", err)
	}
	if !strings.Contains(toolErr.Error(), "exit code -1") {
		t.Fatalf("message = %q", toolErr.Error())
	}
}

func TestTailKeepsTheLastFiveLines(t *testing.T) {
	got := run.Tail("1\n2\n3\n4\n5\n6\n7\n")
	if got != "3 | 4 | 5 | 6 | 7" {
		t.Fatalf("got %q", got)
	}
}

func TestExecRunsInTheDirectoryOfTheContext(t *testing.T) {
	dir := t.TempDir()
	ctx := run.InDir(context.Background(), dir)
	out, err := run.Exec{}.Run(ctx, "sh", "-c", `pwd; echo "$TMPDIR"`)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out.Stdout); got != dir+"\n"+dir+"\n" {
		t.Fatalf("got %q", got)
	}
	if run.Dir(context.Background()) != "" {
		t.Fatal("a plain context has no directory")
	}
}
