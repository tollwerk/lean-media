package analyze_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tollwerk/lean-media/internal/analyze"
	"github.com/tollwerk/lean-media/internal/report"
	"github.com/tollwerk/lean-media/internal/run"
	"github.com/tollwerk/lean-media/internal/run/runtest"
)

func TestAnalyseTakesARelativePath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "r.png"), encodePNG(t, noise(2, 2)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	m, err := analyzer(t, nil).Analyze(context.Background(), "r.png")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if m.Path != filepath.Join(dir, "r.png") {
		t.Fatalf("path %q is not absolute", m.Path)
	}
}

func TestToolsReadAPrivateCopyUnderAFixedName(t *testing.T) {
	png := encodePNG(t, noise(10, 6))
	var input string
	script := runtest.NewScript().On("dwebp", func(args []string) (run.Result, error) {
		input = args[0]
		return run.Result{}, os.WriteFile(args[2], png, 0o600)
	})
	data := riff(riffChunk("VP8X", []byte{0, 0, 0, 0, 9, 0, 0, 5, 0, 0}))
	// libvips once read the brackets as options and opened a.webp instead
	m, err := analyzer(t, script).Analyze(context.Background(), write(t, "a.webp[shrink=2]", data))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(input) != "input.webp" || m.Input() != input {
		t.Fatalf("decoder read %q, the medium names %q", input, m.Input())
	}
	if copied, readErr := os.ReadFile(filepath.Clean(input)); readErr != nil || !bytes.Equal(copied, data) {
		t.Fatalf("copy differs: %v", readErr)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(input); !os.IsNotExist(err) {
		t.Fatalf("copy left after Close: %v", err)
	}
}

func TestUnchangedSeesASwapAndASwapBack(t *testing.T) {
	analyzed := func(t *testing.T) (analyze.Medium, string) {
		t.Helper()
		path := write(t, "s.png", encodePNG(t, noise(2, 2)))
		m, err := analyzer(t, nil).Analyze(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Close() })
		time.Sleep(20 * time.Millisecond)

		return m, path
	}
	t.Run("renamed and back", func(t *testing.T) {
		m, path := analyzed(t)
		aside := path + ".aside"
		if err := os.Rename(path, aside); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(aside, path); err != nil {
			t.Fatal(err)
		}
		if err := m.Unchanged(); !errors.Is(err, analyze.ErrChanged) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("rewritten in place with the old time", func(t *testing.T) {
		m, path := analyzed(t)
		f, err := os.OpenFile(filepath.Clean(path), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		// same size, other content
		if _, err := f.WriteAt([]byte{0}, m.Stat.Size()-1); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		if err := os.Chtimes(path, m.Stat.ModTime(), m.Stat.ModTime()); err != nil {
			t.Fatal(err)
		}
		if err := m.Unchanged(); !errors.Is(err, analyze.ErrChanged) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("untouched", func(t *testing.T) {
		m, _ := analyzed(t)
		if err := m.Unchanged(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestManyGPSPointersTakeOneStep(t *testing.T) {
	// IFD0 with 65535 GPS pointers to one GPS IFD of 65535 entries
	const n = 65535
	var b bytes.Buffer
	b.WriteString("II*\x00\x08\x00\x00\x00")
	gpsAt := uint32(8 + 2 + n*12 + 4)
	_ = binary.Write(&b, binary.LittleEndian, uint16(n))
	for range n {
		_ = binary.Write(&b, binary.LittleEndian, []uint16{0x8825, 4})
		_ = binary.Write(&b, binary.LittleEndian, []uint32{1, gpsAt})
	}
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	_ = binary.Write(&b, binary.LittleEndian, uint16(n))
	for range n {
		_ = binary.Write(&b, binary.LittleEndian, []uint16{0x0001, 2})
		_ = binary.Write(&b, binary.LittleEndian, []uint32{2, 0})
	}
	start := time.Now()
	m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "gps.png", pngWith(t, noise(2, 2), chunk("eXIf", b.Bytes()))))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if took := time.Since(start); took > 2*time.Second || !m.Analysis.Metadata.EXIF || m.Analysis.Metadata.GPS {
		t.Fatalf("took %v, metadata %+v", took, *m.Analysis.Metadata)
	}
}

func TestFillBytesBeforeAMarkerKeepEXIFVisible(t *testing.T) {
	exif := append([]byte("Exif\x00\x00"), tiff(binary.LittleEndian, 6, true)...)
	for _, fill := range []int{1, 3} {
		data := jpegWith(t, noise(8, 8), append(bytes.Repeat([]byte{0xFF}, fill), app(0xE1, exif)...))
		m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "f.jpg", data))
		if err != nil {
			t.Fatal(err)
		}
		if md := *m.Analysis.Metadata; !md.EXIF || !md.GPS || md.Orientation != 6 {
			t.Fatalf("%d fill bytes: metadata %+v", fill, md)
		}
		_ = m.Close()
	}
}

func TestSniffRefusesHEIFAndKnowsQuickTimeWithoutFtyp(t *testing.T) {
	for _, brands := range []string{"heic\x00\x00\x00\x00mif1heic", "mif1\x00\x00\x00\x00mif1miaf", "crx \x00\x00\x00\x01crx isom"} {
		head := append([]byte("\x00\x00\x00\x18ftyp"), brands...)
		if got := analyze.Sniff(head); got != "" {
			t.Errorf("%q: got %q", brands, got)
		}
	}
	for _, kind := range []string{"moov", "mdat", "wide", "free"} {
		head := append([]byte{0, 0, 0, 8}, kind...)
		if got := analyze.Sniff(head); got != analyze.FormatMP4 {
			t.Errorf("%s: got %q", kind, got)
		}
	}
	if got := analyze.Sniff([]byte("\x00\x00\x00\x04moov")); got != "" {
		t.Errorf("box smaller than its header: got %q", got)
	}
}

func TestAnalyseReadsTheIndexBeforeBrokenTrailingBytes(t *testing.T) {
	script := runtest.NewScript().On("ffprobe", runtest.Print(`{"format":{"format_name":"mov,mp4"},"streams":[{"codec_type":"video","codec_name":"h264","width":4,"height":2}]}`))
	data := append(mp4File(false), 1, 2, 3)
	m, err := analyzer(t, script).Analyze(context.Background(), write(t, "t.mp4", data))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if m.Analysis.Index == "" || m.Analysis.Index == "none" {
		t.Fatalf("index %q", m.Analysis.Index)
	}
}

// decoding returns a script whose decoders write a small PNG.
func decoding(t *testing.T) *runtest.Script {
	t.Helper()
	png := encodePNG(t, noise(4, 3))
	script := runtest.NewScript()
	for _, tool := range []string{"dwebp", "avifdec", "djxl"} {
		script.On(tool, func(args []string) (run.Result, error) {
			return run.Result{}, os.WriteFile(args[len(args)-1], png, 0o600)
		})
	}

	return script
}

func isoBox(kind string, payload ...[]byte) []byte {
	body := bytes.Join(payload, nil)

	return append(append(binary.BigEndian.AppendUint32(nil, u32(8+len(body))), kind...), body...)
}

// jxlBits writes bits least significant first, as JPEG XL reads them.
type jxlBits struct {
	data []byte
	n    int
}

func (w *jxlBits) put(value, bits int) *jxlBits {
	for i := range bits {
		if w.n%8 == 0 {
			w.data = append(w.data, 0)
		}
		w.data[w.n/8] |= byte(value>>i&1) << (w.n % 8)
		w.n++
	}

	return w
}

func TestAnimationsOfEveryFormatAreRecognized(t *testing.T) {
	actl := chunk("acTL", []byte{0, 0, 0, 3, 0, 0, 0, 0})
	still := chunk("acTL", []byte{0, 0, 0, 1, 0, 0, 0, 0})
	frame := riffChunk("ANMF", make([]byte, 16))
	webp := riff(riffChunk("VP8X", []byte{0x12, 0, 0, 0, 9, 0, 0, 4, 0, 0}), frame, frame)
	stsz := isoBox("stsz", make([]byte, 8), binary.BigEndian.AppendUint32(nil, 3))
	moov := isoBox("moov", isoBox("trak", isoBox("mdia", isoBox("minf", isoBox("stbl", stsz)))))
	ispe := isoBox("ispe", make([]byte, 4), binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 4), 3))
	pixi := isoBox("pixi", make([]byte, 4), []byte{3, 10, 10, 10})
	sequence := bytes.Join([][]byte{isoBox("ftyp", []byte("avis\x00\x00\x00\x00avifavismsf1")), isoBox("meta", make([]byte, 4), ispe, pixi), moov}, nil)
	// JPEG XL: 64×64, extra fields, an animation of 100 ticks per second without loops, 12 bits
	jxl := (&jxlBits{}).put(1, 1).put(7, 5).put(1, 3).
		put(0, 1).put(1, 1).put(0, 3).put(0, 1).put(0, 1).put(1, 1).
		put(0, 2).put(0, 2).put(0, 2).put(0, 1).
		put(0, 1).put(2, 2).put(0, 8).data
	cases := []struct {
		name   string
		kind   string
		data   []byte
		frames int
		depth  int
	}{
		{"a.png", report.KindAnimation, pngWith(t, noise(4, 3), actl), 3, 8},
		{"s.png", report.KindGraphic, pngWith(t, noise(4, 3), still), 1, 8},
		{"a.webp", report.KindAnimation, webp, 2, 8},
		{"a.avif", report.KindAnimation, sequence, 3, 10},
		{"a.jxl", report.KindAnimation, append([]byte{0xFF, 0x0A}, jxl...), 0, 12},
	}
	for _, c := range cases {
		m, err := analyzer(t, decoding(t)).Analyze(context.Background(), write(t, c.name, c.data))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		a := m.Analysis
		if a.Kind != c.kind || a.Frames != c.frames || a.BitDepth != c.depth {
			t.Errorf("%s: kind %s, %d frames, %d bits", c.name, a.Kind, a.Frames, a.BitDepth)
		}
		_ = m.Close()
	}
	// dwebp cannot decode an animation; the header gives size and transparency
	m, err := analyzer(t, runtest.NewScript()).Analyze(context.Background(), write(t, "b.webp", webp))
	if err != nil || m.Analysis.Width != 10 || m.Analysis.Height != 5 || !*m.Analysis.Transparency {
		t.Fatalf("animated WebP: %+v, %v", m.Analysis, err)
	}
	_ = m.Close()
	limited := &analyze.Analyzer{Runner: runtest.NewScript(), TempDir: t.TempDir(), MaxPixels: 49}
	if _, err := limited.Analyze(context.Background(), write(t, "c.webp", webp)); !errors.Is(err, analyze.ErrTooLarge) {
		t.Fatalf("pixel limit of an animated WebP: %v", err)
	}
}

func TestBitDepthOfAVIFComesFromItsHeader(t *testing.T) {
	ispe := isoBox("ispe", make([]byte, 4), binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 4), 3))
	ftyp := isoBox("ftyp", []byte("avif\x00\x00\x00\x00mif1avif"))
	cases := map[int][]byte{
		10: isoBox("av1C", []byte{0x81, 0, 0x40, 0}),
		12: isoBox("av1C", []byte{0x81, 0, 0x60, 0}),
		8:  isoBox("av1C", []byte{0x81, 0, 0x00, 0}),
		0:  isoBox("free"),
	}
	for depth, property := range cases {
		data := append(slices.Clone(ftyp), isoBox("meta", make([]byte, 4), ispe, property)...)
		m, err := analyzer(t, decoding(t)).Analyze(context.Background(), write(t, "d.avif", data))
		if err != nil || m.Analysis.BitDepth != depth {
			t.Errorf("want %d: got %d, %v", depth, m.Analysis.BitDepth, err)
		}
		_ = m.Close()
	}
}

func TestJPEGXLBoxesOfSizeZeroAndLargeSize(t *testing.T) {
	code := []byte{0xFF, 0x0A, 0x7F, 0x00}
	signature := []byte("\x00\x00\x00\x0cJXL \r\n\x87\n")
	toEnd := append(append(slices.Clone(signature), 0, 0, 0, 0), append([]byte("jxlc"), code...)...)
	large := append(slices.Clone(signature), 0, 0, 0, 1)
	large = append(large, "jxlc"...)
	large = binary.BigEndian.AppendUint64(large, uint64(16+len(code)))
	large = append(large, code...)
	for name, data := range map[string][]byte{"to the end": toEnd, "large": large} {
		m, err := analyzer(t, decoding(t)).Analyze(context.Background(), write(t, "z.jxl", data))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		_ = m.Close()
	}
}

func TestOpenDecidesWhatIsRead(t *testing.T) {
	a := analyzer(t, nil)
	a.Open = func(string) (*os.File, error) { return nil, os.ErrPermission }
	if _, err := a.Analyze(context.Background(), write(t, "o.png", encodePNG(t, noise(2, 2)))); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("got %v", err)
	}
}

func TestAnimationIsFoundAnywhereInALargeGraphic(t *testing.T) {
	for _, before := range []int{0, 64<<10 - 60, 64<<10 - 5, 200 << 10} {
		for marker, want := range map[string]bool{"<ANIMATE/>": true, "<g/>": false} {
			data := `<?xml version="1.0" encoding="ISO-8859-1"?><!-- \xfc --><svg xmlns="http://www.w3.org/2000/svg" width="20" height="10">` +
				strings.Repeat(" ", before) + marker + "</svg>"
			path := filepath.Join(t.TempDir(), "a.svg")
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			a := &analyze.Analyzer{Runner: runtest.NewScript()}
			m, err := a.Analyze(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			_ = m.Close()
			if m.Analysis.Width != 20 || *m.Analysis.Animated != want {
				t.Errorf("%d bytes before %s: %+v", before, marker, m.Analysis)
			}
			a.MaxImageBytes = 100
			if _, err := a.Analyze(context.Background(), path); !errors.Is(err, analyze.ErrTooLarge) {
				t.Errorf("limit: %v", err)
			}
		}
	}
}
