package analyze

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"syscall"

	"github.com/tollwerk/lean-media/internal/report"
	"github.com/tollwerk/lean-media/internal/run"
	"github.com/tollwerk/lean-media/internal/work"
)

// ErrUnsupported reports a file of a format lean-media does not handle.
var ErrUnsupported = errors.New("unsupported format")

// ErrChanged reports a file that changed after its analysis.
var ErrChanged = errors.New("file changed during processing")

// ErrNotRegular reports a directory, device, pipe or socket in place of a file.
var ErrNotRegular = errors.New("not a regular file")

// DefaultMaxImageBytes bounds images and vector graphics, which lean-media
// reads into memory as a whole; the general limit is meant for video.
const DefaultMaxImageBytes = 256 << 20

// Analyzer finds the properties of media files.
type Analyzer struct {
	Runner run.Runner
	// Open opens a file for reading; nil means OpenFile.
	Open func(path string) (*os.File, error)
	// TempDir holds the working directories; empty means os.TempDir().
	TempDir string
	// MaxPixels limits the size of images; zero means no limit.
	MaxPixels int64
	// MaxBytes limits the size of files; zero means no limit.
	MaxBytes int64
	// MaxImageBytes limits the size of images and vector graphics; zero means DefaultMaxImageBytes.
	MaxImageBytes int64
	// MaxDuration limits the length of video and audio in seconds; zero means no limit.
	MaxDuration float64
}

// Medium is an analyzed file. It holds the file open until Close.
type Medium struct {
	// Stat describes the file as it was opened; nil when unknown.
	Stat os.FileInfo
	file *os.File
	dir  *work.Dir
	// Path is the absolute path of the input.
	Path string
	// Source is the private copy of an image or vector graphic, which the
	// tools read in place of the input; empty for video and audio.
	Source   string
	SHA256   string
	File     report.File
	Analysis report.Analysis
}

// OpenFile opens a file for reading without waiting for a writer when it is
// a named pipe.
func OpenFile(path string) (*os.File, error) {
	return os.OpenFile(filepath.Clean(path), os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// Input returns the file the tools read: the private copy if there is one,
// else the input itself.
func (m *Medium) Input() string {
	if m.Source != "" {
		return m.Source
	}

	return m.Path
}

// Opened returns the opened input, or nil after Close.
func (m *Medium) Opened() *os.File {
	return m.file
}

// Close releases the input and removes the private copy.
func (m *Medium) Close() error {
	var err error
	if m.file != nil {
		err = m.file.Close()
		m.file = nil
	}
	if m.dir != nil {
		if dirErr := m.dir.Close(); err == nil {
			err = dirErr
		}
		m.dir = nil
	}

	return err
}

// Unchanged reports ErrChanged when the path no longer names the file that
// was hashed, or that file was written to since: another file, size,
// modification time or change time. Renaming and writing both set the change
// time, which no caller can reset.
func (m *Medium) Unchanged() error {
	if m.Stat == nil {
		return nil
	}
	now, err := os.Stat(m.Path)
	if err == nil && !SameState(now, m.Stat) {
		err = ErrChanged
	}
	if m.file != nil && err == nil {
		if now, err = m.file.Stat(); err == nil && !SameState(now, m.Stat) {
			err = ErrChanged
		}
	}
	if err != nil {
		return fmt.Errorf("%w: %s", ErrChanged, m.Path)
	}

	return nil
}

// SameState is true for two states of the same file with the same size,
// modification time and change time.
func SameState(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && changeTime(a) == changeTime(b)
}

// Analyze reads the file at path and returns its properties. Images and
// vector graphics are copied while they are hashed, and only the copy is
// read afterwards; video and audio are read through the opened file where
// lean-media reads them itself. The caller closes the medium.
func (a *Analyzer) Analyze(ctx context.Context, path string) (m Medium, err error) {
	path, err = filepath.Abs(path)
	if err != nil {
		return Medium{}, fmt.Errorf("analyze: %w", err)
	}
	open := a.Open
	if open == nil {
		open = OpenFile
	}
	f, err := open(path)
	if err != nil {
		return Medium{}, fmt.Errorf("analyze: %w", err)
	}
	m = Medium{Path: path, file: f}
	defer func() {
		if err != nil {
			_ = m.Close()
			m = Medium{}
		}
	}()
	if m.Stat, err = Check(f, a.MaxBytes); err != nil {
		return m, fmt.Errorf("analyze %s: %w", path, err)
	}
	head := make([]byte, sniffSize)
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return m, fmt.Errorf("analyze: %w", err)
	}
	format := Sniff(head[:n])
	m.File = report.File{Name: filepath.Base(path), Bytes: m.Stat.Size(), MIME: MIME(format)}

	switch format {
	case FormatJPEG, FormatPNG, FormatGIF, FormatWebP, FormatAVIF, FormatJXL, FormatSVG:
		var data []byte
		if data, err = a.copyInput(&m, format); err != nil {
			return m, err
		}
		if format == FormatSVG {
			m.Analysis, err = vector(data)
		} else {
			m.Analysis, err = a.raster(ctx, m.Source, m.dir.Path, format, data)
		}
	case FormatMP4, FormatMatroska, FormatOgg, FormatMP3, FormatWAV:
		if m.SHA256, err = HashFile(f); err != nil {
			return m, err
		}
		m.Analysis, err = a.media(ctx, path, f, format)
		if err == nil && m.Analysis.Kind == report.KindAudio && format == FormatMP4 {
			m.File.MIME = "audio/mp4"
		}
		if err == nil && m.Analysis.Kind == report.KindAudio && format == FormatMatroska {
			m.File.MIME = "audio/webm"
		}
	default:
		return m, fmt.Errorf("analyze: %s: %w", path, ErrUnsupported)
	}
	if err != nil {
		return m, fmt.Errorf("analyze %s: %w", path, err)
	}

	err = m.Unchanged()

	return m, err
}

// copyInput reads an image or vector graphic into memory, hashes it and
// writes the private copy, under a fixed name no tool reads options from.
func (a *Analyzer) copyInput(m *Medium, format string) ([]byte, error) {
	limit := a.MaxImageBytes
	if limit <= 0 {
		limit = DefaultMaxImageBytes
	}
	if m.Stat.Size() > limit {
		return nil, fmt.Errorf("analyze: %w: %d bytes for an image", ErrTooLarge, m.Stat.Size())
	}
	// sized before the read, as a growing buffer takes up to twice the memory
	b := bytes.NewBuffer(make([]byte, 0, m.Stat.Size()+bytes.MinRead))
	if _, err := b.ReadFrom(io.NewSectionReader(m.file, 0, limit+1)); err != nil {
		return nil, fmt.Errorf("analyze: %w", err)
	}
	data := b.Bytes()
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("analyze: %w: more than %d bytes for an image", ErrTooLarge, limit)
	}
	var err error
	sum := sha256.Sum256(data)
	m.SHA256 = hex.EncodeToString(sum[:])
	if m.dir, err = work.New(a.TempDir, "lean-media-"); err != nil {
		return nil, err
	}
	m.Source = filepath.Join(m.dir.Path, "input."+format)
	if err := os.WriteFile(m.Source, data, 0o600); err != nil {
		return nil, fmt.Errorf("analyze: %w", err)
	}

	return data, nil
}

// Check returns the state of an opened file and refuses anything but a
// regular file within the size limit; zero means no limit.
func Check(f *os.File, maxBytes int64) (os.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, fmt.Errorf("%w: %d bytes", ErrTooLarge, info.Size())
	}

	return info, nil
}

// HashFile returns the SHA-256 of an opened file, read from its start.
func HashFile(f *os.File) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, math.MaxInt64)); err != nil {
		return "", fmt.Errorf("analyze: %w", err)
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}
