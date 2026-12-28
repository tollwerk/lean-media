package optimize_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/analyze"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run/runtest"
)

// animatedGIF is an animation of 100 bytes and 1277 × 798 pixels.
func animatedGIF(t *testing.T) *analyze.Medium {
	t.Helper()
	m := medium(t, report.KindAnimation, analyze.FormatGIF, true)
	m.File.Bytes, m.Analysis.Width, m.Analysis.Height = 100, 1277, 798

	return m
}

// ffmpeg imitates ffmpeg: it writes a file of the size given for its extension, or fails without one.
func ffmpeg(sizes map[string]int, calls *[][]string) *runtest.Script {
	var mu sync.Mutex

	return runtest.NewScript().On("ffmpeg", func(args []string) (run.Result, error) {
		mu.Lock()
		*calls = append(*calls, args)
		mu.Unlock()
		out := args[len(args)-1]
		n, ok := sizes[filepath.Ext(out)]
		if !ok {
			return run.Result{}, &run.ToolError{Tool: "ffmpeg", Code: 1, Stderr: "no encoder"}
		}

		return run.Result{}, os.WriteFile(out, make([]byte, n), 0o600)
	})
}

func TestAnAnimatedGIFBecomesAVideoOnRequest(t *testing.T) {
	var calls [][]string
	out := t.TempDir()
	result, err := optimizer(t, ffmpeg(map[string]int{".mp4": 60, ".webm": 40}, &calls)).Optimize(context.Background(), animatedGIF(t), read(t, `{"video":1200}`), out)
	if err != nil {
		t.Fatal(err)
	}
	want := []report.Encoding{
		{File: "video-1200.webm", Format: "vp9", Tool: "ffmpeg", Setting: "crf22", Bytes: 40},
		{File: "video-1200.mp4", Format: "av1", Tool: "ffmpeg", Setting: "crf24", Bytes: 60},
	}
	v := result.Video
	if v == nil || v.Width != 1200 || v.Height != 750 || !slices.Equal(v.Variants, want) || len(v.Rejected) != 0 {
		t.Fatalf("video = %+v", v)
	}
	if len(result.Renditions) != 1 || result.Renditions[0].Fallback.Format != "gif" {
		t.Fatalf("renditions = %+v", result.Renditions)
	}
	for _, e := range want {
		if info, err := os.Stat(filepath.Join(out, e.File)); err != nil || info.Size() != e.Bytes {
			t.Fatalf("%s: %v", e.File, err)
		}
	}
	for _, args := range calls {
		line := strings.Join(args, " ")
		for _, part := range []string{"-an", "-map_metadata -1", "scale=1200:750:", "-fps_mode passthrough"} {
			if !strings.Contains(line, part) {
				t.Errorf("%s lacks %s", line, part)
			}
		}
	}
}

func TestAVideoIsNeverEnlargedAndHasEvenEdges(t *testing.T) {
	var calls [][]string
	m := animatedGIF(t)
	m.Analysis.Width, m.Analysis.Height = 333, 1
	result, err := optimizer(t, ffmpeg(map[string]int{".mp4": 1, ".webm": 2}, &calls)).Optimize(context.Background(), m, read(t, `{"video":1200}`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if v := result.Video; v.Width != 332 || v.Height != 2 || v.Variants[0].File != "video-332.mp4" {
		t.Fatalf("video = %+v", v)
	}
}

func TestAVideoWithoutGainOrWithAFailedEncoderIsRejected(t *testing.T) {
	var calls [][]string
	result, err := optimizer(t, ffmpeg(map[string]int{".mp4": 100}, &calls)).Optimize(context.Background(), animatedGIF(t), read(t, `{"video":1200}`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := []report.Rejected{{Format: "vp9", Reason: "tool failed"}, {Format: "av1", Bytes: 100, Reason: "larger than fallback"}}
	if v := result.Video; len(v.Variants) != 0 || !slices.Equal(v.Rejected, want) {
		t.Fatalf("video = %+v", v)
	}
	if len(result.Errors) != 1 || result.Errors[0].Tool != "ffmpeg" {
		t.Fatalf("errors = %+v", result.Errors)
	}
	// an encoder that ends well without a file has failed, too
	silent := runtest.NewScript().On("ffmpeg", runtest.Print(""))
	result, err = optimizer(t, silent).Optimize(context.Background(), animatedGIF(t), read(t, `{"video":1200}`), t.TempDir())
	if err != nil || len(result.Video.Rejected) != 2 || len(result.Errors) != 2 {
		t.Fatalf("result = %+v, %v", result, err)
	}
}

func TestOnlyAnAnimatedGIFWithARequestGetsAVideo(t *testing.T) {
	for format, recipe := range map[string]string{analyze.FormatGIF: `{}`, analyze.FormatWebP: `{"video":1200}`} {
		result, err := optimizer(t, runtest.NewScript()).Optimize(context.Background(), medium(t, report.KindAnimation, format, false), read(t, recipe), t.TempDir())
		if err != nil || result.Video != nil {
			t.Fatalf("%s: %+v, %v", format, result.Video, err)
		}
	}
}

func TestACanceledJobMakesNoVideo(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var calls [][]string
	if _, err := optimizer(t, ffmpeg(map[string]int{".mp4": 1, ".webm": 1}, &calls)).Optimize(ctx, animatedGIF(t), read(t, `{"video":1200}`), t.TempDir()); err == nil {
		t.Fatal("a canceled job must fail")
	}
}
