package analyze

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run"
)

// ErrUnsupported reports a file of a format lean-media does not handle.
var ErrUnsupported = errors.New("unsupported format")

// ErrChanged reports a file that changed after its analysis.
var ErrChanged = errors.New("file changed during processing")

// maxImageBytes bounds images and vector graphics, which lean-media reads
// into memory as a whole; the general limit is meant for video.
const maxImageBytes = 256 << 20

// Analyzer finds the properties of media files.
type Analyzer struct {
	Runner run.Runner
	// MaxPixels limits the size of images; zero means no limit.
	MaxPixels int64
	// MaxBytes limits the size of files; zero means no limit.
	MaxBytes int64
	// MaxDuration limits the length of video and audio in seconds; zero means no limit.
	MaxDuration float64
}

// Medium is an analyzed file.
type Medium struct {
	// Stat describes the file as it was hashed; nil when unknown.
	Stat     os.FileInfo
	Path     string
	SHA256   string
	File     report.File
	Analysis report.Analysis
}

// Unchanged reports ErrChanged when the file is no longer the one that was
// hashed: another file, another size or another modification time.
func (m *Medium) Unchanged() error {
	if m.Stat == nil {
		return nil
	}
	now, err := os.Stat(m.Path)
	if err != nil || !os.SameFile(now, m.Stat) || now.Size() != m.Stat.Size() || !now.ModTime().Equal(m.Stat.ModTime()) {
		return fmt.Errorf("%w: %s", ErrChanged, m.Path)
	}

	return nil
}

// Analyze reads the file at path and returns its properties.
func (a *Analyzer) Analyze(ctx context.Context, path string) (Medium, error) {
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err != nil {
		return Medium{}, fmt.Errorf("analyze: %w", err)
	}
	if !info.Mode().IsRegular() {
		return Medium{}, fmt.Errorf("analyze: %s is not a regular file", path)
	}
	if a.MaxBytes > 0 && info.Size() > a.MaxBytes {
		return Medium{}, fmt.Errorf("analyze: %w: %d bytes", ErrTooLarge, info.Size())
	}
	sum, head, stat, err := hashAndHead(path)
	if err != nil {
		return Medium{}, err
	}
	format := Sniff(head)
	m := Medium{
		Stat:   stat,
		Path:   path,
		SHA256: sum,
		File:   report.File{Name: filepath.Base(path), Bytes: info.Size(), MIME: MIME(format)},
	}

	switch format {
	case FormatJPEG, FormatPNG, FormatGIF, FormatWebP, FormatAVIF, FormatJXL, FormatSVG:
		if info.Size() > maxImageBytes {
			return Medium{}, fmt.Errorf("analyze: %w: %d bytes for an image", ErrTooLarge, info.Size())
		}
	}
	switch format {
	case FormatJPEG, FormatPNG, FormatGIF, FormatWebP, FormatAVIF, FormatJXL:
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return Medium{}, fmt.Errorf("analyze: %w", readErr)
		}
		m.Analysis, err = a.raster(ctx, path, format, data)
	case FormatSVG:
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return Medium{}, fmt.Errorf("analyze: %w", readErr)
		}
		m.Analysis, err = vector(data)
	case FormatMP4, FormatMatroska, FormatOgg, FormatMP3, FormatWAV:
		m.Analysis, err = a.media(ctx, path, format)
		if err == nil && m.Analysis.Kind == report.KindAudio && format == FormatMP4 {
			m.File.MIME = "audio/mp4"
		}
		if err == nil && m.Analysis.Kind == report.KindAudio && format == FormatMatroska {
			m.File.MIME = "audio/webm"
		}
	default:
		return Medium{}, fmt.Errorf("analyze: %s: %w", path, ErrUnsupported)
	}
	if err != nil {
		return Medium{}, fmt.Errorf("analyze %s: %w", path, err)
	}

	err = m.Unchanged()
	if err != nil {
		return Medium{}, err
	}

	return m, nil
}

// Hash returns the SHA-256 of a file.
func Hash(path string) (string, error) {
	sum, _, _, err := hashAndHead(filepath.Clean(path))

	return sum, err
}

// hashAndHead returns the SHA-256 of a file, its first bytes and its state
// when it was opened, in one read.
func hashAndHead(path string) (sum string, head []byte, stat os.FileInfo, err error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return "", nil, nil, fmt.Errorf("analyze: %w", err)
	}
	defer func() { _ = f.Close() }()
	if stat, err = f.Stat(); err != nil {
		return "", nil, nil, fmt.Errorf("analyze: %w", err)
	}
	h := sha256.New()
	head = make([]byte, sniffSize)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", nil, nil, fmt.Errorf("analyze: %w", err)
	}
	head = head[:n]
	h.Write(head)
	if _, err := io.Copy(h, f); err != nil {
		return "", nil, nil, fmt.Errorf("analyze: %w", err)
	}

	return hex.EncodeToString(h.Sum(nil)), head, stat, nil
}
