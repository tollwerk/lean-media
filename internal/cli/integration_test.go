//go:build integration

// The integration tests run the real tools. They run in the image:
// see "Development" in the README.
package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/cli"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/tools"
)

// realApp runs the real tools with the real environment.
func realApp(t *testing.T) (app *cli.App, stdout, stderr *bytes.Buffer) {
	t.Helper()
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	t.Setenv("LEAN_MEDIA_STORE", t.TempDir())

	return &cli.App{Stdout: stdout, Stderr: stderr, Getenv: os.Getenv, Version: "test", Tools: tools.All}, stdout, stderr
}

func runReal(t *testing.T, args ...string) []byte {
	t.Helper()
	app, stdout, stderr := realApp(t)
	if code := app.Run(context.Background(), args); code != cli.ExitOK {
		t.Fatalf("%v: exit %d: %s", args, code, stderr)
	}

	return stdout.Bytes()
}

func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

// photo is a smooth gradient with noise, as a JPEG with EXIF (with GPS) and XMP.
func photo(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 320, 240))
	rng := rand.New(rand.NewPCG(1, 2))
	for y := range 240 {
		for x := range 320 {
			n := rng.IntN(24)
			img.Set(x, y, color.RGBA{R: uint8(x*200/320 + n), G: uint8(y*200/240 + n), B: uint8(120 + n), A: 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	// little-endian TIFF: IFD0 with the GPS IFD pointer, the GPS IFD with a latitude
	tiff := []byte("II*\x00\x08\x00\x00\x00" +
		"\x01\x00\x25\x88\x04\x00\x01\x00\x00\x00\x1a\x00\x00\x00\x00\x00\x00\x00" +
		"\x01\x00\x02\x00\x05\x00\x03\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00")
	exif := append([]byte("Exif\x00\x00"), tiff...)
	xmp := append([]byte("http://ns.adobe.com/xap/1.0/\x00"), `<x:xmpmeta xmlns:x="adobe:ns:meta/"/>`...)
	segment := func(marker byte, payload []byte) []byte {
		n := len(payload) + 2
		return append([]byte{0xFF, marker, byte(n >> 8), byte(n & 0xff)}, payload...)
	}
	data := b.Bytes()

	return append(append(append([]byte{0xFF, 0xD8}, segment(0xE1, exif)...), segment(0xE1, xmp)...), data[2:]...)
}

// noMetadata fails if a produced file carries EXIF or XMP.
func noMetadata(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"Exif\x00\x00", "<x:xmpmeta", "http://ns.adobe.com/xap"} {
		if bytes.Contains(data, []byte(marker)) {
			t.Errorf("%s carries %q", filepath.Base(path), marker)
		}
	}
}

func TestIntegrationEveryToolPassesItsSelfTest(t *testing.T) {
	var statuses []tools.Status
	if err := json.Unmarshal(runReal(t, "tools"), &statuses); err != nil || len(statuses) != len(tools.All) {
		t.Fatalf("statuses = %+v, %v", statuses, err)
	}
}

func TestIntegrationPhoto(t *testing.T) {
	in := writeFile(t, "photo.jpg", photo(t))
	var doc report.Document
	if err := json.Unmarshal(runReal(t, "info", in), &doc); err != nil {
		t.Fatal(err)
	}
	if a := doc.Analysis; a.Kind != report.KindPhoto || a.Metadata == nil || !a.Metadata.EXIF || !a.Metadata.GPS || !a.Metadata.XMP {
		t.Fatalf("analysis = %+v, metadata %+v", a, a.Metadata)
	}
	out := t.TempDir()
	var result report.Result
	if err := json.Unmarshal(runReal(t, "optimize", in, "--width", "160", "--width", "20000", "--out", out), &result); err != nil {
		t.Fatal(err)
	}
	// the requested width and the full width of the crop in place of the wider one
	if len(result.Renditions) != 2 || result.Preview == nil || len(result.Errors) != 0 {
		t.Fatalf("result = %+v", result)
	}
	for _, r := range result.Renditions {
		if r.Height*4 != r.Width*3 || r.Fallback.Format != "jpeg" || r.Fallback.Score < r.Target {
			t.Fatalf("rendition = %+v", r)
		}
		noMetadata(t, filepath.Join(out, r.Fallback.File))
		for _, v := range r.Variants {
			if v.Bytes >= r.Fallback.Bytes || v.Score < r.Target {
				t.Errorf("variant %+v against fallback %d bytes", v, r.Fallback.Bytes)
			}
			noMetadata(t, filepath.Join(out, v.File))
		}
	}
	preview, err := os.ReadFile(filepath.Join(out, result.Preview.File))
	if err != nil || !bytes.Contains(preview, []byte("feGaussianBlur")) || result.Preview.Shapes == 0 {
		t.Fatalf("preview = %s, %v", preview, err)
	}
}

func TestIntegrationGraphic(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 200, 100))
	for y := range 100 {
		for x := range 200 {
			if (x/20+y/20)%2 == 0 {
				img.Set(x, y, color.NRGBA{R: 200, G: 30, B: 40, A: 255})
			}
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	var result report.Result
	if err := json.Unmarshal(runReal(t, "optimize", writeFile(t, "g.png", b.Bytes()), "--width", "100", "--out", out), &result); err != nil {
		t.Fatal(err)
	}
	r := result.Renditions[0]
	if r.Fallback.Format != "png" || result.Preview != nil || result.Target.Score != 90 {
		t.Fatalf("result = %+v", result)
	}
	for _, f := range append([]report.Encoding{r.Fallback}, r.Variants...) {
		noMetadata(t, filepath.Join(out, f.File))
	}
}

func TestIntegrationVector(t *testing.T) {
	svg := `<?xml version="1.0"?>
<!-- drawn by hand -->
<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100" viewBox="0 0 100 100">
  <metadata>made for a test</metadata>
  <rect x="10.000" y="10.000" width="80.000" height="80.000" fill="#ff0000"/>
</svg>`
	out := t.TempDir()
	var result report.Result
	if err := json.Unmarshal(runReal(t, "optimize", writeFile(t, "v.svg", []byte(svg)), "--out", out), &result); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(out, result.Vector.File))
	if err != nil || !strings.HasPrefix(result.Vector.Tool, "svgo") || len(got) >= len(svg) || bytes.Contains(got, []byte("metadata")) {
		t.Fatalf("vector = %+v: %s, %v", result.Vector, got, err)
	}
}

func TestIntegrationAnimation(t *testing.T) {
	all := &gif.GIF{}
	for i := range 3 {
		p := image.NewPaletted(image.Rect(0, 0, 8, 8), palette.Plan9)
		p.SetColorIndex(i, i, 200)
		all.Image = append(all.Image, p)
		all.Delay = append(all.Delay, 10)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, all); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	var result report.Result
	if err := json.Unmarshal(runReal(t, "optimize", writeFile(t, "a.gif", b.Bytes()), "--out", out), &result); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(out, result.Renditions[0].Fallback.File))
	if err != nil || !bytes.Equal(got, b.Bytes()) {
		t.Fatalf("animation changed: %v", err)
	}
}

func TestIntegrationVideo(t *testing.T) {
	clip, err := os.ReadFile(filepath.Join("testdata", "clip.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	in := writeFile(t, "clip.mp4", clip)
	var doc report.Document
	if err = json.Unmarshal(runReal(t, "info", in), &doc); err != nil {
		t.Fatal(err)
	}
	if a := doc.Analysis; a.Kind != report.KindVideo || a.Index != "end" || a.Width != 64 || a.Height != 48 {
		t.Fatalf("analysis = %+v", a)
	}
	out := filepath.Join(t.TempDir(), "front.mp4")
	runReal(t, "faststart", in, out)
	if err = json.Unmarshal(runReal(t, "info", out), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Analysis.Index != "front" || doc.File.Bytes != int64(len(clip)) {
		t.Fatalf("faststart = %+v", doc)
	}
}
