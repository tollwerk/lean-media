package analyze_test

import (
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/analyze"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run/runtest"
)

func analyzer(t *testing.T, script *runtest.Script) *analyze.Analyzer {
	t.Helper()
	if script == nil {
		script = runtest.NewScript()
	}

	return &analyze.Analyzer{Runner: script, TempDir: t.TempDir()}
}

func TestSniffRecognizesEveryFormat(t *testing.T) {
	ftyp := func(brand string) []byte {
		b := []byte("\x00\x00\x00\x18ftyp" + brand + "\x00\x00\x00\x00iso2" + brand)
		return b
	}
	cases := map[string][]byte{
		analyze.FormatJPEG:     {0xFF, 0xD8, 0xFF, 0xE0},
		analyze.FormatPNG:      []byte("\x89PNG\r\n\x1a\n...."),
		analyze.FormatGIF:      []byte("GIF89a"),
		analyze.FormatWebP:     []byte("RIFF\x00\x00\x00\x00WEBPVP8 "),
		analyze.FormatWAV:      []byte("RIFF\x00\x00\x00\x00WAVEfmt "),
		analyze.FormatJXL:      {0xFF, 0x0A, 0x00},
		analyze.FormatAVIF:     ftyp("avif"),
		analyze.FormatMP4:      ftyp("isom"),
		analyze.FormatMatroska: {0x1A, 0x45, 0xDF, 0xA3},
		analyze.FormatOgg:      []byte("OggS\x00"),
		analyze.FormatMP3:      []byte("ID3\x04"),
		analyze.FormatSVG:      []byte("\xef\xbb\xbf<?xml version=\"1.0\"?>\n<!-- c -->\n<!DOCTYPE svg>\n<svg xmlns=\"http://www.w3.org/2000/svg\"/>"),
		"":                     []byte("<html><svg>"),
	}
	for want, head := range cases {
		if got := analyze.Sniff(head); got != want {
			t.Errorf("% x: got %q, want %q", head[:4], got, want)
		}
	}
	if got := analyze.Sniff([]byte("\x00\x00\x00\x0cJXL \r\n\x87\n")); got != analyze.FormatJXL {
		t.Errorf("JXL container: got %q", got)
	}
	if got := analyze.Sniff([]byte{0xFF, 0xFB, 0x90}); got != analyze.FormatMP3 {
		t.Errorf("MP3 frame: got %q", got)
	}
	if got := analyze.Sniff([]byte{0xFF, 0xF1, 0x50}); got != "" {
		t.Errorf("ADTS AAC: got %q", got)
	}
	if got := analyze.Sniff([]byte(`<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "x" [<!ENTITY ns "a>b">]><svg xmlns="http://www.w3.org/2000/svg"/>`)); got != analyze.FormatSVG {
		t.Errorf("internal subset: got %q", got)
	}
	if got := analyze.Sniff([]byte("<?xml unterminated")); got != "" {
		t.Errorf("open declaration: got %q", got)
	}
	if got := analyze.Sniff([]byte("\x00\x00\x00\x04ftypisom")); got != analyze.FormatMP4 {
		t.Errorf("short ftyp: got %q", got)
	}
}

func TestMIMENamesEachFormatAndFallsBack(t *testing.T) {
	if got := analyze.MIME(analyze.FormatAVIF); got != "image/avif" {
		t.Fatalf("got %q", got)
	}
	if got := analyze.MIME("unknown"); got != "application/octet-stream" {
		t.Fatalf("got %q", got)
	}
}

func TestAnalyseReadsAPhotoWithItsMetadata(t *testing.T) {
	exif := append([]byte("Exif\x00\x00"), tiff(binary.LittleEndian, 6, true)...)
	xmp := []byte("http://ns.adobe.com/xap/1.0/\x00<x:xmpmeta/>")
	profile := icc("desc", "Adobe RGB (1998)")
	iccHalf := len(profile) / 2
	data := jpegWith(t, noise(64, 48),
		app(0xE1, exif),
		app(0xE1, xmp),
		app(0xE2, append([]byte("ICC_PROFILE\x00\x01\x02"), profile[:iccHalf]...)),
		app(0xE2, append([]byte("ICC_PROFILE\x00\x02\x02"), profile[iccHalf:]...)),
	)
	m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "photo.jpg", data))
	if err != nil {
		t.Fatal(err)
	}
	a := m.Analysis
	if a.Kind != report.KindPhoto || a.Format != analyze.FormatJPEG || a.Width != 64 || a.Height != 48 {
		t.Fatalf("analysis = %+v", a)
	}
	if a.ICCProfile != "Adobe RGB (1998)" || a.BitDepth != 8 || a.ColorSpace != "rgb" || a.Colors != ">256" {
		t.Fatalf("analysis = %+v", a)
	}
	if *a.Metadata != (report.Metadata{EXIF: true, XMP: true, GPS: true, Orientation: 6}) {
		t.Fatalf("metadata = %+v", *a.Metadata)
	}
	if *a.Transparency || a.Frames != 1 {
		t.Fatalf("analysis = %+v", a)
	}
	if m.File.MIME != "image/jpeg" || m.File.Name != "photo.jpg" || m.File.Bytes != int64(len(data)) || len(m.SHA256) != 64 {
		t.Fatalf("file = %+v, sha256 %q", m.File, m.SHA256)
	}
}

func TestAnalyseReadsBigEndianEXIFWithoutLocation(t *testing.T) {
	exif := append([]byte("Exif\x00\x00"), tiff(binary.BigEndian, 3, false)...)
	gray := image.NewGray(image.Rect(0, 0, 8, 8))
	m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "gray.jpg", jpegWith(t, gray, app(0xE1, exif))))
	if err != nil {
		t.Fatal(err)
	}
	if *m.Analysis.Metadata != (report.Metadata{EXIF: true, Orientation: 3}) || m.Analysis.ColorSpace != "gray" {
		t.Fatalf("analysis = %+v, metadata %+v", m.Analysis, *m.Analysis.Metadata)
	}
}

func TestAnalyseTellsGraphicsByColorsAndTransparency(t *testing.T) {
	transparent := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for x := range 4 {
		transparent.Set(x, 0, color.NRGBA{255, 0, 0, 255})
	}
	fewColors := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for y := range 4 {
		for x := range 4 {
			fewColors.Set(x, y, color.NRGBA{uint8(x * 60 & 0xff), 0, 0, 255})
		}
	}
	manyAndTransparent := noise(32, 32)
	manyAndTransparent.Set(0, 0, color.NRGBA{})
	wide := image.NewRGBA64(image.Rect(0, 0, 2, 2))
	cases := []struct {
		img         image.Image
		colors      string
		transparent bool
		depth       int
	}{
		{transparent, "2", true, 8},
		{fewColors, "4", false, 8},
		{manyAndTransparent, ">256", true, 8},
		{wide, "1", true, 16},
	}
	for _, c := range cases {
		m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "g.png", encodePNG(t, c.img)))
		if err != nil {
			t.Fatal(err)
		}
		a := m.Analysis
		if a.Kind != report.KindGraphic || a.Colors != c.colors || *a.Transparency != c.transparent || a.BitDepth != c.depth {
			t.Fatalf("got kind %s, colors %s, transparency %v, depth %d", a.Kind, a.Colors, *a.Transparency, a.BitDepth)
		}
	}
}

func TestAnalyseReadsPNGMetadata(t *testing.T) {
	profile := icc("mluc", "Display P3")
	iccp := append([]byte("p3\x00\x00"), compressed(t, profile)...)
	data := pngWith(t, noise(20, 20),
		chunk("eXIf", tiff(binary.LittleEndian, 1, false)),
		chunk("iTXt", []byte("XML:com.adobe.xmp\x00\x00\x00\x00\x00<x/>")),
		chunk("iCCP", iccp),
	)
	m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "meta.png", data))
	if err != nil {
		t.Fatal(err)
	}
	a := m.Analysis
	if a.ICCProfile != "Display P3" || *a.Metadata != (report.Metadata{EXIF: true, XMP: true, Orientation: 1}) || a.Kind != report.KindPhoto {
		t.Fatalf("analysis = %+v, metadata %+v", a, *a.Metadata)
	}
}

func TestAnalyseIgnoresBrokenMetadata(t *testing.T) {
	broken := [][]byte{
		chunk("iCCP", []byte("no-nul")),
		chunk("iCCP", []byte("p\x00\x00not-zlib")),
		chunk("eXIf", []byte("XX")),
		chunk("eXIf", []byte("II*\x00\xff\xff\x00\x00")),
	}
	for _, c := range broken {
		m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "b.png", pngWith(t, noise(4, 4), c)))
		if err != nil {
			t.Fatal(err)
		}
		if m.Analysis.ICCProfile != "" || m.Analysis.Metadata.Orientation != 0 {
			t.Fatalf("analysis = %+v", m.Analysis)
		}
	}
	for _, profile := range [][]byte{icc("none", ""), icc("desc", "")[:140], make([]byte, 10)} {
		data := pngWith(t, noise(4, 4), chunk("iCCP", append([]byte("p\x00\x00"), compressed(t, profile)...)))
		m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "p.png", data))
		if err != nil {
			t.Fatal(err)
		}
		if m.Analysis.ICCProfile != "" {
			t.Fatalf("profile = %q", m.Analysis.ICCProfile)
		}
	}
	truncatedSegment := append([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0xFF, 0xFF}, make([]byte, 10)...)
	if _, err := analyzer(t, nil).Analyze(context.Background(), write(t, "t.jpg", truncatedSegment)); err == nil {
		t.Fatal("a JPEG without image data must fail")
	}
}

func TestAnalyseCountsTheFramesOfAnAnimation(t *testing.T) {
	m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "a.gif", encodeGIF(t, 3)))
	if err != nil {
		t.Fatal(err)
	}
	if m.Analysis.Kind != report.KindAnimation || m.Analysis.Frames != 3 || m.Analysis.Width != 4 {
		t.Fatalf("analysis = %+v", m.Analysis)
	}
	m, err = analyzer(t, nil).Analyze(context.Background(), write(t, "s.gif", encodeGIF(t, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if m.Analysis.Kind != report.KindGraphic {
		t.Fatalf("single frame: kind %s", m.Analysis.Kind)
	}
}

func TestAnalyseDecodesWebPWithTheToolAndReadsItsChunks(t *testing.T) {
	png := encodePNG(t, noise(10, 6))
	script := runtest.NewScript().On("dwebp", func(args []string) (run.Result, error) {
		return run.Result{}, os.WriteFile(args[2], png, 0o600)
	})
	data := riff(
		riffChunk("VP8X", make([]byte, 10)),
		riffChunk("ICCP", icc("desc", "sRGB IEC61966-2.1")),
		riffChunk("EXIF", append([]byte("Exif\x00\x00"), tiff(binary.LittleEndian, 8, false)...)),
		riffChunk("XMP ", []byte("<x/>")),
	)
	m, err := analyzer(t, script).Analyze(context.Background(), write(t, "i.webp", data))
	if err != nil {
		t.Fatal(err)
	}
	a := m.Analysis
	if a.Width != 10 || a.Height != 6 || a.ICCProfile != "sRGB IEC61966-2.1" || *a.Metadata != (report.Metadata{EXIF: true, XMP: true, Orientation: 8}) {
		t.Fatalf("analysis = %+v, metadata %+v", a, *a.Metadata)
	}
}

func TestAnalyseReportsAFailingDecoder(t *testing.T) {
	script := runtest.NewScript().On("avifdec", runtest.Fail(1, "broken file"))
	_, err := analyzer(t, script).Analyze(context.Background(), write(t, "i.avif", avifFile(4, 3)))
	var toolErr *run.ToolError
	if !errors.As(err, &toolErr) {
		t.Fatalf("got %v", err)
	}
	quiet := runtest.NewScript().On("djxl", runtest.Print(""))
	if _, err := analyzer(t, quiet).Analyze(context.Background(), write(t, "i.jxl", []byte{0xFF, 0x0A, 0xFA, 0x00})); err == nil {
		t.Fatal("a decoder without output must fail")
	}
}

func TestAnalyseEnforcesTheLimits(t *testing.T) {
	path := write(t, "big.png", encodePNG(t, noise(20, 20)))
	a := analyzer(t, nil)
	a.MaxPixels = 399
	if _, err := a.Analyze(context.Background(), path); !errors.Is(err, analyze.ErrTooLarge) {
		t.Fatalf("pixels: got %v", err)
	}
	a = analyzer(t, nil)
	a.MaxBytes = 10
	if _, err := a.Analyze(context.Background(), path); !errors.Is(err, analyze.ErrTooLarge) {
		t.Fatalf("bytes: got %v", err)
	}
}

func TestAnalyseRefusesMediaAboveTheDuration(t *testing.T) {
	a := analyzer(t, runtest.NewScript().On("ffprobe", runtest.Print(probeVideo)))
	a.MaxDuration = 12
	if _, err := a.Analyze(context.Background(), write(t, "v.mkv", []byte{0x1A, 0x45, 0xDF, 0xA3})); !errors.Is(err, analyze.ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestHashMatchesTheAnalysis(t *testing.T) {
	path := write(t, "x.png", encodePNG(t, noise(3, 3)))
	m, err := analyzer(t, nil).Analyze(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sum, err := analyze.HashFile(f)
	if err != nil || sum != m.SHA256 {
		t.Fatalf("hash %s, %v; analysis %s", sum, err, m.SHA256)
	}
}

func TestAnalyseRejectsWhatItCannotRead(t *testing.T) {
	a := analyzer(t, nil)
	if _, err := a.Analyze(context.Background(), write(t, "x.txt", []byte("plain text"))); !errors.Is(err, analyze.ErrUnsupported) {
		t.Fatalf("text: got %v", err)
	}
	if _, err := a.Analyze(context.Background(), t.TempDir()); !errors.Is(err, analyze.ErrNotRegular) {
		t.Fatalf("a folder: got %v", err)
	}
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	// a named pipe without writer once blocked the call for good
	if _, err := a.Analyze(context.Background(), pipe); !errors.Is(err, analyze.ErrNotRegular) {
		t.Fatalf("a named pipe: got %v", err)
	}
	if _, err := a.Analyze(context.Background(), "/no/such/file"); err == nil {
		t.Fatal("a missing file must fail")
	}
	if _, err := a.Analyze(context.Background(), write(t, "x.png", []byte("\x89PNG\r\n\x1a\nbroken"))); err == nil {
		t.Fatal("a broken PNG must fail")
	}
	if _, err := a.Analyze(context.Background(), write(t, "x.gif", []byte("GIF89a"))); err == nil {
		t.Fatal("a broken GIF must fail")
	}
}

func TestAnalyseReadsSVG(t *testing.T) {
	cases := []struct {
		svg      string
		viewBox  string
		w, h     int
		animated bool
	}{
		{`<svg xmlns="http://www.w3.org/2000/svg" width="120px" height="80" viewBox="0  0 120 80"><rect/></svg>`, "0 0 120 80", 120, 80, false},
		{`<svg xmlns="http://www.w3.org/2000/svg" width="10em"><circle><animate attributeName="r"/></circle></svg>`, "", 0, 0, true},
		{`<svg xmlns="http://www.w3.org/2000/svg"><style>@keyframes a {}</style></svg>`, "", 0, 0, true},
		{"<?xml version=\"1.0\" encoding=\"iso-8859-1\"?>\n<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"12\" height=\"8\"><title>Gr\xfc\xdfe</title></svg>", "", 12, 8, false},
		{"<?xml version=\"1.0\" encoding=\"US-ASCII\"?><svg xmlns=\"http://www.w3.org/2000/svg\" width=\"3\"/>", "", 3, 0, false},
		{`<svg xmlns="http://www.w3.org/2000/svg" width="1e300" height="nan"/>`, "", 0, 0, false},
		{`<svg xmlns="http://www.w3.org/2000/svg" width="inf" height="2147483648"/>`, "", 0, 0, false},
	}
	for _, c := range cases {
		m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "v.svg", []byte(c.svg)))
		if err != nil {
			t.Fatal(err)
		}
		a := m.Analysis
		if a.Kind != report.KindVector || a.ViewBox != c.viewBox || a.Width != c.w || a.Height != c.h || *a.Animated != c.animated {
			t.Fatalf("analysis = %+v", a)
		}
	}
	if _, err := analyzer(t, nil).Analyze(context.Background(), write(t, "v.svg", []byte(`<svg `))); err == nil {
		t.Fatal("broken SVG must fail")
	}
}

const probeVideo = `{"format":{"format_name":"mov,mp4,m4a,3gp,3g2,mj2","duration":"12.5","bit_rate":"1200000"},
"streams":[{"codec_type":"video","codec_name":"h264","width":1280,"height":720,"avg_frame_rate":"30000/1001","disposition":{"attached_pic":0}},
{"codec_type":"audio","codec_name":"aac","sample_rate":"48000","channels":2},{"codec_type":"data","codec_name":"bin_data"}]}`

const probeAudio = `{"format":{"format_name":"mov,mp4,m4a,3gp,3g2,mj2","duration":"3.0","bit_rate":"128000"},
"streams":[{"codec_type":"audio","codec_name":"aac","sample_rate":"44100","channels":1},
{"codec_type":"video","codec_name":"mjpeg","width":300,"height":300,"avg_frame_rate":"0/0","disposition":{"attached_pic":1}}]}`

func mp4File(indexFirst bool) []byte {
	box := func(kind string, payload []byte) []byte {
		b := binary.BigEndian.AppendUint32(nil, u32(8+len(payload)))
		return append(append(b, kind...), payload...)
	}
	ftyp := box("ftyp", []byte("isom\x00\x00\x00\x00"))
	mdat := box("mdat", []byte("data"))
	moov := box("moov", nil)
	if indexFirst {
		return append(append(ftyp, moov...), mdat...)
	}

	return append(append(ftyp, mdat...), moov...)
}

func TestAnalyseReadsVideoAndAudioThroughFFprobe(t *testing.T) {
	video := runtest.NewScript().On("ffprobe", runtest.Print(probeVideo))
	m, err := analyzer(t, video).Analyze(context.Background(), write(t, "v.mp4", mp4File(false)))
	if err != nil {
		t.Fatal(err)
	}
	a := m.Analysis
	if a.Kind != report.KindVideo || a.Width != 1280 || a.Duration != 12.5 || a.BitRate != 1200000 || a.Index != "end" || len(a.Streams) != 2 {
		t.Fatalf("analysis = %+v", a)
	}
	if a.Streams[0].FrameRate != 29.97 || a.Streams[1].SampleRate != 48000 || a.Streams[1].Channels != 2 {
		t.Fatalf("streams = %+v", a.Streams)
	}
	if m.File.MIME != "video/mp4" {
		t.Fatalf("mime = %s", m.File.MIME)
	}

	audio := runtest.NewScript().On("ffprobe", runtest.Print(probeAudio))
	m, err = analyzer(t, audio).Analyze(context.Background(), write(t, "a.m4a", mp4File(true)))
	if err != nil {
		t.Fatal(err)
	}
	if m.Analysis.Kind != report.KindAudio || m.Analysis.Index != "front" || m.File.MIME != "audio/mp4" || m.Analysis.Width != 0 {
		t.Fatalf("analysis = %+v, mime %s", m.Analysis, m.File.MIME)
	}

	webm := runtest.NewScript().On("ffprobe", runtest.Print(strings.Replace(probeAudio, "mov,mp4,m4a,3gp,3g2,mj2", "matroska,webm", 1)))
	m, err = analyzer(t, webm).Analyze(context.Background(), write(t, "a.webm", []byte{0x1A, 0x45, 0xDF, 0xA3, 0}))
	if err != nil {
		t.Fatal(err)
	}
	if m.File.MIME != "audio/webm" || m.Analysis.Index != "" {
		t.Fatalf("mime %s, index %q", m.File.MIME, m.Analysis.Index)
	}
}

func TestAnalyseReportsProbeFailures(t *testing.T) {
	cases := []*runtest.Script{
		runtest.NewScript().On("ffprobe", runtest.Fail(1, "Invalid data")),
		runtest.NewScript().On("ffprobe", runtest.Print("not json")),
	}
	for _, script := range cases {
		if _, err := analyzer(t, script).Analyze(context.Background(), write(t, "a.ogg", []byte("OggS\x00"))); err == nil {
			t.Fatal("expected an error")
		}
	}
	broken := runtest.NewScript().On("ffprobe", runtest.Print(probeVideo))
	if _, err := analyzer(t, broken).Analyze(context.Background(), write(t, "b.mp4", []byte("\x00\x00\x00\x10ftypisom\x00\x00\x00\x00\x00\x00\x00\xffmdat"))); err == nil {
		t.Fatal("a broken MP4 must fail")
	}
}

func TestFrameRatesAreRead(t *testing.T) {
	for value, want := range map[string]float64{"25": 25, "25/1": 25, "0/0": 0, "x": 0, "1/y": 0} {
		probe := strings.Replace(probeVideo, "30000/1001", value, 1)
		script := runtest.NewScript().On("ffprobe", runtest.Print(probe))
		m, err := analyzer(t, script).Analyze(context.Background(), write(t, "v.mkv", []byte{0x1A, 0x45, 0xDF, 0xA3}))
		if err != nil {
			t.Fatal(err)
		}
		if got := m.Analysis.Streams[0].FrameRate; got != want {
			t.Fatalf("%s: got %v", value, got)
		}
	}
}

// avifFile is the header of an AVIF image with one ispe box in its meta box.
func avifFile(width, height uint32) []byte {
	box := func(kind string, payload []byte) []byte {
		return append(append(binary.BigEndian.AppendUint32(nil, u32(8+len(payload))), kind...), payload...)
	}
	ispe := box("ispe", binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(make([]byte, 4), width), height))
	tile := box("ispe", binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(make([]byte, 4), 1), 1))

	return append(box("ftyp", []byte("avif\x00\x00\x00\x00mif1avif")), box("meta", append(append(make([]byte, 4), tile...), ispe...))...)
}

func TestHeaderSizesKeepThePixelLimitBeforeDecoding(t *testing.T) {
	vp8 := riff(riffChunk("VP8 ", []byte{0, 0, 0, 0x9d, 0x01, 0x2a, 100, 0, 50, 0}))
	vp8l := riff(riffChunk("VP8L", []byte{0x2f, 99, 0x40, 0x0c, 0}))
	bigVP8X := riff(riffChunk("VP8X", []byte{0, 0, 0, 0, 0xff, 0xff, 0, 0xff, 0xff, 0}))
	jxlSmall := []byte{0xFF, 0x0A, 0x7F, 0x00}       // 256×256, ratio 1:1
	jxlRatio := []byte{0xFF, 0x0A, 0x18, 0x53, 0x00} // height 100, ratio 16:9
	container := append([]byte("\x00\x00\x00\x0cJXL \r\n\x87\n"), append(binary.BigEndian.AppendUint32(nil, 12), append([]byte("jxlc"), jxlSmall...)...)...)
	partial := append([]byte("\x00\x00\x00\x0cJXL \r\n\x87\n"), append(binary.BigEndian.AppendUint32(nil, 16), append([]byte("jxlp\x00\x00\x00\x00"), jxlSmall...)...)...)
	cases := []struct {
		name   string
		data   []byte
		pixels int64
		ok     bool
	}{
		{"x.webp", vp8, 5000, true},
		{"x.webp", vp8, 4999, false},
		{"x.webp", vp8l, 100 * 50, true},
		{"x.webp", bigVP8X, 1 << 30, false},
		{"x.webp", riff(riffChunk("VP8 ", make([]byte, 10))), 1 << 30, false},
		{"x.webp", riff(riffChunk("VP8L", make([]byte, 10))), 1 << 30, false},
		{"x.webp", riff(riffChunk("ALPH", make([]byte, 10))), 1 << 30, false},
		{"x.webp", riff(), 1 << 30, false},
		{"x.avif", avifFile(4000, 3000), 12_000_000, true},
		{"x.avif", avifFile(4000, 3000), 11_999_999, false},
		{"x.jxl", jxlSmall, 256 * 256, true},
		{"x.jxl", jxlSmall, 256*256 - 1, false},
		{"x.jxl", jxlRatio, 177 * 100, true},
		{"x.jxl", jxlRatio, 177*100 - 1, false},
		{"x.jxl", []byte{0xFF, 0x0A, 0x00}, 1 << 30, false},
		{"x.jxl", container, 256 * 256, true},
		{"x.jxl", partial, 256 * 256, true},
		{"x.jxl", append([]byte("\x00\x00\x00\x0cJXL \r\n\x87\n"), make([]byte, 8)...), 1 << 30, false},
	}
	for i, c := range cases {
		png := encodePNG(t, noise(2, 2))
		script := runtest.NewScript()
		for _, tool := range []string{"dwebp", "avifdec", "djxl"} {
			script.On(tool, func(args []string) (run.Result, error) {
				return run.Result{}, os.WriteFile(args[len(args)-1], png, 0o600)
			})
		}
		a := analyzer(t, script)
		a.MaxPixels = c.pixels
		_, err := a.Analyze(context.Background(), write(t, c.name, c.data))
		if (err == nil) != c.ok {
			t.Errorf("case %d (%s): got %v", i, c.name, err)
		}
	}
}

func TestJPEGIsAlwaysAPhoto(t *testing.T) {
	gray := image.NewGray(image.Rect(0, 0, 40, 40))
	for x := range 40 {
		gray.SetGray(x, x, color.Gray{Y: uint8(x * 6 & 0xff)})
	}
	m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "bw.jpg", encodeJPEG(t, gray)))
	if err != nil {
		t.Fatal(err)
	}
	if m.Analysis.Kind != report.KindPhoto || m.Analysis.Colors == ">256" {
		t.Fatalf("analysis = %+v", m.Analysis)
	}
}

func TestMetadataStaysUnknownForGIF(t *testing.T) {
	m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "s.gif", encodeGIF(t, 1)))
	if err != nil || m.Analysis.Metadata != nil {
		t.Fatalf("metadata = %+v, %v", m.Analysis.Metadata, err)
	}
}

func TestOrientationOutsideTheRangeIsDropped(t *testing.T) {
	exif := append([]byte("Exif\x00\x00"), tiff(binary.LittleEndian, 9, false)...)
	m, err := analyzer(t, nil).Analyze(context.Background(), write(t, "o.jpg", jpegWith(t, noise(8, 8), app(0xE1, exif))))
	if err != nil || m.Analysis.Metadata.Orientation != 0 {
		t.Fatalf("metadata = %+v, %v", m.Analysis.Metadata, err)
	}
}

func TestBrokenGIFStructuresFail(t *testing.T) {
	good := encodeGIF(t, 2)
	cases := [][]byte{
		good[:10],
		append(append([]byte(nil), good[:len(good)-1]...), 0x99),
		append(append([]byte(nil), good[:13+768]...), 0x2C, 0, 0),
	}
	for i, data := range cases {
		if _, err := analyzer(t, nil).Analyze(context.Background(), write(t, "b.gif", data)); err == nil {
			t.Errorf("case %d: expected an error", i)
		}
	}
}

func TestUnchangedNoticesAReplacedFile(t *testing.T) {
	path := write(t, "x.png", encodePNG(t, noise(3, 3)))
	m, err := analyzer(t, nil).Analyze(context.Background(), path)
	if err != nil || m.Unchanged() != nil {
		t.Fatalf("fresh: %v, %v", err, m.Unchanged())
	}
	if err := os.WriteFile(path, encodePNG(t, noise(4, 4)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Unchanged(); !errors.Is(err, analyze.ErrChanged) {
		t.Fatalf("replaced: got %v", err)
	}
	var unknown analyze.Medium
	if unknown.Unchanged() != nil {
		t.Fatal("a medium without state counts as unchanged")
	}
}
