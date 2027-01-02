//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/color/palette"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tollwerk/lean-media/internal/cli"
	"github.com/tollwerk/lean-media/internal/report"
	"github.com/tollwerk/lean-media/internal/store"
)

// tool runs one of the tools of the image to make a fixture.
func tool(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
}

func info(t *testing.T, path string) report.Document {
	t.Helper()
	var doc report.Document
	if err := json.Unmarshal(runReal(t, "info", path), &doc); err != nil {
		t.Fatal(err)
	}

	return doc
}

func TestIntegrationWebPAVIFAndJPEGXLInputs(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "photo.png")
	decoded, err := jpeg.Decode(bytes.NewReader(photo(t)))
	if err != nil {
		t.Fatal(err)
	}
	// png.Encode writes 16 bits for the YCbCr of a decoded JPEG
	img := image.NewNRGBA(decoded.Bounds())
	draw.Draw(img, img.Bounds(), decoded, image.Point{}, draw.Src)
	var b bytes.Buffer
	if err = png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(src, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	inputs := map[string][]string{
		"photo.webp": {"cwebp", "-quiet", "-q", "90", src, "-o"},
		"photo.avif": {"avifenc", "-q", "90", "-d", "10", src},
		"photo.jxl":  {"cjxl", "-q", "90", src},
	}
	depths := map[string]int{"photo.webp": 8, "photo.avif": 10, "photo.jxl": 8}
	for name, cmd := range inputs {
		t.Run(name, func(t *testing.T) {
			in := filepath.Join(dir, name)
			tool(t, cmd[0], append(cmd[1:], in)...)
			if a := info(t, in).Analysis; a.Kind != report.KindPhoto || a.Width != 320 || a.Height != 240 || a.BitDepth != depths[name] || a.Frames != 1 {
				t.Fatalf("analysis = %+v", a)
			}
			out := t.TempDir()
			var result report.Result
			if err := json.Unmarshal(runReal(t, "optimize", in, "--width", "160", "--out", out), &result); err != nil {
				t.Fatal(err)
			}
			// the requested width alone, the image being wider
			if len(result.Renditions) != 1 || result.Renditions[0].Fallback.Format != "jpeg" || len(result.Errors) != 0 {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestIntegrationAnimationsOfEveryFormatStayUnchanged(t *testing.T) {
	dir := t.TempDir()
	all := &gif.GIF{}
	for i := range 3 {
		p := image.NewPaletted(image.Rect(0, 0, 16, 16), palette.Plan9)
		for x := range 16 {
			p.SetColorIndex(x, i*4, uint8(40+i*50))
		}
		all.Image = append(all.Image, p)
		all.Delay = append(all.Delay, 10)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, all); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "a.gif")
	if err := os.WriteFile(src, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	frames := []string{}
	for i, frame := range all.Image {
		var p bytes.Buffer
		if err := png.Encode(&p, frame); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, fmt.Sprintf("f%d.png", i))
		if err := os.WriteFile(path, p.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		frames = append(frames, path)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.png"), apng(t, all.Image), 0o600); err != nil {
		t.Fatal(err)
	}
	tool(t, "gif2webp", "-quiet", src, "-o", filepath.Join(dir, "a.webp"))
	tool(t, "cjxl", filepath.Join(dir, "a.png"), filepath.Join(dir, "a.jxl"))
	tool(t, "avifenc", append(append([]string{"--fps", "10"}, frames...), filepath.Join(dir, "a.avif"))...)
	for _, name := range []string{"a.png", "a.webp", "a.jxl", "a.avif"} {
		t.Run(name, func(t *testing.T) {
			in := filepath.Join(dir, name)
			doc := info(t, in)
			if doc.Analysis.Kind != report.KindAnimation {
				t.Fatalf("analysis = %+v", doc.Analysis)
			}
			out := t.TempDir()
			var result report.Result
			if err := json.Unmarshal(runReal(t, "optimize", in, "--out", out), &result); err != nil {
				t.Fatal(err)
			}
			want, _ := os.ReadFile(in)
			got, err := os.ReadFile(filepath.Join(out, result.Renditions[0].Fallback.File))
			if err != nil || !bytes.Equal(got, want) || len(result.Renditions) != 1 || result.Preview != nil {
				t.Fatalf("result = %+v, %v", result, err)
			}
		})
	}
}

func TestIntegrationAnAnimatedGIFBecomesAVideo(t *testing.T) {
	dir := t.TempDir()
	// faint noise in similar grays: a GIF holds it badly, so the videos are smaller
	grays := make(color.Palette, 64)
	for i := range grays {
		grays[i] = color.Gray{Y: uint8(100 + i/4)}
	}
	all := &gif.GIF{}
	state := uint32(1)
	for range 4 {
		p := image.NewPaletted(image.Rect(0, 0, 321, 201), grays)
		for k := range p.Pix {
			state = state*1664525 + 1013904223
			p.Pix[k] = uint8(state >> 26)
		}
		all.Image = append(all.Image, p)
		all.Delay = append(all.Delay, 10)
	}
	// the last frame stays longest, and the video must keep its time
	all.Delay[3] = 170
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, all); err != nil {
		t.Fatal(err)
	}
	in, recipe, out := filepath.Join(dir, "a.gif"), filepath.Join(dir, "recipe.json"), t.TempDir()
	for path, data := range map[string][]byte{in: b.Bytes(), recipe: []byte(`{"video":1200}`)} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var result report.Result
	if err := json.Unmarshal(runReal(t, "optimize", in, "--recipe", recipe, "--out", out), &result); err != nil {
		t.Fatal(err)
	}
	if result.Video == nil || len(result.Video.Variants) != 2 || len(result.Errors) != 0 {
		t.Fatalf("video = %+v, errors = %+v", result.Video, result.Errors)
	}
	for _, v := range result.Video.Variants {
		a := info(t, filepath.Join(out, v.File)).Analysis
		if a.Kind != report.KindVideo || len(a.Streams) != 1 || a.Streams[0].Codec != v.Format || a.Width != 320 || a.Height != 200 || a.Duration < 1.95 || a.Duration > 2.05 || a.Index == "end" {
			t.Errorf("%s: %+v", v.File, a)
		}
	}
}

func TestIntegrationBitDepthOfJPEGXL(t *testing.T) {
	img := image.NewNRGBA64(image.Rect(0, 0, 64, 48))
	for y := range 48 {
		for x := range 64 {
			img.Set(x, y, color.NRGBA64{R: uint16(x * 1000), G: uint16(y * 1300), B: 30000, A: 0xffff})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	src := writeFile(t, "deep.png", b.Bytes())
	in := filepath.Join(filepath.Dir(src), "deep.jxl")
	tool(t, "cjxl", "-d", "0", src, in)
	if a := info(t, in).Analysis; a.BitDepth != 16 || a.Width != 64 || a.Height != 48 {
		t.Fatalf("analysis = %+v", a)
	}
}

func TestIntegrationTinyPhoto(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 400, 4))
	for x := range 400 {
		for y := range 4 {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(255 - x/2), B: 90, A: 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	var result report.Result
	if err := json.Unmarshal(runReal(t, "optimize", writeFile(t, "line.jpg", b.Bytes()), "--width", "200", "--out", out), &result); err != nil {
		t.Fatal(err)
	}
	for _, r := range result.Renditions {
		if r.Fallback.Format != "jpeg" || r.Fallback.Setting != "q85" || len(r.Variants) != 0 {
			t.Fatalf("rendition = %+v", r)
		}
	}
}

func TestIntegrationRelativePath(t *testing.T) {
	in := writeFile(t, "photo.jpg", photo(t))
	t.Chdir(filepath.Dir(in))
	var result report.Result
	if err := json.Unmarshal(runReal(t, "optimize", "photo.jpg", "--width", "160", "--out", "out"), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Renditions) != 1 {
		t.Fatalf("result = %+v", result)
	}
}

// TestIntegrationServiceJob runs a job through the HTTP interface of serve
// with the real tools, fetches a file and deletes the result.
func TestIntegrationServiceJob(t *testing.T) {
	in := writeFile(t, "photo.jpg", photo(t))
	app, _, stderr := realApp(t)
	var failure error
	app.Serve = func(ctx context.Context, srv *http.Server) error {
		server := httptest.NewServer(srv.Handler)
		defer server.Close()
		failure = serviceJob(ctx, server.URL, in)

		return errors.New("done")
	}
	app.Run(context.Background(), []string{"serve", "--root", filepath.Dir(in), "--listen", "127.0.0.1:0"})
	if failure != nil {
		t.Fatalf("%v: %s", failure, stderr)
	}
}

// TestIntegrationProjectJob uploads a photo as a project and runs a job for it
// with the real tools; the original goes with the job.
func TestIntegrationProjectJob(t *testing.T) {
	const token = "integration"
	data := photo(t)
	app, _, stderr := realApp(t)
	var failure error
	app.Serve = func(ctx context.Context, srv *http.Server) error {
		server := httptest.NewServer(srv.Handler)
		defer server.Close()
		failure = projectJob(ctx, server.URL, token, data)

		return errors.New("done")
	}
	app.Run(context.Background(), []string{"serve", "--token", fmt.Sprintf("website:%x", sha256.Sum256([]byte(token))), "--listen", "127.0.0.1:0"})
	if failure != nil {
		t.Fatalf("%v: %s", failure, stderr)
	}
}

func projectJob(ctx context.Context, base, token string, data []byte) error {
	sha := fmt.Sprintf("%x", sha256.Sum256(data))
	call := func(method, target, body string, v any) (int, error) {
		req, err := http.NewRequestWithContext(ctx, method, base+target, strings.NewReader(body))
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err
		}
		defer func() { _ = resp.Body.Close() }()
		if v != nil {
			return resp.StatusCode, json.NewDecoder(resp.Body).Decode(v)
		}

		return resp.StatusCode, nil
	}
	request := `{"sha256":"` + sha + `","recipe":{"widths":[160]}}`
	if status, err := call("POST", "/jobs", request, nil); err != nil || status != http.StatusNotFound {
		return fmt.Errorf("POST /jobs before the upload: %d, %v", status, err)
	}
	if status, err := call("PUT", "/media/"+sha+"/original", string(data), nil); err != nil || status != http.StatusCreated {
		return fmt.Errorf("PUT: %d, %v", status, err)
	}
	var j store.Job
	if status, err := call("POST", "/jobs", request, &j); err != nil || status != http.StatusAccepted {
		return fmt.Errorf("POST /jobs: %d, %v", status, err)
	}
	for deadline := time.Now().Add(2 * time.Minute); j.State != store.Done; time.Sleep(200 * time.Millisecond) {
		if _, err := call("GET", "/jobs/"+j.ID, "", &j); err != nil || j.State == store.Failed || time.Now().After(deadline) {
			return fmt.Errorf("job %+v, %v", j, err)
		}
	}
	var doc report.Document
	if status, err := call("GET", "/media/"+sha, "", &doc); err != nil || status != http.StatusOK || len(doc.Results) != 1 || doc.File.Name != "original" {
		return fmt.Errorf("GET /media: %d, %v, %+v", status, err, doc)
	}
	if status, err := call("POST", "/jobs", `{"sha256":"`+sha+`","recipe":{"widths":[80]}}`, nil); err != nil || status != http.StatusNotFound {
		return fmt.Errorf("the original outlived its job: %d, %v", status, err)
	}

	return nil
}

func serviceJob(ctx context.Context, base, path string) error {
	call := func(method, target, body string, v any) (int, error) {
		req, err := http.NewRequestWithContext(ctx, method, base+target, strings.NewReader(body))
		if err != nil {
			return 0, err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err
		}
		defer func() { _ = resp.Body.Close() }()
		if v != nil {
			return resp.StatusCode, json.NewDecoder(resp.Body).Decode(v)
		}

		return resp.StatusCode, nil
	}
	var j store.Job
	if status, err := call("POST", "/jobs", `{"path":"`+path+`","recipe":{"widths":[160]}}`, &j); err != nil || status != http.StatusAccepted {
		return fmt.Errorf("POST /jobs: %d, %v", status, err)
	}
	for deadline := time.Now().Add(2 * time.Minute); j.State != store.Done; time.Sleep(200 * time.Millisecond) {
		if _, err := call("GET", "/jobs/"+j.ID, "", &j); err != nil || j.State == store.Failed || time.Now().After(deadline) {
			return fmt.Errorf("job %+v, %v", j, err)
		}
	}
	var doc report.Document
	if status, err := call("GET", "/media/"+j.SHA256, "", &doc); err != nil || status != http.StatusOK || len(doc.Results) != 1 {
		return fmt.Errorf("GET /media: %d, %v, %+v", status, err, doc)
	}
	file := doc.Results[0].Renditions[0].Fallback.File
	if status, err := call("GET", "/media/"+j.SHA256+"/files/"+j.Recipe+"/"+file, "", nil); err != nil || status != http.StatusOK {
		return fmt.Errorf("GET %s: %d, %v", file, status, err)
	}
	if status, err := call("DELETE", "/media/"+j.SHA256+"/results/"+j.Recipe, "", nil); err != nil || status != http.StatusNoContent {
		return fmt.Errorf("DELETE: %d, %v", status, err)
	}
	if status, err := call("GET", "/media/"+j.SHA256, "", nil); err != nil || status != http.StatusNotFound {
		return fmt.Errorf("GET /media after DELETE: %d, %v", status, err)
	}

	return nil
}

var _ = cli.ExitOK

// apng builds an animated PNG from frames of the same size, each shown for a tenth of a second.
func apng(t *testing.T, frames []*image.Paletted) []byte {
	t.Helper()
	chunk := func(kind string, body []byte) []byte {
		c := binary.BigEndian.AppendUint32(nil, uint32(len(body)))
		c = append(append(c, kind...), body...)

		return binary.BigEndian.AppendUint32(c, crc32.ChecksumIEEE(c[4:]))
	}
	// parts returns IHDR and the joined IDAT data of a plain PNG
	parts := func(img image.Image) (ihdr, idat []byte) {
		var b bytes.Buffer
		if err := png.Encode(&b, img); err != nil {
			t.Fatal(err)
		}
		data := b.Bytes()
		for pos := 8; pos+12 <= len(data); {
			n := int(binary.BigEndian.Uint32(data[pos:]))
			switch string(data[pos+4 : pos+8]) {
			case "IHDR":
				ihdr = data[pos+8 : pos+8+n]
			case "IDAT":
				idat = append(idat, data[pos+8:pos+8+n]...)
			}
			pos += 12 + n
		}

		return ihdr, idat
	}
	bounds := frames[0].Bounds()
	seq := uint32(0)
	control := func() []byte {
		c := binary.BigEndian.AppendUint32(nil, seq)
		c = binary.BigEndian.AppendUint32(c, uint32(bounds.Dx()))
		c = binary.BigEndian.AppendUint32(c, uint32(bounds.Dy()))
		c = append(c, make([]byte, 8)...)
		c = append(c, 0, 1, 0, 10, 0, 0)
		seq++

		return chunk("fcTL", c)
	}
	out := []byte("\x89PNG\r\n\x1a\n")
	var ihdr []byte
	for i, f := range frames {
		img := image.NewNRGBA(bounds)
		draw.Draw(img, bounds, f, image.Point{}, draw.Src)
		head, data := parts(img)
		if i == 0 {
			ihdr = head
			out = append(out, chunk("IHDR", ihdr)...)
			out = append(out, chunk("acTL", binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, uint32(len(frames))), 0))...)
			out = append(out, control()...)
			out = append(out, chunk("IDAT", data)...)
			continue
		}
		out = append(out, control()...)
		out = append(out, chunk("fdAT", append(binary.BigEndian.AppendUint32(nil, seq), data...))...)
		seq++
	}

	return append(out, chunk("IEND", nil)...)
}
