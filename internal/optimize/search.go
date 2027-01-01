package optimize

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/tollwerk/lean-media/internal/recipe"
)

// Range of the quality setting searched by bisection, as in the measurement
// of 22 December 2026.
const (
	lowestSetting  = 20
	highestSetting = 100
	losslessScore  = 100
)

// Formats of produced files.
const (
	formatJPEG = "jpeg"
	formatPNG  = "png"
	formatSVG  = "svg"
)

// errNotReached reports a candidate that misses the target at every setting.
var errNotReached = errors.New("target not reached")

// encoder writes one format at a given setting.
type encoder struct {
	args func(in, out string, q int) []string
	// thorough, if set, takes the place of args for the last steps of the search: slower, but smaller files.
	thorough func(in, out string, q int) []string
	format   string
	ext      string
	tool     string
	lossless bool
}

func (e encoder) setting(q int) string {
	if e.lossless {
		return "lossless"
	}

	return "q" + strconv.Itoa(q)
}

var (
	jpegli = encoder{format: formatJPEG, ext: "jpg", tool: "cjpegli", args: func(in, out string, q int) []string {
		return []string{in, out, "-q", strconv.Itoa(q)}
	}}
	jxlLossy = encoder{format: recipe.JXL, ext: "jxl", tool: "cjxl", args: func(in, out string, q int) []string {
		return []string{in, out, "-q", strconv.Itoa(q), "-e", "7"}
	}}
	// Since libjxl 0.13 effort 7 no longer looks for repeated patterns by itself. With that search,
	// the largest groups and every predictor, 14 graphics came out 9 % smaller than with 0.11.
	jxlLossless = encoder{format: recipe.JXL, ext: "jxl", tool: "cjxl", lossless: true, args: func(in, out string, _ int) []string {
		return []string{in, out, "-d", "0", "-e", "7", "-g", "3", "-P", "15", "--patches=1"}
	}}
	// Speed 3 takes about ten times as long as speed 6 and saves about 10 % at the same score.
	avifLossy = encoder{format: recipe.AVIF, ext: "avif", tool: "avifenc", args: avifArgs("6"), thorough: avifArgs("3")}
	webpLossy = encoder{format: recipe.WebP, ext: "webp", tool: "cwebp", args: func(in, out string, q int) []string {
		return []string{"-q", strconv.Itoa(q), "-m", "6", "-sharp_yuv", "-metadata", "none", "-quiet", in, "-o", out}
	}}
	webpLossless = encoder{format: recipe.WebP, ext: "webp", tool: "cwebp", lossless: true, args: func(in, out string, _ int) []string {
		return []string{"-lossless", "-z", "9", "-metadata", "none", "-quiet", in, "-o", out}
	}}
)

// avifArgs returns the arguments of avifenc at the given speed.
func avifArgs(speed string) func(in, out string, q int) []string {
	return func(in, out string, q int) []string {
		return []string{"-q", strconv.Itoa(q), "--qalpha", strconv.Itoa(q), "-s", speed, "--ignore-exif", "--ignore-xmp", "--ignore-icc", in, out}
	}
}

// decode writes a file of the given format as PNG for scoring and returns its path.
func (j *job) decode(ctx context.Context, path, format string) (string, error) {
	png := path + ".png"
	var err error
	switch format {
	case formatPNG:
		return path, nil
	case formatJPEG:
		err = j.call(ctx, "vips", "copy", path, png)
	case recipe.AVIF:
		err = j.call(ctx, "avifdec", "--depth", "8", path, png)
	case recipe.WebP:
		err = j.call(ctx, "dwebp", "-quiet", path, "-o", png)
	case recipe.JXL:
		err = j.call(ctx, "djxl", path, png)
	default:
		err = fmt.Errorf("no decoder for %s", format)
	}
	if err != nil {
		return "", err
	}

	return png, nil
}

// score measures SSIMULACRA 2 between the source and a file of the given format.
func (j *job) score(ctx context.Context, source, path, format string) (float64, error) {
	decoded, err := j.decode(ctx, path, format)
	if err != nil {
		return 0, err
	}
	out, err := j.o.Runner.Run(ctx, "ssimulacra2", source, decoded)
	if decoded != path {
		_ = os.Remove(decoded)
	}
	if err != nil {
		return 0, fmt.Errorf("ssimulacra2: %w", err)
	}
	fields := strings.Fields(string(out.Stdout))
	if len(fields) == 0 {
		return 0, errors.New("ssimulacra2: no score")
	}
	s, err := strconv.ParseFloat(fields[len(fields)-1], 64)
	if err != nil {
		return 0, fmt.Errorf("ssimulacra2: %w", err)
	}

	return s, nil
}

// candidate is one encoded file in the working directory.
type candidate struct {
	path  string
	enc   encoder
	bytes int64
	score float64
	q     int
}

// encode writes the source with the encoder at setting q.
func (j *job) encode(ctx context.Context, e encoder, source, base string, q int) (candidate, error) {
	path := fmt.Sprintf("%s.%s.%s.%s", base, e.tool, e.setting(q), e.ext)
	if err := j.call(ctx, e.tool, e.args(source, path, q)...); err != nil {
		return candidate{}, err
	}
	n := size(path)
	if n < 0 {
		return candidate{}, fmt.Errorf("%s wrote no file", e.tool)
	}

	return candidate{enc: e, path: path, bytes: n, q: q}, nil
}

// search finds the lowest setting of a lossy encoder that reaches the target.
// It returns errNotReached with the best candidate when even the highest
// setting misses the target. An encoder with thorough arguments refines the
// result with them; if that fails, the result of the fast ones stays.
func (j *job) search(ctx context.Context, e encoder, source, base string, target float64) (candidate, error) {
	fast, err := j.bisect(ctx, e, source, base, target)
	if e.thorough == nil || (err != nil && !errors.Is(err, errNotReached)) {
		return fast, err
	}
	refined, ok := j.refine(ctx, e, source, base, target, fast.q)
	if ctx.Err() != nil {
		return candidate{}, ctx.Err()
	}
	if !ok || (err == nil && refined.bytes >= fast.bytes) {
		return fast, err
	}
	_ = os.Remove(fast.path)

	return refined, nil
}

// refine looks for the lowest setting that reaches the target with the thorough
// arguments, step by step from the setting the fast ones needed: the scores of
// both lie so close together that this takes only a few steps.
func (j *job) refine(ctx context.Context, e encoder, source, base string, target float64, start int) (candidate, bool) {
	e.args = e.thorough
	var best candidate
	for q, step := start, 0; q >= lowestSetting && q <= highestSetting; q += step {
		c, err := j.encode(ctx, e, source, base+".thorough", q)
		if err != nil {
			break
		}
		if c.score, err = j.score(ctx, source, c.path, e.format); err != nil {
			_ = os.Remove(c.path)

			break
		}
		if c.score < target {
			_ = os.Remove(c.path)
			if step < 0 {
				break
			}
			step = 1

			continue
		}
		if best.path != "" {
			_ = os.Remove(best.path)
		}
		best = c
		if step > 0 {
			break
		}
		step = -1
	}

	return best, best.path != ""
}

// bisect finds the lowest setting that reaches the target by halving the range.
func (j *job) bisect(ctx context.Context, e encoder, source, base string, target float64) (candidate, error) {
	if e.lossless {
		c, err := j.encode(ctx, e, source, base, 0)
		c.score = losslessScore

		return c, err
	}
	var best, highest candidate
	var tried []string
	// only the returned attempt stays: the others would fill the disk on large images
	defer func() {
		kept := best.path
		if kept == "" {
			kept = highest.path
		}
		for _, p := range tried {
			if p != kept {
				_ = os.Remove(p)
			}
		}
	}()
	lo, hi := lowestSetting, highestSetting
	for lo <= hi {
		q := (lo + hi) / 2
		c, err := j.encode(ctx, e, source, base, q)
		if err != nil {
			return candidate{}, err
		}
		tried = append(tried, c.path)
		if c.score, err = j.score(ctx, source, c.path, e.format); err != nil {
			return candidate{}, err
		}
		if q > highest.q {
			highest = c
		}
		if c.score >= target {
			best, hi = c, q-1
		} else {
			lo = q + 1
		}
	}
	if best.path == "" {
		return highest, errNotReached
	}

	return best, nil
}
