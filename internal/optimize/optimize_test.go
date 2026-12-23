package optimize_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/analyze"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/optimize"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/recipe"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run/runtest"
)

func optimizer(t *testing.T, s *runtest.Script) *optimize.Optimizer {
	t.Helper()

	return &optimize.Optimizer{Runner: s, Versions: map[string]string{"cjpegli": "0.11.2"}, Workers: 2}
}

func medium(t *testing.T, kind, format string, transparent bool) *analyze.Medium {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input."+format)
	if err := os.WriteFile(path, []byte("input data"), 0o600); err != nil {
		t.Fatal(err)
	}

	return &analyze.Medium{
		Path: path, SHA256: "abc",
		File:     report.File{Name: filepath.Base(path), Bytes: 10},
		Analysis: report.Analysis{Kind: kind, Format: format, Width: 2000, Height: 1500, Transparency: &transparent},
	}
}

func read(t *testing.T, recipeJSON string) *recipe.Recipe {
	t.Helper()
	r, err := recipe.Read(strings.NewReader(recipeJSON))
	if err != nil {
		t.Fatal(err)
	}

	return &r
}

func defaults() *recipe.Recipe {
	r := recipe.Default()

	return &r
}

func TestPhotoGetsAJpegliFallbackAndVariantsSmallerThanIt(t *testing.T) {
	box := newToolbox(2000, 1500)
	out := t.TempDir()
	r := read(t, `{"widths":[1000,3000],"crops":[{"name":"default","x":0,"y":0,"width":1,"height":1},{"name":"square","x":0.125,"y":0,"width":0.75,"height":1}]}`)
	result, err := optimizer(t, box.script()).Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), r, out)
	if err != nil {
		t.Fatal(err)
	}
	if _, parseErr := time.Parse(time.RFC3339, result.Created); parseErr != nil || result.Recipe != r.Hash() || len(result.Errors) != 0 {
		t.Fatalf("result = %+v", result)
	}
	if *result.Target != (report.Target{Measure: "ssimulacra2", Source: "jpeg-q85-reference"}) {
		t.Fatalf("target = %+v", *result.Target)
	}
	if len(result.Renditions) != 4 {
		t.Fatalf("renditions = %+v", result.Renditions)
	}
	r0 := result.Renditions[0]
	if r0.Crop != "default" || r0.Width != 1000 || r0.Height != 750 || r0.Target != 80 {
		t.Fatalf("rendition = %+v", r0)
	}
	if r0.Fallback != (report.Encoding{File: "default-1000.jpg", Format: "jpeg", Tool: "cjpegli 0.11.2", Setting: "q80", Bytes: 8000, Score: 80}) {
		t.Fatalf("fallback = %+v", r0.Fallback)
	}
	if len(r0.Variants) != 2 || r0.Variants[0].Format != "avif" || r0.Variants[0].Bytes != 4000 || r0.Variants[1].Format != "jxl" {
		t.Fatalf("variants = %+v", r0.Variants)
	}
	if len(r0.Rejected) != 1 || r0.Rejected[0] != (report.Rejected{Format: "webp", Bytes: 8800, Score: 80, Reason: "larger than fallback"}) {
		t.Fatalf("rejected = %+v", r0.Rejected)
	}
	square := result.Renditions[3]
	if square.Crop != "square" || square.Width != 1500 || square.Height != 1500 {
		t.Fatalf("square = %+v", square)
	}
	for _, name := range []string{"default-1000.jpg", "default-1000.avif", "default-2000.jxl", "square-1500.jpg", "preview.svg"} {
		if _, statErr := os.Stat(filepath.Join(out, name)); statErr != nil {
			t.Fatalf("missing %s", name)
		}
	}
	if result.Preview == nil || result.Preview.Shapes != 2 || result.Preview.File != "preview.svg" {
		t.Fatalf("preview = %+v", result.Preview)
	}
	svg, err := fs.ReadFile(os.DirFS(out), "preview.svg")
	if err != nil {
		t.Fatal(err)
	}
	want := `<svg viewBox="0 0 1024 768" xmlns="http://www.w3.org/2000/svg" width="1024" height="768"><filter id="b"><feGaussianBlur stdDeviation="12"/></filter><rect`
	if !strings.HasPrefix(string(svg), want) || !strings.Contains(string(svg), `<g filter="url(#b)" transform`) {
		t.Fatalf("preview = %s", svg)
	}
}

func TestATargetFromTheRecipeReplacesTheReference(t *testing.T) {
	box := newToolbox(800, 600)
	r := read(t, `{"target":60,"formats":["avif"],"preview":false}`)
	result, err := optimizer(t, box.script()).Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), r, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r0 := result.Renditions[0]
	if result.Target.Source != "recipe" || result.Target.Score != 60 || r0.Target != 0 || r0.Fallback.Setting != "q60" || len(r0.Variants) != 1 || result.Preview != nil {
		t.Fatalf("result = %+v", result)
	}
}

func TestACandidateThatMissesTheTargetIsRejected(t *testing.T) {
	box := newToolbox(800, 600)
	box.scores["reference"] = 101
	r := read(t, `{"formats":["webp"],"preview":false}`)
	result, err := optimizer(t, box.script()).Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), r, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r0 := result.Renditions[0]
	if r0.Fallback.Setting != "q100" || len(r0.Variants) != 0 || r0.Rejected[0].Reason != "target not reached" || r0.Rejected[0].Bytes != 11000 {
		t.Fatalf("rendition = %+v", r0)
	}
}

func TestAFailingCandidateIsReportedAndTheJobGoesOn(t *testing.T) {
	box := newToolbox(800, 600)
	s := box.script().On("avifenc", runtest.Fail(1, "out of memory")).On("primitive", runtest.Fail(2, "bad input"))
	result, err := optimizer(t, s).Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), defaults(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Errors) != 2 || result.Preview != nil {
		t.Fatalf("errors = %+v", result.Errors)
	}
	for _, e := range result.Errors {
		if e.Tool != "script" || (e.Message != "out of memory" && e.Message != "bad input") {
			t.Fatalf("error = %+v", e)
		}
	}
}

func TestAFailingFallbackFailsTheJob(t *testing.T) {
	for _, tool := range []string{"cjpegli", "vips", "vipsheader", "ssimulacra2"} {
		s := newToolbox(800, 600).script().On(tool, runtest.Fail(1, "broken"))
		_, err := optimizer(t, s).Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), defaults(), t.TempDir())
		if err == nil {
			t.Fatalf("%s: expected an error", tool)
		}
	}
	s := newToolbox(800, 600).script().On("vipsheader", runtest.Print("wide"))
	if _, err := optimizer(t, s).Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), defaults(), t.TempDir()); err == nil {
		t.Fatal("unreadable size must fail")
	}
	s = newToolbox(800, 600).script().On("ssimulacra2", runtest.Print(""))
	if _, err := optimizer(t, s).Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), defaults(), t.TempDir()); err == nil {
		t.Fatal("a missing score must fail")
	}
	s = newToolbox(800, 600).script().On("ssimulacra2", runtest.Print("NaN?"))
	if _, err := optimizer(t, s).Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), defaults(), t.TempDir()); err == nil {
		t.Fatal("an unreadable score must fail")
	}
	s = newToolbox(800, 600).script().On("cjpegli", runtest.Print(""))
	if _, err := optimizer(t, s).Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), defaults(), t.TempDir()); err == nil {
		t.Fatal("an encoder without output must fail")
	}
}

func TestGraphicPrefersAPaletteFallbackThatReachesTheTarget(t *testing.T) {
	box := newToolbox(400, 300)
	result, err := optimizer(t, box.script()).Optimize(context.Background(), medium(t, report.KindGraphic, analyze.FormatPNG, true), defaults(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if result.Target.Score != 90 || result.Target.Source != "graphic-default" || result.Preview != nil {
		t.Fatalf("result = %+v", result)
	}
	r0 := result.Renditions[0]
	if r0.Fallback != (report.Encoding{File: "default-400.png", Format: "png", Tool: "pngquant", Setting: "palette", Bytes: 1500, Score: 95}) {
		t.Fatalf("fallback = %+v", r0.Fallback)
	}
	if len(r0.Variants) != 0 {
		t.Fatalf("variants = %+v", r0.Variants)
	}
}

func TestGraphicKeepsTheSmallestCandidateOfEachFormat(t *testing.T) {
	box := newToolbox(400, 300)
	box.scores["palette"] = 50
	box.sizes["oxipng"] = 9000
	result, err := optimizer(t, box.script()).Optimize(context.Background(), medium(t, report.KindGraphic, analyze.FormatGIF, false), defaults(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r0 := result.Renditions[0]
	if r0.Fallback.Tool != "oxipng" || r0.Fallback.Setting != "lossless" || r0.Fallback.Score != 100 {
		t.Fatalf("fallback = %+v", r0.Fallback)
	}
	formats := make([]string, 0, len(r0.Variants))
	for _, v := range r0.Variants {
		formats = append(formats, v.Format+":"+v.Setting)
	}
	if strings.Join(formats, " ") != "jxl:lossless avif:q90 webp:lossless" {
		t.Fatalf("variants = %v", formats)
	}
	reasons := map[string]int{}
	for _, rej := range r0.Rejected {
		reasons[rej.Format+":"+rej.Reason]++
	}
	if reasons["png8:target not reached"] != 1 || reasons["jxl:larger than another candidate of the same format"] != 1 || reasons["webp:larger than fallback"] != 1 {
		t.Fatalf("rejected = %+v", r0.Rejected)
	}
	if result.Preview == nil {
		t.Fatal("an opaque graphic gets a preview")
	}
}

func TestATargetFromTheRecipeLeavesGraphicsAtTheirOwn(t *testing.T) {
	box := newToolbox(400, 300)
	r := read(t, `{"target":60,"preview":false}`)
	result, err := optimizer(t, box.script()).Optimize(context.Background(), medium(t, report.KindGraphic, analyze.FormatPNG, true), r, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if result.Target.Score != 90 || result.Target.Source != "graphic-default" {
		t.Fatalf("target = %+v", *result.Target)
	}
}

func TestGraphicPaletteFailuresAndSizes(t *testing.T) {
	box := newToolbox(400, 300)
	s := box.script().On("pngquant", runtest.Fail(99, "too few colors"))
	r := read(t, `{"formats":["png8"],"target":80}`)
	result, err := optimizer(t, s).Optimize(context.Background(), medium(t, report.KindGraphic, analyze.FormatPNG, true), r, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if result.Renditions[0].Rejected[0].Reason != "tool failed" || result.Errors[0].Code != 99 {
		t.Fatalf("result = %+v", result)
	}
	box = newToolbox(400, 300)
	box.sizes["pngquant"] = 100000
	result, err = optimizer(t, box.script()).Optimize(context.Background(), medium(t, report.KindGraphic, analyze.FormatPNG, true), r, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if result.Renditions[0].Rejected[0].Reason != "larger than fallback" {
		t.Fatalf("rejected = %+v", result.Renditions[0].Rejected)
	}
	s = newToolbox(400, 300).script().On("oxipng", runtest.Fail(1, "broken"))
	if _, err := optimizer(t, s).Optimize(context.Background(), medium(t, report.KindGraphic, analyze.FormatPNG, true), r, t.TempDir()); err == nil {
		t.Fatal("a failing PNG fallback must fail the job")
	}
}

func TestAVIFAndJXLInputIsDecodedFirst(t *testing.T) {
	for _, format := range []string{analyze.FormatAVIF, analyze.FormatJXL} {
		box := newToolbox(400, 300)
		s := box.script()
		r := read(t, `{"formats":[],"preview":false}`)
		if _, err := optimizer(t, s).Optimize(context.Background(), medium(t, report.KindPhoto, format, false), r, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		if first := s.Calls()[0]; !strings.HasPrefix(first, map[string]string{"avif": "avifdec", "jxl": "djxl"}[format]) {
			t.Fatalf("first call = %s", first)
		}
		failing := newToolbox(400, 300).script().On("avifdec", runtest.Fail(1, "x")).On("djxl", runtest.Fail(1, "x"))
		if _, err := optimizer(t, failing).Optimize(context.Background(), medium(t, report.KindPhoto, format, false), r, t.TempDir()); err == nil {
			t.Fatal("a failing decoder must fail the job")
		}
	}
}

func TestVectorKeepsTheSmallerFile(t *testing.T) {
	m := medium(t, report.KindVector, "svg", false)
	if err := os.WriteFile(m.Path, []byte("<svg  a  b ></svg>"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.File.Bytes = 18
	out := t.TempDir()
	box := newToolbox(1, 1)
	box.svgo = "<svg a b ></svg>"
	result, err := optimizer(t, box.script()).Optimize(context.Background(), m, defaults(), out)
	if err != nil {
		t.Fatal(err)
	}
	if *result.Vector != (report.Encoding{File: "optimized.svg", Format: "svg", Tool: "svgo", Bytes: 16}) {
		t.Fatalf("vector = %+v", *result.Vector)
	}
	s := newToolbox(1, 1).script().On("svgo", runtest.Fail(1, "Unmatched selector: %"))
	result, err = optimizer(t, s).Optimize(context.Background(), m, defaults(), out)
	if err != nil {
		t.Fatal(err)
	}
	if result.Vector.Tool != "lean-media" || result.Vector.Bytes != 18 || result.Errors[0].Message != "Unmatched selector: %" {
		t.Fatalf("result = %+v", result)
	}
}

func TestAnimationIsKeptUnchanged(t *testing.T) {
	out := t.TempDir()
	result, err := optimizer(t, runtest.NewScript()).Optimize(context.Background(), medium(t, report.KindAnimation, "gif", false), defaults(), out)
	if err != nil {
		t.Fatal(err)
	}
	r0 := result.Renditions[0]
	if r0.Fallback != (report.Encoding{File: "default-2000.gif", Format: "gif", Tool: "lean-media", Bytes: 10}) {
		t.Fatalf("fallback = %+v", r0.Fallback)
	}
}

func box(kind string, payload []byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, u32(8+len(payload)))
	return append(append(b, kind...), payload...)
}

func TestVideoWithTheIndexAtTheEndGetsAFaststartCopy(t *testing.T) {
	m := medium(t, report.KindVideo, "mp4", false)
	m.File.Name = "clip.MP4"
	data := append(append(box("ftyp", []byte("isom")), box("mdat", []byte("xx"))...), box("moov", nil)...)
	if err := os.WriteFile(m.Path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	m.Analysis.Index = "end"
	out := t.TempDir()
	result, err := optimizer(t, runtest.NewScript()).Optimize(context.Background(), m, defaults(), out)
	if err != nil {
		t.Fatal(err)
	}
	if *result.Faststart != (report.Encoding{File: "faststart.mp4", Format: "mp4", Tool: "lean-media", Bytes: int64(len(data))}) {
		t.Fatalf("faststart = %+v", *result.Faststart)
	}
	m.Analysis.Index = "front"
	result, err = optimizer(t, runtest.NewScript()).Optimize(context.Background(), m, defaults(), out)
	if err != nil || result.Faststart != nil {
		t.Fatalf("result = %+v, %v", result, err)
	}
	m.Analysis.Index = "end"
	if err := os.WriteFile(m.Path, data[:20], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := optimizer(t, runtest.NewScript()).Optimize(context.Background(), m, defaults(), out); err == nil {
		t.Fatal("a broken file must fail")
	}
}

// opened opens a file for Faststart until the test ends.
func opened(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })

	return f
}

func TestFaststartReportsFileErrors(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.mp4")
	if err := os.WriteFile(in, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	closed, err := os.Open(filepath.Clean(in))
	if err != nil {
		t.Fatal(err)
	}
	_ = closed.Close()
	if err := optimize.Faststart(closed, filepath.Join(dir, "out.mp4")); err == nil {
		t.Fatal("a closed input must fail")
	}
	if err := optimize.Faststart(opened(t, in), filepath.Join(dir, "no", "out.mp4")); err == nil {
		t.Fatal("a missing output folder must fail")
	}
	if err := optimize.Faststart(opened(t, in), filepath.Join(dir, "out.mp4")); err == nil {
		t.Fatal("a broken input must fail")
	}
	if _, err := os.Stat(filepath.Join(dir, "out.mp4")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a failed faststart must leave no file")
	}
}

func TestUnknownKindsAndUnwritableOutputsFail(t *testing.T) {
	o := optimizer(t, runtest.NewScript())
	if _, err := o.Optimize(context.Background(), medium(t, "hologram", "x", false), defaults(), t.TempDir()); err == nil {
		t.Fatal("an unknown kind must fail")
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Optimize(context.Background(), medium(t, report.KindAnimation, "gif", false), defaults(), filepath.Join(file, "out")); err == nil {
		t.Fatal("an output below a file must fail")
	}
	t.Setenv("TMPDIR", file)
	if _, err := o.Optimize(context.Background(), medium(t, report.KindAnimation, "gif", false), defaults(), t.TempDir()); err == nil {
		t.Fatal("an unusable temporary folder must fail")
	}
}

func TestPreviewNeedsASizedSVG(t *testing.T) {
	cases := map[string]string{
		"no root":  `<html/>`,
		"no size":  `<svg xmlns="http://www.w3.org/2000/svg"><g/></svg>`,
		"no group": `<svg width="4" height="3"><ellipse/></svg>`,
		"open":     `<svg width="4" height="3"><ellipse/>`,
		"viewbox":  `<svg viewBox="0 0 4 3"><g/></svg>`,
	}
	for name, svg := range cases {
		box := newToolbox(400, 300)
		box.svgo = svg
		s := box.script()
		out := t.TempDir()
		result, err := optimizer(t, s).Optimize(context.Background(), medium(t, report.KindPhoto, "jpeg", false), read(t, `{"formats":[]}`), out)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := fs.ReadFile(os.DirFS(out), "preview.svg")
		switch name {
		case "no group":
			if !strings.Contains(string(got), `<g filter="url(#b)"><ellipse/></g></svg>`) {
				t.Fatalf("%s: %s", name, got)
			}
		case "viewbox":
			if !strings.HasPrefix(string(got), `<svg viewBox="0 0 4 3"><filter`) {
				t.Fatalf("%s: %s", name, got)
			}
		default:
			if result.Preview != nil || len(result.Errors) != 1 {
				t.Fatalf("%s: %+v", name, result)
			}
		}
	}
	for _, tool := range []string{"svgo"} {
		s := newToolbox(400, 300).script().On(tool, runtest.Fail(1, "x"))
		result, err := optimizer(t, s).Optimize(context.Background(), medium(t, report.KindPhoto, "jpeg", false), read(t, `{"formats":[]}`), t.TempDir())
		if err != nil || result.Preview != nil {
			t.Fatalf("%s: %+v %v", tool, result, err)
		}
	}
}

// u32 converts a length for a test fixture; fixtures are far below 4 GiB.
func u32(n int) uint32 {
	if n < 0 || n > math.MaxUint32 {
		panic("fixture too large")
	}

	return uint32(n)
}

func TestNoOutputReplacesTheInput(t *testing.T) {
	cases := []struct {
		prepare    func(m *analyze.Medium)
		kind, name string
	}{
		{kind: report.KindVector, name: "optimized.svg"},
		{kind: report.KindAnimation, name: "default-2000.gif", prepare: func(m *analyze.Medium) { m.Analysis.Format = analyze.FormatGIF }},
		{kind: report.KindVideo, name: "faststart.mp4", prepare: func(m *analyze.Medium) {
			data := append(append(box("ftyp", []byte("isom")), box("mdat", []byte("xx"))...), box("moov", nil)...)
			if err := os.WriteFile(m.Path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			m.Analysis.Index = "end"
		}},
		{kind: report.KindPhoto, name: "preview.svg"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			m := medium(t, c.kind, "x", false)
			path := filepath.Join(dir, c.name)
			if err := os.Rename(m.Path, path); err != nil {
				t.Fatal(err)
			}
			m.Path, m.File.Name = path, c.name
			if c.prepare != nil {
				c.prepare(m)
			}
			before, err := os.ReadFile(filepath.Clean(path))
			if err != nil {
				t.Fatal(err)
			}
			box := newToolbox(400, 300)
			if _, err = optimizer(t, box.script()).Optimize(context.Background(), m, defaults(), dir); !errors.Is(err, optimize.ErrInputInOutput) && c.kind != report.KindPhoto {
				t.Fatalf("got %v", err)
			}
			after, err := os.ReadFile(filepath.Clean(path))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("input changed: %q, %v", after, err)
			}
		})
	}
	dir := t.TempDir()
	in := filepath.Join(dir, "in.mp4")
	if err := os.WriteFile(in, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := optimize.Faststart(opened(t, in), in); !errors.Is(err, optimize.ErrInputInOutput) {
		t.Fatalf("faststart onto itself: %v", err)
	}
}

func TestFaststartLeavesAnExistingOutputAloneWhenItWritesNothing(t *testing.T) {
	dir := t.TempDir()
	front := filepath.Join(dir, "front.mp4")
	data := append(append(box("ftyp", []byte("isom")), box("moov", nil)...), box("mdat", []byte("xx"))...)
	if err := os.WriteFile(front, data, 0o600); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := optimize.Faststart(opened(t, front), keep); err == nil {
		t.Fatal("an index in front writes nothing and says so")
	}
	if got, err := os.ReadFile(filepath.Clean(keep)); err != nil || string(got) != "keep" {
		t.Fatalf("output changed: %q, %v", got, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatalf("left a temporary file: %v", entries)
	}
}

func TestARenditionAboveThePixelLimitFails(t *testing.T) {
	o := optimizer(t, newToolbox(100, 10000).script())
	o.MaxPixels = 50_000_000
	r := read(t, `{"widths":[1000],"upscale":true}`)
	if _, err := o.Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), r, t.TempDir()); !errors.Is(err, analyze.ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestACropAtTheEdgeKeepsOnePixel(t *testing.T) {
	box := newToolbox(1000, 1000)
	r := read(t, `{"widths":[1],"crops":[{"name":"edge","x":0.9999,"y":0.9999,"width":0.0001,"height":0.0001}],"formats":[]}`)
	result, err := optimizer(t, box.script()).Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), r, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Renditions[0]; got.Width != 1 || got.Height != 1 {
		t.Fatalf("rendition = %+v", got)
	}
}

func TestAFailedRenditionStopsTheWaitingOnes(t *testing.T) {
	box := newToolbox(2000, 1500)
	s := box.script().On("cjpegli", runtest.Fail(1, "broken"))
	o := optimizer(t, s)
	o.Workers = 1
	r := read(t, `{"widths":[100,200,300,400,500,600],"preview":false}`)
	if _, err := o.Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), r, t.TempDir()); err == nil {
		t.Fatal("expected an error")
	}
	n := 0
	for _, c := range s.Calls() {
		if strings.HasPrefix(c, "cjpegli ") {
			n++
		}
	}
	if n >= 6 {
		t.Fatalf("cjpegli ran %d times", n)
	}
}
