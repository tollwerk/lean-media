package analyze

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/mp4"
)

// webpAnimated and webpAlpha are flags of the VP8X header of WebP.
const (
	webpAnimated = 0x02
	webpAlpha    = 0x10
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
		h := jxlHeader(data)
		width, height = h.width, h.height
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

// findBox returns the content of the first box of the given type in data,
// which holds a file or the content of a box; further types descend into it.
func findBox(data []byte, kinds ...string) []byte {
	// the boxes before a broken one still count
	boxes, _ := mp4.Boxes(bytes.NewReader(data), int64(len(data)))
	for _, b := range boxes {
		if b.Type != kinds[0] {
			continue
		}
		head := int64(8)
		if binary.BigEndian.Uint32(data[b.Offset:]) == 1 {
			head = 16
		}
		content := data[b.Offset+head : b.Offset+b.Size]
		if len(kinds) == 1 {
			return content
		}

		return findBox(content, kinds[1:]...)
	}

	return nil
}

// animation returns the animation flag and the number of frames of an
// image, from its header: acTL in PNG, the VP8X flag in WebP, a sequence in
// AVIF and the animation header in JPEG XL. GIF counts its frames when it is
// decoded. The number is 0 when only a decoder could count the frames.
func animation(format string, data []byte) (animated bool, frames int) {
	switch format {
	case FormatPNG:
		for pos := pngSignatureSize; pos+12 <= len(data); {
			length := int(binary.BigEndian.Uint32(data[pos:]))
			kind := string(data[pos+4 : pos+8])
			if kind == "IDAT" || length < 0 || pos+12+length > len(data) {
				break
			}
			if kind == "acTL" && length >= 8 {
				n := int(binary.BigEndian.Uint32(data[pos+8:]))
				return n > 1, n
			}
			pos += 12 + length
		}
	case FormatWebP:
		if len(data) > 20 && string(data[12:16]) == "VP8X" && data[20]&webpAnimated != 0 {
			return true, webpFrames(data)
		}
	case FormatAVIF:
		if isSequence(data) {
			if stsz := findBox(data, "moov", "trak", "mdia", "minf", "stbl", "stsz"); len(stsz) >= 12 {
				n := int(binary.BigEndian.Uint32(stsz[8:]))
				return n > 1, n
			}
		}
	case FormatJXL:
		if jxlHeader(data).animated {
			return true, 0
		}
	}

	return false, 1
}

// webpFrames counts the ANMF chunks of an animated WebP.
func webpFrames(data []byte) int {
	frames := 0
	for pos := 12; pos+8 <= len(data); {
		length := int(binary.LittleEndian.Uint32(data[pos+4:]))
		if string(data[pos:pos+4]) == "ANMF" {
			frames++
		}
		pos += 8 + length + length%2
		if length < 0 {
			break
		}
	}

	return frames
}

// isSequence is true for an AVIF file with the brand of an image sequence.
func isSequence(data []byte) bool {
	ftyp := findBox(data, "ftyp")
	for i := 0; i+4 <= len(ftyp); i += 4 {
		if i != 4 && string(ftyp[i:i+4]) == "avis" {
			return true
		}
	}

	return false
}

// avifDepth reads the bits per channel from the pixi property, else from the
// AV1 configuration; 0 when neither is there.
func avifDepth(data []byte) int {
	meta := findBox(data, "meta")
	if at := bytes.Index(meta, []byte("pixi")); at >= 0 && at+10 <= len(meta) && meta[at+8] > 0 {
		return int(meta[at+9])
	}
	if at := bytes.Index(meta, []byte("av1C")); at >= 0 && at+7 <= len(meta) {
		switch flags := meta[at+6]; {
		case flags&0x40 != 0 && flags&0x20 != 0:
			return 12
		case flags&0x40 != 0:
			return 10
		default:
			return 8
		}
	}

	return 0
}

// bitReader reads bits starting with the least significant bit of each byte.
type bitReader struct {
	data  []byte
	pos   int
	short bool
}

// jxlRatios are the aspect ratios of the JPEG XL size header, index 1 to 7.
var jxlRatios = [8][2]int{{}, {1, 1}, {12, 10}, {4, 3}, {3, 2}, {16, 9}, {5, 4}, {2, 1}}

// jxlFacts are the values lean-media reads from a JPEG XL codestream header.
type jxlFacts struct {
	width, height, depth int
	animated             bool
}

// jxlHeader reads the size header and the start of the image metadata of a
// JPEG XL codestream, bare or in a container; zero values if it cannot.
func jxlHeader(data []byte) jxlFacts {
	code := data
	if !bytes.HasPrefix(code, []byte{0xFF, 0x0A}) {
		code = findBox(data, "jxlc")
		if code == nil {
			if part := findBox(data, "jxlp"); len(part) > 4 {
				code = part[4:]
			}
		}
		if !bytes.HasPrefix(code, []byte{0xFF, 0x0A}) {
			return jxlFacts{}
		}
	}
	r := bitReader{data: code[2:]}
	f := jxlFacts{depth: 8}
	f.width, f.height = r.size(false)
	if r.bits(1) == 0 { // not all default
		if r.bits(1) == 1 { // extra fields
			r.bits(3) // orientation
			if r.bits(1) == 1 {
				r.size(false) // intrinsic size
			}
			if r.bits(1) == 1 {
				r.size(true) // preview
			}
			if f.animated = r.bits(1) == 1; f.animated {
				r.u32([4][2]int{{0, 100}, {0, 1000}, {10, 1}, {30, 1}}) // ticks per second
				r.u32([4][2]int{{0, 1}, {0, 1001}, {8, 1}, {10, 1}})
				r.u32([4][2]int{{0, 0}, {3, 0}, {16, 0}, {32, 0}}) // loops
				r.bits(1)                                          // timecodes
			}
		}
		if r.bits(1) == 0 {
			f.depth = r.u32([4][2]int{{0, 8}, {0, 10}, {0, 12}, {6, 1}})
		} else {
			f.depth = r.u32([4][2]int{{0, 32}, {0, 16}, {0, 24}, {6, 1}})
		}
	}
	if r.short {
		return jxlFacts{}
	}

	return f
}

// size reads a size header, or with preview a preview header, and returns
// width and height.
func (r *bitReader) size(preview bool) (width, height int) {
	small := r.bits(1) == 1
	dimension := func() int {
		switch {
		case preview && small:
			return r.u32([4][2]int{{0, 16}, {0, 32}, {5, 1}, {9, 33}}) * 8
		case preview:
			return r.u32([4][2]int{{6, 1}, {8, 65}, {10, 321}, {12, 1345}})
		case small:
			return (r.bits(5) + 1) * 8
		default:
			return r.u32([4][2]int{{9, 1}, {13, 1}, {18, 1}, {30, 1}})
		}
	}
	height = dimension()
	ratio := r.bits(3)
	if ratio == 0 {
		width = dimension()
	} else {
		width = height * jxlRatios[ratio][0] / jxlRatios[ratio][1]
	}

	return width, height
}

// u32 reads a U32 field: a selector of two bits picks the number of bits and
// the offset of the value.
func (r *bitReader) u32(choices [4][2]int) int {
	c := choices[r.bits(2)]

	return r.bits(c[0]) + c[1]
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
