package analyze_test

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

// noise is an opaque image with many colors.
func noise(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.NRGBA{uint8(x * 7 & 0xff), uint8(y * 13 & 0xff), uint8(x * y & 0xff), 255})
		}
	}

	return img
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

func encodeJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

func encodeGIF(t *testing.T, frames int) []byte {
	t.Helper()
	all := &gif.GIF{}
	for i := range frames {
		p := image.NewPaletted(image.Rect(0, 0, 4, 4), palette.Plan9)
		p.SetColorIndex(i%4, 0, uint8(i))
		all.Image = append(all.Image, p)
		all.Delay = append(all.Delay, 10)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, all); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

// tiff builds EXIF data with an orientation and, if gps is set, a GPS IFD with a latitude.
func tiff(order binary.ByteOrder, orientation uint16, gps bool) []byte {
	var b bytes.Buffer
	mark := "II"
	if order == binary.BigEndian {
		mark = "MM"
	}
	b.WriteString(mark)
	_ = binary.Write(&b, order, uint16(42))
	_ = binary.Write(&b, order, uint32(8))
	entries := uint16(1)
	if gps {
		entries = 2
	}
	_ = binary.Write(&b, order, entries)
	_ = binary.Write(&b, order, []uint16{0x0112, 3})
	_ = binary.Write(&b, order, uint32(1))
	_ = binary.Write(&b, order, []uint16{orientation, 0})
	if gps {
		gpsOffset := uint32(8 + 2 + 2*12 + 4)
		_ = binary.Write(&b, order, []uint16{0x8825, 4})
		_ = binary.Write(&b, order, uint32(1))
		_ = binary.Write(&b, order, gpsOffset)
	}
	_ = binary.Write(&b, order, uint32(0))
	if gps {
		_ = binary.Write(&b, order, uint16(1))
		_ = binary.Write(&b, order, []uint16{0x0002, 5})
		_ = binary.Write(&b, order, uint32(3))
		_ = binary.Write(&b, order, uint32(0))
	}

	return b.Bytes()
}

// icc builds a minimal profile with a description tag of type desc or mluc.
func icc(kind, description string) []byte {
	var tag bytes.Buffer
	switch kind {
	case "desc":
		tag.WriteString("desc\x00\x00\x00\x00")
		_ = binary.Write(&tag, binary.BigEndian, u32(len(description)+1))
		tag.WriteString(description + "\x00")
	case "mluc":
		units := make([]uint16, 0, len(description))
		for _, r := range description {
			units = append(units, uint16(r&0xffff))
		}
		tag.WriteString("mluc\x00\x00\x00\x00")
		_ = binary.Write(&tag, binary.BigEndian, []uint32{1, 12})
		tag.WriteString("enUS")
		_ = binary.Write(&tag, binary.BigEndian, []uint32{u32(2 * len(units)), 28})
		_ = binary.Write(&tag, binary.BigEndian, units)
	}
	header := make([]byte, 128)
	var b bytes.Buffer
	b.Write(header)
	_ = binary.Write(&b, binary.BigEndian, uint32(1))
	b.WriteString("desc")
	_ = binary.Write(&b, binary.BigEndian, []uint32{128 + 4 + 12, u32(tag.Len())})
	b.Write(tag.Bytes())

	return b.Bytes()
}

// jpegWith inserts APP segments after the SOI marker.
func jpegWith(t *testing.T, img image.Image, segments ...[]byte) []byte {
	t.Helper()
	plain := encodeJPEG(t, img)
	out := append([]byte(nil), plain[:2]...)
	for _, s := range segments {
		out = append(out, s...)
	}

	return append(out, plain[2:]...)
}

func app(marker byte, body []byte) []byte {
	s := make([]byte, 4, 4+len(body))
	s[0], s[1] = 0xFF, marker
	binary.BigEndian.PutUint16(s[2:], uint16((len(body)+2)&0xffff))

	return append(s, body...)
}

// pngWith inserts chunks after IHDR.
func pngWith(t *testing.T, img image.Image, chunks ...[]byte) []byte {
	t.Helper()
	plain := encodePNG(t, img)
	const afterIHDR = 8 + 25
	out := append([]byte(nil), plain[:afterIHDR]...)
	for _, c := range chunks {
		out = append(out, c...)
	}

	return append(out, plain[afterIHDR:]...)
}

func chunk(kind string, body []byte) []byte {
	c := make([]byte, 8, 12+len(body))
	binary.BigEndian.PutUint32(c, u32(len(body)))
	copy(c[4:], kind)
	c = append(c, body...)

	return binary.BigEndian.AppendUint32(c, crc32.ChecksumIEEE(c[4:]))
}

func compressed(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

// riff builds a WebP container from chunks.
func riff(chunks ...[]byte) []byte {
	body := []byte("WEBP")
	for _, c := range chunks {
		body = append(body, c...)
	}
	out := []byte("RIFF\x00\x00\x00\x00")
	binary.LittleEndian.PutUint32(out[4:], u32(len(body)))

	return append(out, body...)
}

func riffChunk(kind string, body []byte) []byte {
	c := []byte(kind + "\x00\x00\x00\x00")
	binary.LittleEndian.PutUint32(c[4:], u32(len(body)))
	c = append(c, body...)
	if len(body)%2 == 1 {
		c = append(c, 0)
	}

	return c
}

// u32 converts a length for a test fixture; fixtures are far below 4 GiB.
func u32(n int) uint32 {
	if n < 0 || n > math.MaxUint32 {
		panic("fixture too large")
	}

	return uint32(n)
}
