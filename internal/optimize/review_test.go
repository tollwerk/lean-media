package optimize_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/analyze"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run/runtest"
)

func TestRenditionsUnder8PixelsGetOnlyAnUnmeasuredFallback(t *testing.T) {
	cases := []struct {
		kind, file, tool, setting string
		rejected                  int
	}{
		{report.KindPhoto, "default-400.jpg", "cjpegli 0.11.2", "q85", 3},
		{report.KindGraphic, "default-400.png", "oxipng", "lossless", 4},
	}
	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			box := newToolbox(400, 4)
			script := box.script()
			m := medium(t, c.kind, analyze.FormatPNG, false)
			result, err := optimizer(t, script).Optimize(context.Background(), m, read(t, `{"widths":[200,800],"preview":false}`), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Renditions) != 2 {
				t.Fatalf("renditions = %+v", result.Renditions)
			}
			r := result.Renditions[1]
			if r.Fallback.File != c.file || r.Fallback.Tool != c.tool || r.Fallback.Setting != c.setting || len(r.Variants) != 0 || r.Target != 0 {
				t.Fatalf("rendition = %+v", r)
			}
			if len(r.Rejected) != c.rejected || r.Rejected[0].Reason != "too small to measure" {
				t.Fatalf("rejected = %+v", r.Rejected)
			}
			for _, call := range script.Calls() {
				if strings.HasPrefix(call, "ssimulacra2") || strings.HasPrefix(call, "avifenc") || strings.HasPrefix(call, "pngquant") {
					t.Fatalf("measured or encoded a candidate: %s", call)
				}
			}
		})
	}
}

func TestAnimationsOfEveryFormatAreKeptUnchanged(t *testing.T) {
	for _, format := range []string{analyze.FormatPNG, analyze.FormatWebP, analyze.FormatAVIF, analyze.FormatJXL} {
		result, err := optimizer(t, runtest.NewScript()).Optimize(context.Background(), medium(t, report.KindAnimation, format, false), defaults(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		want := report.Encoding{File: "default-2000." + format, Format: format, Tool: "lean-media", Bytes: 10}
		if len(result.Renditions) != 1 || result.Renditions[0].Fallback != want || result.Preview != nil {
			t.Fatalf("%s: result = %+v", format, result)
		}
	}
	if _, err := optimizer(t, runtest.NewScript()).Optimize(context.Background(), medium(t, report.KindAnimation, "bmp", false), defaults(), t.TempDir()); err == nil {
		t.Fatal("an animation in an unknown format must fail")
	}
}

func TestFaststartKeepsOnlyKnownExtensions(t *testing.T) {
	data := append(append(box("ftyp", []byte("isom")), box("mdat", []byte("xx"))...), box("moov", nil)...)
	for name, want := range map[string]string{"clip.a b": "faststart.mp4", "clip.MOV": "faststart.mov", "clip": "faststart.mp4", "clip.m4a": "faststart.m4a"} {
		m := medium(t, report.KindVideo, "mp4", false)
		if err := os.WriteFile(m.Path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		m.File.Name, m.Analysis.Index = name, "end"
		result, err := optimizer(t, runtest.NewScript()).Optimize(context.Background(), m, defaults(), t.TempDir())
		if err != nil || result.Faststart.File != want {
			t.Fatalf("%s: %+v, %v", name, result.Faststart, err)
		}
	}
}

func TestOptimizeFailsWhenTheInputChangesMeanwhile(t *testing.T) {
	box := newToolbox(100, 100)
	box.svgo = `<svg xmlns="http://www.w3.org/2000/svg"/>`
	m := medium(t, report.KindVector, "svg", false)
	info, err := os.Stat(m.Path)
	if err != nil {
		t.Fatal(err)
	}
	m.Stat = info
	script := box.script()
	svgo := func(args []string) (run.Result, error) {
		// another program writes the input while SVGO runs; a new size, since
		// a rewrite of the same size within one tick of the clock keeps the
		// state of the file
		if err := os.WriteFile(m.Path, []byte("other input data"), 0o600); err != nil {
			return run.Result{}, err
		}

		return run.Result{}, os.WriteFile(args[5], []byte(box.svgo), 0o600)
	}
	script.On("svgo", svgo)
	if _, err := optimizer(t, script).Optimize(context.Background(), m, defaults(), t.TempDir()); !errors.Is(err, analyze.ErrChanged) {
		t.Fatalf("got %v", err)
	}
}
