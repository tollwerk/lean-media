package optimize

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/analyze"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/mp4"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
)

// Settings of the preview, as tollwerk.de uses them since 2019: 20 ellipses,
// drawn on a copy 256 pixels wide, blurred with a standard deviation of 12.
const (
	previewShapes = "20"
	previewMode   = "3"
	previewInput  = "256"
	previewFile   = "preview.svg"
	previewBlur   = `<filter id="b"><feGaussianBlur stdDeviation="12"/></filter>`
)

var (
	rootTag   = regexp.MustCompile(`<svg\b[^>]*>`)
	sizeAttrs = regexp.MustCompile(`\b(width|height)="([0-9.]+)"`)
)

// preview draws the first crop with geometric shapes as a small SVG.
func (j *job) preview(ctx context.Context, cropFile string) (*report.Preview, error) {
	if err := j.notInput(previewFile); err != nil {
		return nil, err
	}
	small := j.path("preview.png")
	if err := j.call(ctx, "vips", "thumbnail", cropFile, small+sourceOptions, previewInput, "--height", unbounded, "--size", "down"); err != nil {
		return nil, err
	}
	raw, minified := j.path("preview.raw.svg"), j.path("preview.min.svg")
	if err := j.call(ctx, "primitive", "-i", small, "-o", raw, "-m", previewMode, "-n", previewShapes); err != nil {
		return nil, err
	}
	if err := j.call(ctx, "svgo", "--multipass", "--quiet", "--input", raw, "--output", minified); err != nil {
		return nil, err
	}
	svg, err := os.ReadFile(filepath.Clean(minified))
	if err != nil {
		return nil, fmt.Errorf("preview: %w", err)
	}
	svg, err = blur(svg)
	if err != nil {
		return nil, err
	}
	if err := j.out.WriteFile(previewFile, svg, 0o600); err != nil {
		return nil, fmt.Errorf("preview: %w", err)
	}

	return &report.Preview{File: previewFile, Bytes: int64(len(svg)), Shapes: bytes.Count(svg, []byte("<ellipse")) + bytes.Count(svg, []byte("<circle"))}, nil
}

// blur adds the blur filter to the group of shapes, as tollwerk.de does, and
// a viewBox, so the preview scales when it is part of the page.
func blur(svg []byte) ([]byte, error) {
	loc := rootTag.FindIndex(svg)
	if loc == nil {
		return nil, fmt.Errorf("preview: no svg element")
	}
	root := string(svg[loc[0]:loc[1]])
	if !strings.Contains(root, "viewBox") {
		size := map[string]string{}
		for _, m := range sizeAttrs.FindAllStringSubmatch(root, -1) {
			size[m[1]] = m[2]
		}
		if size["width"] == "" || size["height"] == "" {
			return nil, fmt.Errorf("preview: no size on the svg element")
		}
		root = strings.Replace(root, "<svg", fmt.Sprintf(`<svg viewBox="0 0 %s %s"`, size["width"], size["height"]), 1)
	}
	body := string(svg[loc[1]:])
	if strings.Contains(body, "<g") {
		body = strings.Replace(body, "<g", `<g filter="url(#b)"`, 1)
	} else {
		end := strings.LastIndex(body, "</svg>")
		if end < 0 {
			return nil, fmt.Errorf("preview: svg element not closed")
		}
		body = `<g filter="url(#b)">` + body[:end] + "</g>" + body[end:]
	}

	return []byte(string(svg[:loc[0]]) + root + previewBlur + body), nil
}

// vectorFile is the name of the optimized SVG.
const vectorFile = "optimized.svg"

// vector optimizes an SVG with SVGO and keeps the input when SVGO fails or
// does not shrink it.
func (j *job) vector(ctx context.Context) (*report.Encoding, error) {
	minified := j.path(vectorFile)
	file := j.medium.Input()
	tool := Self
	if err := j.call(ctx, "svgo", "--multipass", "--quiet", "--input", file, "--output", minified); err != nil {
		j.fail(err)
	} else if n := size(minified); n > 0 && n < j.medium.File.Bytes {
		file, tool = minified, "svgo"
	}
	n, err := j.keep(file, vectorFile)
	if err != nil {
		return nil, err
	}

	return &report.Encoding{File: vectorFile, Format: formatSVG, Tool: j.o.tool(tool), Bytes: n}, nil
}

// animationExtensions name the files of animations by their format.
var animationExtensions = map[string]string{
	analyze.FormatGIF: "gif", analyze.FormatPNG: "png", analyze.FormatWebP: "webp",
	analyze.FormatAVIF: "avif", analyze.FormatJXL: "jxl",
}

// animation keeps an animation unchanged as the fallback of one rendition.
func (j *job) animation() ([]report.Rendition, error) {
	a := j.medium.Analysis
	ext, ok := animationExtensions[a.Format]
	if !ok {
		return nil, fmt.Errorf("no animation in %s", a.Format)
	}
	name := "default-" + strconv.Itoa(a.Width) + "." + ext
	n, err := j.keep(j.medium.Input(), name)
	if err != nil {
		return nil, err
	}

	return []report.Rendition{{
		Crop: "default", Width: a.Width, Height: a.Height,
		Fallback: report.Encoding{File: name, Format: a.Format, Tool: j.o.tool(Self), Bytes: n},
		Variants: []report.Encoding{}, Rejected: []report.Rejected{},
	}}, nil
}

// faststartExtensions are the extensions a faststart copy keeps; any other
// becomes .mp4, so the name stays fetchable.
var faststartExtensions = map[string]bool{".mp4": true, ".m4v": true, ".m4a": true, ".mov": true}

// faststart writes an MP4 with its index at the end as a copy with the index in front.
func (j *job) faststart() (*report.Encoding, error) {
	if j.medium.Analysis.Index != string(mp4.End) {
		return nil, nil
	}
	ext := strings.ToLower(filepath.Ext(j.medium.File.Name))
	if !faststartExtensions[ext] {
		ext = ".mp4"
	}
	name := "faststart" + ext
	out := filepath.Join(j.out.Name(), name)
	if err := j.notInput(name); err != nil {
		return nil, err
	}
	src := j.medium.Opened()
	if src == nil {
		f, err := analyze.OpenFile(j.medium.Path)
		if err != nil {
			return nil, fmt.Errorf("faststart: %w", err)
		}
		defer func() { _ = f.Close() }()
		src = f
	}
	if err := Faststart(src, out); err != nil {
		return nil, err
	}

	return &report.Encoding{File: name, Format: j.medium.Analysis.Format, Tool: j.o.tool(Self), Bytes: size(out)}, nil
}

// Faststart writes the opened file src with its index moved to the front
// into out. It writes a temporary file next to out and renames it, so out
// stays as it was unless the whole file is written.
func Faststart(src *os.File, out string) (err error) {
	out = filepath.Clean(out)
	info, err := src.Stat()
	if err != nil {
		return fmt.Errorf("faststart: %w", err)
	}
	if existing, statErr := os.Stat(out); statErr == nil && os.SameFile(existing, info) {
		return fmt.Errorf("faststart: %w: %s", ErrInputInOutput, out)
	}
	dst, err := os.CreateTemp(filepath.Dir(out), ".faststart-*")
	if err != nil {
		return fmt.Errorf("faststart: %w", err)
	}
	defer func() {
		if err != nil {
			_ = dst.Close()
			_ = os.Remove(dst.Name())
		}
	}()
	err = mp4.Faststart(src, info.Size(), dst)
	if err != nil {
		return err
	}
	if err = dst.Close(); err != nil {
		return fmt.Errorf("faststart: %w", err)
	}
	if err = os.Rename(dst.Name(), out); err != nil {
		return fmt.Errorf("faststart: %w", err)
	}

	return nil
}
