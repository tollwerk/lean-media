package optimize

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"sync"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/analyze"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
)

// Codecs of the video of an animation.
const (
	formatAV1 = "av1"
	formatVP9 = "vp9"
)

// videoFormat is one encoding of the video of an animation. The setting is
// fixed: the maintainer chose it by eye on the animations of tollwerk.de.
type videoFormat struct {
	enc   encoder
	pixel string
	codec []string
	crf   int
}

var videoFormats = []videoFormat{
	{enc: encoder{format: formatAV1, ext: "mp4", tool: "ffmpeg"}, pixel: "yuv420p10le", crf: 24, codec: []string{"-c:v", "libaom-av1", "-cpu-used", "6", "-row-mt", "1", "-tiles", "2x1", "-movflags", "+faststart"}},
	{enc: encoder{format: formatVP9, ext: "webm", tool: "ffmpeg"}, pixel: "yuv420p", crf: 22, codec: []string{"-c:v", "libvpx-vp9", "-cpu-used", "2", "-row-mt", "1"}},
}

// video turns an animated GIF into silent videos and keeps those smaller than
// the GIF, ordered by size. A failed encoder never fails the job.
func (j *job) video(ctx context.Context) (*report.Video, error) {
	a := j.medium.Analysis
	if j.recipe.Video == 0 || a.Format != analyze.FormatGIF {
		return nil, nil
	}
	// both edges are even, which video with halved color resolution needs
	width := max(min(j.recipe.Video, a.Width)/2*2, 2)
	height := max(2*int(math.Round(float64(width)*float64(a.Height)/float64(a.Width)/2)), 2)
	found := make([]*candidate, len(videoFormats))
	var wg sync.WaitGroup
	for i := range videoFormats {
		wg.Go(func() {
			if !j.acquire(ctx) {
				return
			}
			defer func() { <-j.o.slots }()
			c, err := j.encodeVideo(ctx, &videoFormats[i], width, height)
			if err != nil {
				j.fail(err)
				return
			}
			found[i] = &c
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, fmt.Errorf("video: %w", err)
	}

	v := report.Video{Width: width, Height: height, Variants: []report.Encoding{}, Rejected: []report.Rejected{}}
	var cands []candidate
	for i, c := range found {
		if c == nil {
			v.Rejected = append(v.Rejected, report.Rejected{Format: videoFormats[i].enc.format, Reason: reasonToolFailure})
			continue
		}
		cands = append(cands, *c)
	}
	variants, rejected := choose(cands, j.medium.File.Bytes)
	v.Rejected = append(v.Rejected, rejected...)
	for _, c := range variants {
		file := fmt.Sprintf("video-%d.%s", width, c.enc.ext)
		n, err := j.keep(c.path, file)
		if err != nil {
			return nil, err
		}
		v.Variants = append(v.Variants, report.Encoding{File: file, Format: c.enc.format, Tool: j.o.tool(c.enc.tool), Setting: fmt.Sprintf("crf%d", c.q), Bytes: n})
	}

	return &v, nil
}

// encodeVideo writes the animation in one format, frame by frame with the
// times of the GIF, without sound and metadata. The GIF decoder shows
// transparent pixels in white.
func (j *job) encodeVideo(ctx context.Context, f *videoFormat, width, height int) (candidate, error) {
	path := j.path("video." + f.enc.ext)
	args := slices.Concat([]string{
		"-nostdin", "-v", "error", "-i", j.medium.Input(), "-an", "-map_metadata", "-1", "-bitexact",
		"-vf", fmt.Sprintf("scale=%d:%d:flags=lanczos:out_color_matrix=bt709:out_range=tv,format=%s", width, height, f.pixel),
		"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-fps_mode", "passthrough",
	}, f.codec, []string{"-crf", strconv.Itoa(f.crf), "-b:v", "0", path})
	if err := j.call(ctx, f.enc.tool, args...); err != nil {
		return candidate{}, err
	}
	n := size(path)
	if n < 0 {
		return candidate{}, fmt.Errorf("%s wrote no file", f.enc.tool)
	}

	return candidate{enc: f.enc, path: path, bytes: n, q: f.crf}, nil
}
