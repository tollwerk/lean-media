package optimize

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/analyze"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/recipe"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
)

const (
	// graphicTarget is the default score for graphics (provisional, see the specification).
	graphicTarget = 90
	// referenceQuality is the JPEG quality of TYPO3 and most CMS, the default target for photos.
	referenceQuality = "85"
	// unbounded stands for "no limit" in a size argument of vips.
	unbounded = "10000000"
	measure   = "ssimulacra2"
)

// Sources of the quality target.
const (
	sourceReference = "jpeg-q85-reference"
	sourceDefault   = "graphic-default"
	sourceRecipe    = "recipe"
)

// Reasons for rejected candidates.
const (
	reasonLarger      = "larger than fallback"
	reasonSameFormat  = "larger than another candidate of the same format"
	reasonNotReached  = "target not reached"
	reasonToolFailure = "tool failed"
	reasonTooSmall    = "too small to measure"
)

// minMeasurable is the shortest edge SSIMULACRA 2 measures.
const minMeasurable = 8

// sourceOptions writes the PNG of a rendition fast and without metadata.
const sourceOptions = "[compression=1,bitdepth=8,keep=none]"

// raster produces the renditions and the preview of a photo or graphic.
func (j *job) raster(ctx context.Context, result *report.Result) error {
	input := j.medium.Input()
	switch j.medium.Analysis.Format {
	case analyze.FormatAVIF:
		input = j.path("input.png")
		if err := j.call(ctx, "avifdec", j.medium.Input(), input); err != nil {
			return err
		}
	case analyze.FormatJXL:
		input = j.path("input.png")
		if err := j.call(ctx, "djxl", j.medium.Input(), input); err != nil {
			return err
		}
	}
	// orient, convert to sRGB and drop all metadata once
	normalized := j.path("normalized.v")
	if err := j.call(ctx, "vips", "thumbnail", input, normalized, unbounded, "--height", unbounded, "--size", "down", "--output-profile", "srgb"); err != nil {
		return err
	}
	width, height, err := j.dimensions(ctx, normalized)
	if err != nil {
		return err
	}
	result.Target = j.target()

	type task struct {
		file  string
		crop  recipe.Crop
		width int
	}
	var tasks []task
	var previewFrom string
	for i, c := range j.recipe.Crops {
		file, cropWidth, cropHeight, err := j.crop(ctx, normalized, c, width, height, i)
		if err != nil {
			return err
		}
		if i == 0 {
			previewFrom = file
		}
		for _, w := range j.recipe.WidthsFor(cropWidth) {
			h := int64(math.Ceil(float64(w) * float64(cropHeight) / float64(cropWidth)))
			if j.o.MaxPixels > 0 && int64(w)*h > j.o.MaxPixels {
				return fmt.Errorf("%w: rendition of %d×%d pixels", analyze.ErrTooLarge, w, h)
			}
			tasks = append(tasks, task{crop: c, file: file, width: w})
		}
	}

	// the first failed rendition stops the others: the job fails anyway
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	renditions := make([]report.Rendition, len(tasks))
	var wg sync.WaitGroup
	for i, t := range tasks {
		wg.Go(func() {
			if !j.acquire(ctx) {
				return
			}
			defer func() { <-j.o.slots }()
			var err error
			if renditions[i], err = j.rendition(ctx, t.file, t.crop.Name, t.width); err != nil {
				cancel(err)
			}
		})
	}
	if j.wantsPreview() {
		wg.Go(func() {
			if !j.acquire(ctx) {
				return
			}
			defer func() { <-j.o.slots }()
			preview, err := j.preview(ctx, previewFrom)
			if err != nil {
				j.fail(err)
				return
			}
			result.Preview = preview
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return err
	}
	result.Renditions = renditions

	return nil
}

// acquire waits for a free slot; it reports false when the context ends first.
func (j *job) acquire(ctx context.Context) bool {
	select {
	case j.o.slots <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (j *job) wantsPreview() bool {
	a := j.medium.Analysis
	transparent := a.Transparency != nil && *a.Transparency

	return j.recipe.WantsPreview() && !transparent
}

// target returns the quality target of the job; a reference target gets its
// score per rendition. The target of a recipe applies to photos: text and lines
// of a graphic keep their own.
func (j *job) target() *report.Target {
	switch {
	case j.medium.Analysis.Kind == report.KindGraphic:
		return &report.Target{Measure: measure, Source: sourceDefault, Score: graphicTarget}
	case j.recipe.Target != nil:
		return &report.Target{Measure: measure, Source: sourceRecipe, Score: *j.recipe.Target}
	default:
		return &report.Target{Measure: measure, Source: sourceReference}
	}
}

// dimensions reads the size of an image with vipsheader.
func (j *job) dimensions(ctx context.Context, path string) (width, height int, err error) {
	values := make([]int, 2)
	for i, field := range []string{"width", "height"} {
		out, err := j.o.Runner.Run(ctx, "vipsheader", "-f", field, path)
		if err != nil {
			return 0, 0, fmt.Errorf("vipsheader: %w", err)
		}
		if values[i], err = strconv.Atoi(strings.TrimSpace(string(out.Stdout))); err != nil {
			return 0, 0, fmt.Errorf("vipsheader %s: %w", field, err)
		}
	}

	return values[0], values[1], nil
}

// crop cuts a relative crop out of the normalized image and returns its file and size.
func (j *job) crop(ctx context.Context, normalized string, c recipe.Crop, width, height, index int) (file string, cropWidth, cropHeight int, err error) {
	left, top := min(pixel(c.X, width), width-1), min(pixel(c.Y, height), height-1)
	w := min(max(pixel(c.Width, width), 1), width-left)
	h := min(max(pixel(c.Height, height), 1), height-top)
	if left == 0 && top == 0 && w == width && h == height {
		return normalized, width, height, nil
	}
	file = j.path(fmt.Sprintf("crop-%d.v", index))
	err = j.call(ctx, "vips", "crop", normalized, file, strconv.Itoa(left), strconv.Itoa(top), strconv.Itoa(w), strconv.Itoa(h))
	if err != nil {
		return "", 0, 0, err
	}

	return file, w, h, nil
}

func pixel(relative float64, size int) int {
	return int(math.Round(relative * float64(size)))
}

// rendition scales a crop to one width and finds its fallback and variants.
func (j *job) rendition(ctx context.Context, cropFile, cropName string, width int) (report.Rendition, error) {
	name := fmt.Sprintf("%s-%d", cropName, width)
	source := j.path(name + ".png")
	if err := j.call(ctx, "vips", "thumbnail", cropFile, source+sourceOptions, strconv.Itoa(width), "--height", unbounded); err != nil {
		return report.Rendition{}, err
	}
	w, h, err := j.dimensions(ctx, source)
	if err != nil {
		return report.Rendition{}, err
	}
	r := report.Rendition{Crop: cropName, Width: w, Height: h}
	base := j.path(name)
	if w < minMeasurable || h < minMeasurable {
		return j.unmeasured(ctx, &r, source, base, name)
	}
	var fallback candidate
	var cands []candidate
	var target float64
	if j.medium.Analysis.Kind == report.KindGraphic {
		target = graphicTarget
		fallback, cands, r.Rejected, err = j.graphic(ctx, source, base, target)
	} else {
		fallback, cands, r.Rejected, target, err = j.photo(ctx, source, base)
	}
	if err != nil {
		return report.Rendition{}, err
	}
	if j.medium.Analysis.Kind == report.KindPhoto && j.recipe.Target == nil {
		r.Target = round(target)
	}
	if r.Fallback, err = j.encoding(&fallback, name); err != nil {
		return report.Rendition{}, err
	}
	variants, rejected := choose(cands, fallback.bytes)
	r.Rejected = append(r.Rejected, rejected...)
	r.Variants = []report.Encoding{}
	for i := range variants {
		e, err := j.encoding(&variants[i], name)
		if err != nil {
			return report.Rendition{}, err
		}
		r.Variants = append(r.Variants, e)
	}
	if r.Rejected == nil {
		r.Rejected = []report.Rejected{}
	}

	return r, nil
}

// unmeasured produces only the fallback of a rendition too small for
// SSIMULACRA 2: a photo as JPEG at the reference quality, a graphic
// losslessly. Every candidate format counts as rejected.
func (j *job) unmeasured(ctx context.Context, r *report.Rendition, source, base, name string) (report.Rendition, error) {
	formats := []string{recipe.JXL, recipe.AVIF, recipe.WebP}
	var fallback candidate
	var err error
	if j.medium.Analysis.Kind == report.KindGraphic {
		formats = append(formats, recipe.PNG8)
		fallback, err = j.lossless(ctx, source, base)
	} else {
		q, _ := strconv.Atoi(referenceQuality)
		fallback, err = j.encode(ctx, jpegli, source, base, q)
	}
	if err != nil {
		return report.Rendition{}, err
	}
	if r.Fallback, err = j.encoding(&fallback, name); err != nil {
		return report.Rendition{}, err
	}
	r.Variants, r.Rejected = []report.Encoding{}, []report.Rejected{}
	for _, f := range formats {
		if j.recipe.Has(f) {
			r.Rejected = append(r.Rejected, report.Rejected{Format: f, Reason: reasonTooSmall})
		}
	}

	return *r, nil
}

// encoding keeps a candidate as an output file and describes it.
func (j *job) encoding(c *candidate, name string) (report.Encoding, error) {
	file := name + "." + c.enc.ext
	n, err := j.keep(c.path, file)
	if err != nil {
		return report.Encoding{}, err
	}
	setting := c.enc.setting(c.q)
	if c.enc.tool == "pngquant" {
		setting = "palette"
	}

	return report.Encoding{File: file, Format: c.enc.format, Tool: j.o.tool(c.enc.tool), Setting: setting, Bytes: n, Score: round(c.score)}, nil
}

func round(score float64) float64 {
	return math.Round(score*100) / 100
}

// photo finds the reference target, the jpegli fallback and the lossy candidates.
func (j *job) photo(ctx context.Context, source, base string) (fallback candidate, cands []candidate, rejected []report.Rejected, target float64, err error) {
	if j.recipe.Target != nil {
		target = *j.recipe.Target
	} else {
		reference := base + ".reference.jpg"
		if callErr := j.call(ctx, "vips", "copy", source, reference+"[Q="+referenceQuality+",keep=none]"); callErr != nil {
			return candidate{}, nil, nil, 0, callErr
		}
		if target, err = j.score(ctx, source, reference, formatJPEG); err != nil {
			return candidate{}, nil, nil, 0, err
		}
	}
	fallback, err = j.search(ctx, jpegli, source, base, target)
	if err != nil && !errors.Is(err, errNotReached) {
		return candidate{}, nil, nil, 0, err
	}
	cands, rejected = j.candidates(ctx, source, base, target, jxlLossy, avifLossy, webpLossy)

	return fallback, cands, rejected, target, nil
}

// lossless compresses the source with oxipng, the fallback of a graphic.
func (j *job) lossless(ctx context.Context, source, base string) (candidate, error) {
	oxipng := encoder{format: formatPNG, ext: "png", tool: "oxipng", lossless: true}
	fallback := candidate{enc: oxipng, path: base + ".oxipng.png", score: losslessScore}
	if err := j.call(ctx, "oxipng", "-o", "4", "--strip", "all", "--out", fallback.path, source); err != nil {
		return candidate{}, err
	}
	if fallback.bytes = size(fallback.path); fallback.bytes < 0 {
		return candidate{}, errors.New("oxipng wrote no file")
	}

	return fallback, nil
}

// graphic finds the PNG fallback, palette or not, and the lossless and lossy candidates.
func (j *job) graphic(ctx context.Context, source, base string, target float64) (fallback candidate, cands []candidate, rejected []report.Rejected, err error) {
	if fallback, err = j.lossless(ctx, source, base); err != nil {
		return candidate{}, nil, nil, err
	}
	if j.recipe.Has(recipe.PNG8) {
		palette, perr := j.palette(ctx, source, base)
		switch {
		case perr != nil:
			j.fail(perr)
			rejected = append(rejected, report.Rejected{Format: recipe.PNG8, Reason: reasonToolFailure})
		case palette.score < target:
			rejected = append(rejected, report.Rejected{Format: recipe.PNG8, Bytes: palette.bytes, Score: round(palette.score), Reason: reasonNotReached})
		case palette.bytes >= fallback.bytes:
			rejected = append(rejected, report.Rejected{Format: recipe.PNG8, Bytes: palette.bytes, Score: round(palette.score), Reason: reasonLarger})
		default:
			fallback = palette
		}
	}
	cands, more := j.candidates(ctx, source, base, target, jxlLossless, webpLossless, jxlLossy, avifLossy, webpLossy)

	return fallback, cands, append(rejected, more...), nil
}

// palette reduces the source to at most 256 colors and compresses the result losslessly.
func (j *job) palette(ctx context.Context, source, base string) (candidate, error) {
	quantised := base + ".pngquant.png"
	if err := j.call(ctx, "pngquant", "--speed", "1", "--strip", "--force", "--output", quantised, "--", source); err != nil {
		return candidate{}, err
	}
	c := candidate{enc: encoder{format: formatPNG, ext: "png", tool: "pngquant"}, path: base + ".palette.png"}
	if err := j.call(ctx, "oxipng", "-o", "4", "--strip", "all", "--out", c.path, quantised); err != nil {
		return candidate{}, err
	}
	if c.bytes = size(c.path); c.bytes < 0 {
		return candidate{}, errors.New("oxipng wrote no file")
	}
	var err error
	c.score, err = j.score(ctx, source, c.path, formatPNG)

	return c, err
}

// candidates encodes the source with every encoder the recipe allows.
func (j *job) candidates(ctx context.Context, source, base string, target float64, encoders ...encoder) ([]candidate, []report.Rejected) {
	var found []candidate
	var rejected []report.Rejected
	for _, e := range encoders {
		if !j.recipe.Has(e.format) {
			continue
		}
		c, err := j.search(ctx, e, source, base, target)
		switch {
		case errors.Is(err, errNotReached):
			rejected = append(rejected, report.Rejected{Format: e.format, Bytes: c.bytes, Score: round(c.score), Reason: reasonNotReached})
		case err != nil:
			j.fail(err)
			rejected = append(rejected, report.Rejected{Format: e.format, Reason: reasonToolFailure})
		default:
			found = append(found, c)
		}
	}

	return found, rejected
}

// choose keeps the smallest candidate of each format if it is smaller than
// the fallback, ordered by size.
func choose(cands []candidate, fallbackBytes int64) (variants []candidate, rejected []report.Rejected) {
	sort.SliceStable(cands, func(a, b int) bool { return cands[a].bytes < cands[b].bytes })
	seen := map[string]bool{}
	for _, c := range cands {
		reject := report.Rejected{Format: c.enc.format, Bytes: c.bytes, Score: round(c.score)}
		switch {
		case c.bytes >= fallbackBytes:
			reject.Reason = reasonLarger
		case seen[c.enc.format]:
			reject.Reason = reasonSameFormat
		default:
			seen[c.enc.format] = true
			variants = append(variants, c)

			continue
		}
		rejected = append(rejected, reject)
	}

	return variants, rejected
}
