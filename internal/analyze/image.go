package analyze

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strconv"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run"
)

const (
	// paletteLimit is the largest number of colors a palette image holds.
	paletteLimit = 256
	opaque       = 0xffff
)

// ErrTooLarge reports a medium above the configured limits.
var ErrTooLarge = errors.New("medium exceeds the limits")

// decoders turn formats the standard library cannot read into PNG.
var decoders = map[string]func(in, out string) (string, []string){
	FormatWebP: func(in, out string) (string, []string) { return "dwebp", []string{in, "-o", out} },
	FormatAVIF: func(in, out string) (string, []string) { return "avifdec", []string{in, out} },
	FormatJXL:  func(in, out string) (string, []string) { return "djxl", []string{in, out} },
}

// raster analyzes a raster image held in data.
func (a *Analyzer) raster(ctx context.Context, path, format string, data []byte) (report.Analysis, error) {
	result := report.Analysis{Format: format, Frames: 1}
	e := readEmbedded(format, data)
	switch format {
	case FormatJPEG, FormatPNG, FormatWebP:
		// lean-media reads the metadata of these formats; for the others it stays unknown
		result.Metadata = metadataOf(e)
	}
	result.BitDepth = e.bitDepth
	result.ICCProfile = iccDescription(e.icc)

	img, frames, err := a.decode(ctx, path, format, data)
	if err != nil {
		return report.Analysis{}, err
	}
	bounds := img.Bounds()
	result.Width, result.Height, result.Frames = bounds.Dx(), bounds.Dy(), frames
	if result.BitDepth == 0 {
		result.BitDepth = bitDepth(img)
	}
	result.ColorSpace = colorSpace(img)
	transparent, colors := pixels(img)
	result.Transparency = &transparent
	result.Colors = colors
	result.Kind = rasterKind(format, frames, transparent, colors)

	return result, nil
}

// decode reads the first frame and counts the frames, within the pixel limit.
func (a *Analyzer) decode(ctx context.Context, path, format string, data []byte) (image.Image, int, error) {
	if toPNG, ok := decoders[format]; ok {
		width, height, err := headerSize(format, data)
		if err == nil {
			err = a.limit(width, height)
		}
		if err != nil {
			return nil, 0, err
		}
		dir, err := os.MkdirTemp("", "decode-")
		if err != nil {
			return nil, 0, fmt.Errorf("decode %s: %w", format, err)
		}
		defer func() { _ = os.RemoveAll(dir) }()
		out := filepath.Join(dir, "decoded.png")
		tool, args := toPNG(path, out)
		if _, err = a.Runner.Run(run.InDir(ctx, dir), tool, args...); err != nil {
			return nil, 0, fmt.Errorf("decode %s: %w", format, err)
		}
		decoded, err := os.ReadFile(filepath.Clean(out))
		if err != nil {
			return nil, 0, fmt.Errorf("read decoded image: %w", err)
		}
		data, format = decoded, FormatPNG
	}
	if err := a.checkPixels(format, data); err != nil {
		return nil, 0, err
	}
	r := bytes.NewReader(data)
	var img image.Image
	var err error
	frames := 1
	switch format {
	case FormatJPEG:
		img, err = jpeg.Decode(r)
	case FormatPNG:
		img, err = png.Decode(r)
	default:
		if frames, err = gifFrames(data); err == nil {
			img, err = gif.Decode(r)
		}
	}
	if err != nil {
		return nil, 0, fmt.Errorf("decode %s: %w", format, err)
	}

	return img, frames, nil
}

func (a *Analyzer) checkPixels(format string, data []byte) error {
	var cfg image.Config
	var err error
	r := bytes.NewReader(data)
	switch format {
	case FormatJPEG:
		cfg, err = jpeg.DecodeConfig(r)
	case FormatPNG:
		cfg, err = png.DecodeConfig(r)
	default:
		cfg, err = gif.DecodeConfig(r)
	}
	if err != nil {
		return fmt.Errorf("read size of %s: %w", format, err)
	}
	return a.limit(cfg.Width, cfg.Height)
}

// limit checks a size against the pixel limit.
func (a *Analyzer) limit(width, height int) error {
	if a.MaxPixels > 0 && int64(width)*int64(height) > a.MaxPixels {
		return fmt.Errorf("%w: %d×%d pixels", ErrTooLarge, width, height)
	}

	return nil
}

// pixels tells whether any pixel is transparent and how many colors the
// image has, exactly up to 256 and as ">256" above. An image type without
// alpha stops at 257 colors.
func pixels(img image.Image) (transparent bool, colors string) {
	opaqueType := false
	if o, ok := img.(interface{ Opaque() bool }); ok {
		_, isPaletted := img.(*image.Paletted)
		opaqueType = !isPaletted && o.Opaque()
	}
	seen := map[[4]uint32]struct{}{}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, al := img.At(x, y).RGBA()
			transparent = transparent || al != opaque
			if len(seen) <= paletteLimit {
				seen[[4]uint32{r, g, bl, al}] = struct{}{}
			}
			if len(seen) > paletteLimit && (transparent || opaqueType) {
				return transparent, ">256"
			}
		}
	}
	if len(seen) > paletteLimit {
		return transparent, ">256"
	}

	return transparent, strconv.Itoa(len(seen))
}

// rasterKind sorts a raster image; a JPEG is always a photo, since it has no
// transparency and its colors say nothing about its content.
func rasterKind(format string, frames int, transparent bool, colors string) string {
	switch {
	case frames > 1:
		return report.KindAnimation
	case format == FormatJPEG:
		return report.KindPhoto
	case transparent || colors != ">256":
		return report.KindGraphic
	default:
		return report.KindPhoto
	}
}

func colorSpace(img image.Image) string {
	switch img.(type) {
	case *image.Gray, *image.Gray16:
		return "gray"
	case *image.CMYK:
		return "cmyk"
	default:
		return "rgb"
	}
}

func bitDepth(img image.Image) int {
	switch img.(type) {
	case *image.RGBA64, *image.NRGBA64, *image.Gray16:
		return 16
	default:
		return 8
	}
}
