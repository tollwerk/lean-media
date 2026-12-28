// Package recipe reads, checks and identifies the recipe of an optimization:
// crops, widths, formats, quality target, preview, upscaling and video.
package recipe

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
)

// Candidate formats a recipe may name.
const (
	JXL  = "jxl"
	AVIF = "avif"
	WebP = "webp"
	PNG8 = "png8"
)

// AllFormats are the candidate formats in their default order.
var AllFormats = []string{JXL, AVIF, WebP, PNG8}

// maxWidth bounds a requested width.
const maxWidth = 65535

// cropName limits crop names to what file names and URLs carry unchanged.
var cropName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ErrInvalid reports a recipe that cannot be used.
var ErrInvalid = errors.New("invalid recipe")

// Crop is a part of the image, relative to its size (0 to 1).
type Crop struct {
	Name   string  `json:"name"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Recipe tells lean-media what to produce.
type Recipe struct {
	Target  *float64 `json:"target"`
	Preview *bool    `json:"preview,omitempty"`
	Crops   []Crop   `json:"crops"`
	Widths  []int    `json:"widths"`
	Formats []string `json:"formats"`
	Upscale bool     `json:"upscale"`
	// Video is the largest width of the video of an animated GIF; zero means no video.
	Video int `json:"video,omitempty"`
}

// Default returns the recipe used without one: one crop, the full width,
// all formats and a preview.
func Default() Recipe {
	r := Recipe{}
	r.normalize()

	return r
}

// WithWidths returns the default recipe with the given widths.
func WithWidths(widths ...int) (Recipe, error) {
	r := Recipe{Widths: widths}
	if err := r.Validate(); err != nil {
		return Recipe{}, err
	}
	r.normalize()

	return r, nil
}

// Read parses a recipe and fills in the defaults.
func Read(r io.Reader) (Recipe, error) {
	var rec Recipe
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(&rec); err != nil {
		return Recipe{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := rec.Validate(); err != nil {
		return Recipe{}, err
	}
	rec.normalize()

	return rec, nil
}

// Validate checks the values of a recipe.
func (r *Recipe) Validate() error {
	names := map[string]bool{}
	for _, c := range r.Crops {
		if !cropName.MatchString(c.Name) || names[c.Name] {
			return fmt.Errorf("%w: crop names must be unique and consist of letters, digits, - and _", ErrInvalid)
		}
		names[c.Name] = true
		if c.X < 0 || c.Y < 0 || c.Width <= 0 || c.Height <= 0 || c.X+c.Width > 1.000001 || c.Y+c.Height > 1.000001 {
			return fmt.Errorf("%w: crop %q lies outside the image", ErrInvalid, c.Name)
		}
	}
	for _, w := range r.Widths {
		if w < 1 || w > maxWidth {
			return fmt.Errorf("%w: width %d", ErrInvalid, w)
		}
	}
	if r.Video < 0 || r.Video > maxWidth {
		return fmt.Errorf("%w: video width %d", ErrInvalid, r.Video)
	}
	for _, f := range r.Formats {
		if !slices.Contains(AllFormats, f) {
			return fmt.Errorf("%w: unknown format %q", ErrInvalid, f)
		}
	}
	if r.Target != nil && (*r.Target <= 0 || *r.Target > 100) {
		return fmt.Errorf("%w: target %v outside 0 to 100", ErrInvalid, *r.Target)
	}

	return nil
}

func (r *Recipe) normalize() {
	if len(r.Crops) == 0 {
		r.Crops = []Crop{{Name: "default", Width: 1, Height: 1}}
	}
	if r.Formats == nil {
		r.Formats = slices.Clone(AllFormats)
	}
	if r.Preview == nil {
		yes := true
		r.Preview = &yes
	}
	r.Widths = slices.Compact(sortedCopy(r.Widths))
	if len(r.Widths) == 0 {
		// missing and empty widths are the same recipe; null keeps existing hashes
		r.Widths = nil
	}
	r.Formats = slices.Compact(sortedCopy(r.Formats))
}

func sortedCopy[T int | string](values []T) []T {
	out := slices.Clone(values)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })

	return out
}

// Has tells whether the recipe asks for a format.
func (r *Recipe) Has(format string) bool {
	return slices.Contains(r.Formats, format)
}

// WantsPreview tells whether the recipe asks for a preview.
func (r *Recipe) WantsPreview() bool {
	return r.Preview == nil || *r.Preview
}

// Hash identifies a recipe by the SHA-256 of its normalized JSON form.
func (r *Recipe) Hash() string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	// a Recipe holds only plain values, so encoding cannot fail
	_ = enc.Encode(r)
	sum := sha256.Sum256(b.Bytes())

	return hex.EncodeToString(sum[:])
}

// WidthsFor returns the widths of a crop that is cropWidth pixels wide: every
// requested width up to the crop width, or above it with upscaling. The crop
// width itself takes the place of the widths above it and stands alone
// without requested widths; a crop wider than every requested width needs it
// not.
func (r *Recipe) WidthsFor(cropWidth int) []int {
	out := []int{}
	full := len(r.Widths) == 0
	for _, w := range r.Widths {
		if w <= cropWidth || r.Upscale {
			out = append(out, w)
		} else {
			full = true
		}
	}
	if full {
		out = append(out, cropWidth)
	}

	return slices.Compact(sortedCopy(out))
}
