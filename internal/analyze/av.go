package analyze

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/mp4"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
)

type probe struct {
	Format struct {
		Name     string `json:"format_name"`
		Duration string `json:"duration"`
		BitRate  string `json:"bit_rate"`
	} `json:"format"`
	Streams []struct {
		Type        string `json:"codec_type"`
		Codec       string `json:"codec_name"`
		FrameRate   string `json:"avg_frame_rate"`
		SampleRate  string `json:"sample_rate"`
		Disposition struct {
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
		Width    int `json:"width"`
		Height   int `json:"height"`
		Channels int `json:"channels"`
	} `json:"streams"`
}

// media analyzes a video or audio file with ffprobe; lean-media reads the
// boxes of MP4 itself from the opened file.
func (a *Analyzer) media(ctx context.Context, path string, f *os.File, format string) (report.Analysis, error) {
	out, err := a.Runner.Run(ctx, "ffprobe", "-v", "error", "-print_format", "json", "-show_format", "-show_streams", path)
	if err != nil {
		return report.Analysis{}, fmt.Errorf("probe: %w", err)
	}
	var p probe
	if jsonErr := json.Unmarshal(out.Stdout, &p); jsonErr != nil {
		return report.Analysis{}, fmt.Errorf("probe: read output: %w", jsonErr)
	}
	result := report.Analysis{Kind: report.KindAudio, Format: format, Container: p.Format.Name}
	result.Duration, _ = strconv.ParseFloat(p.Format.Duration, 64)
	result.BitRate, _ = strconv.ParseInt(p.Format.BitRate, 10, 64)
	if a.MaxDuration > 0 && result.Duration > a.MaxDuration {
		return report.Analysis{}, fmt.Errorf("%w: %.0f seconds", ErrTooLarge, result.Duration)
	}
	for _, s := range p.Streams {
		if s.Type != "video" && s.Type != "audio" {
			continue
		}
		stream := report.Stream{Type: s.Type, Codec: s.Codec, Width: s.Width, Height: s.Height, Channels: s.Channels}
		stream.SampleRate, _ = strconv.Atoi(s.SampleRate)
		if s.Type == "video" {
			stream.FrameRate = rate(s.FrameRate)
			if s.Disposition.AttachedPic == 0 {
				result.Kind = report.KindVideo
				result.Width, result.Height = s.Width, s.Height
			}
		}
		result.Streams = append(result.Streams, stream)
	}
	if format == FormatMP4 {
		result.Index, err = indexPosition(f)
		if err != nil {
			return report.Analysis{}, err
		}
	}

	return result, nil
}

// rate reads a frame rate such as "30000/1001".
func rate(value string) float64 {
	num, den, found := strings.Cut(value, "/")
	n, err := strconv.ParseFloat(num, 64)
	if err != nil {
		return 0
	}
	if !found {
		return n
	}
	d, err := strconv.ParseFloat(den, 64)
	if err != nil || d == 0 {
		return 0
	}

	return float64(int(n/d*1000+0.5)) / 1000
}

// indexPosition reads the position of the index; broken boxes after it do
// not matter, since players read the file the same way.
func indexPosition(f *os.File) (string, error) {
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat: %w", err)
	}
	boxes, err := mp4.Boxes(f, info.Size())
	position := mp4.IndexPosition(boxes)
	if err != nil && position == mp4.None {
		return "", fmt.Errorf("read boxes: %w", err)
	}

	return string(position), nil
}
