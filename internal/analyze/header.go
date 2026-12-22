package analyze

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// errNoSize reports a header without readable dimensions.
var errNoSize = errors.New("no image size in the header")

// headerSize reads width and height of a WebP, AVIF or JPEG XL file from its
// header, so the pixel limit holds before an external decoder runs.
func headerSize(format string, data []byte) (width, height int, err error) {
	switch format {
	case FormatWebP:
		width, height = webpSize(data)
	case FormatAVIF:
		width, height = avifSize(data)
	case FormatJXL:
		width, height = jxlSize(data)
	}
	if width <= 0 || height <= 0 {
		return 0, 0, fmt.Errorf("%s: %w", format, errNoSize)
	}

	return width, height, nil
}

func webpSize(data []byte) (width, height int) {
	if len(data) < 30 && (len(data) < 25 || string(data[12:16]) != "VP8L") {
		return 0, 0
	}
	switch string(data[12:16]) {
	case "VP8X":
		return 1 + int(uint32(data[24])|uint32(data[25])<<8|uint32(data[26])<<16),
			1 + int(uint32(data[27])|uint32(data[28])<<8|uint32(data[29])<<16)
	case "VP8 ":
		if !bytes.Equal(data[23:26], []byte{0x9d, 0x01, 0x2a}) {
			return 0, 0
		}

		return int(binary.LittleEndian.Uint16(data[26:]) & 0x3fff), int(binary.LittleEndian.Uint16(data[28:]) & 0x3fff)
	case "VP8L":
		if data[20] != 0x2f {
			return 0, 0
		}
		bits := binary.LittleEndian.Uint32(data[21:])

		return 1 + int(bits&0x3fff), 1 + int(bits>>14&0x3fff)
	}

	return 0, 0
}

// avifSize returns the largest image spatial extent (ispe) in the meta box.
func avifSize(data []byte) (width, height int) {
	meta := findBox(data, "meta")
	for i := 0; ; i++ {
		at := bytes.Index(meta[i:], []byte("ispe"))
		if at < 0 || i+at+16 > len(meta) {
			return width, height
		}
		i += at
		w := int(binary.BigEndian.Uint32(meta[i+8:]))
		h := int(binary.BigEndian.Uint32(meta[i+12:]))
		if w*h > width*height {
			width, height = w, h
		}
	}
}

// findBox returns the content of the first top-level box of the given type.
func findBox(data []byte, kind string) []byte {
	for pos := 0; pos+8 <= len(data); {
		size := int(binary.BigEndian.Uint32(data[pos:]))
		if size < 8 || pos+size > len(data) {
			return nil
		}
		if string(data[pos+4:pos+8]) == kind {
			return data[pos+8 : pos+size]
		}
		pos += size
	}

	return nil
}

// jxlRatios are the aspect ratios of the JPEG XL size header, index 1 to 7.
var jxlRatios = [8][2]int{{}, {1, 1}, {12, 10}, {4, 3}, {3, 2}, {16, 9}, {5, 4}, {2, 1}}

// jxlSize reads the size header of a JPEG XL codestream, bare or in a container.
func jxlSize(data []byte) (width, height int) {
	code := data
	if !bytes.HasPrefix(code, []byte{0xFF, 0x0A}) {
		code = findBox(data, "jxlc")
		if code == nil {
			if part := findBox(data, "jxlp"); len(part) > 4 {
				code = part[4:]
			}
		}
		if !bytes.HasPrefix(code, []byte{0xFF, 0x0A}) {
			return 0, 0
		}
	}
	r := bitReader{data: code[2:]}
	small := r.bits(1) == 1
	dimension := func() int {
		if small {
			return (r.bits(5) + 1) * 8
		}

		return r.bits([4]int{9, 13, 18, 30}[r.bits(2)]) + 1
	}
	height = dimension()
	ratio := r.bits(3)
	if ratio == 0 {
		width = dimension()
	} else {
		width = height * jxlRatios[ratio][0] / jxlRatios[ratio][1]
	}
	if r.short {
		return 0, 0
	}

	return width, height
}

// bitReader reads bits starting with the least significant bit of each byte.
type bitReader struct {
	data  []byte
	pos   int
	short bool
}

func (r *bitReader) bits(n int) int {
	v := 0
	for i := range n {
		if r.pos/8 >= len(r.data) {
			r.short = true
			return 0
		}
		v |= int(r.data[r.pos/8]>>(r.pos%8)&1) << i
		r.pos++
	}

	return v
}

// gifFrames counts the images of a GIF from its block structure, without
// decoding them.
func gifFrames(data []byte) (int, error) {
	const header, screen = 6, 7
	if len(data) < header+screen {
		return 0, errors.New("gif: too short")
	}
	pos := header + screen
	if flags := data[header+4]; flags&0x80 != 0 {
		pos += 3 << (flags&7 + 1)
	}
	frames := 0
	for pos < len(data) {
		switch data[pos] {
		case 0x21: // extension: label, then sub-blocks
			pos = skipSubBlocks(data, pos+2)
		case 0x2C: // image: descriptor, optional color table, LZW size, sub-blocks
			if pos+10 > len(data) {
				return 0, errors.New("gif: truncated image descriptor")
			}
			flags := data[pos+9]
			pos += 10
			if flags&0x80 != 0 {
				pos += 3 << (flags&7 + 1)
			}
			pos = skipSubBlocks(data, pos+1)
			frames++
		case 0x3B:
			return frames, nil
		default:
			return 0, fmt.Errorf("gif: unknown block 0x%02x", data[pos])
		}
	}

	return frames, nil
}

func skipSubBlocks(data []byte, pos int) int {
	for pos < len(data) {
		n := int(data[pos])
		pos++
		if n == 0 {
			return pos
		}
		pos += n
	}

	return pos
}
