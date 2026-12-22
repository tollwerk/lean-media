// Package analyze finds the properties of a medium: its kind, format, size,
// colors, transparency, metadata and, for video and audio, its streams.
package analyze

import (
	"bytes"
	"encoding/binary"
)

// Formats recognized by Sniff.
const (
	FormatJPEG     = "jpeg"
	FormatPNG      = "png"
	FormatGIF      = "gif"
	FormatWebP     = "webp"
	FormatAVIF     = "avif"
	FormatJXL      = "jxl"
	FormatSVG      = "svg"
	FormatMP4      = "mp4"
	FormatMatroska = "matroska"
	FormatOgg      = "ogg"
	FormatMP3      = "mp3"
	FormatWAV      = "wav"
)

// sniffSize is the number of leading bytes Sniff needs.
const sniffSize = 4096

var mimeTypes = map[string]string{
	FormatJPEG:     "image/jpeg",
	FormatPNG:      "image/png",
	FormatGIF:      "image/gif",
	FormatWebP:     "image/webp",
	FormatAVIF:     "image/avif",
	FormatJXL:      "image/jxl",
	FormatSVG:      "image/svg+xml",
	FormatMP4:      "video/mp4",
	FormatMatroska: "video/webm",
	FormatOgg:      "application/ogg",
	FormatMP3:      "audio/mpeg",
	FormatWAV:      "audio/wav",
}

// MIME returns the media type of a format, or application/octet-stream.
func MIME(format string) string {
	if m, ok := mimeTypes[format]; ok {
		return m
	}

	return "application/octet-stream"
}

// Sniff recognizes the format from the leading bytes of a file; it returns ""
// for anything else.
func Sniff(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte{0xFF, 0xD8, 0xFF}):
		return FormatJPEG
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		return FormatPNG
	case bytes.HasPrefix(head, []byte("GIF87a")), bytes.HasPrefix(head, []byte("GIF89a")):
		return FormatGIF
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return FormatWebP
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WAVE":
		return FormatWAV
	case bytes.HasPrefix(head, []byte{0xFF, 0x0A}), bytes.HasPrefix(head, []byte("\x00\x00\x00\x0cJXL \r\n\x87\n")):
		return FormatJXL
	case len(head) >= 12 && string(head[4:8]) == "ftyp":
		return sniffFtyp(head)
	case len(head) >= 8 && quickTimeStart[string(head[4:8])] && binary.BigEndian.Uint32(head) >= 8:
		// older QuickTime files start without ftyp
		return FormatMP4
	case bytes.HasPrefix(head, []byte{0x1A, 0x45, 0xDF, 0xA3}):
		return FormatMatroska
	case bytes.HasPrefix(head, []byte("OggS")):
		return FormatOgg
	case bytes.HasPrefix(head, []byte("ID3")), len(head) >= 2 && head[0] == 0xFF && head[1]&0xE0 == 0xE0 && head[1]&0x06 != 0:
		return FormatMP3
	case isSVG(head):
		return FormatSVG
	}

	return ""
}

// quickTimeStart are the boxes a QuickTime file without ftyp starts with.
var quickTimeStart = map[string]bool{"moov": true, "mdat": true, "wide": true, "free": true}

// imageBrands are brands of HEIF and related image formats, which lean-media
// does not handle; Canon raw files carry "crx" with a trailing space.
var imageBrands = map[string]bool{
	"heic": true, "heix": true, "hevc": true, "heim": true, "heis": true,
	"hevm": true, "hevs": true, "mif1": true, "msf1": true, "crx\x20": true,
}

// sniffFtyp tells AVIF images from other images and from video and audio
// of the ISO base media format.
func sniffFtyp(head []byte) string {
	size := int(binary.BigEndian.Uint32(head[:4]))
	if size > len(head) || size < 16 {
		size = min(len(head), 16)
	}
	var brands []string
	for i := 8; i+4 <= size; i += 4 {
		if i != 12 { // the minor version
			brands = append(brands, string(head[i:i+4]))
		}
	}
	for _, b := range brands {
		if b == "avif" || b == "avis" {
			return FormatAVIF
		}
	}
	for _, b := range brands {
		if imageBrands[b] {
			return ""
		}
	}

	return FormatMP4
}

// isSVG looks for an svg root element after an optional XML declaration,
// doctype, comments and whitespace.
func isSVG(head []byte) bool {
	text := bytes.TrimPrefix(head, []byte("\xef\xbb\xbf"))
	for {
		text = bytes.TrimLeft(text, " \t\r\n")
		switch {
		case bytes.HasPrefix(text, []byte("<?")):
			text = after(text, "?>")
		case bytes.HasPrefix(text, []byte("<!--")):
			text = after(text, "-->")
		case bytes.HasPrefix(text, []byte("<!")):
			text = afterDeclaration(text)
		default:
			return bytes.HasPrefix(text, []byte("<svg")) && len(text) > 4 && bytes.ContainsAny(text[4:5], " \t\r\n>/:")
		}
		if text == nil {
			return false
		}
	}
}

// afterDeclaration skips a doctype, with an internal subset in brackets if it has one.
func afterDeclaration(text []byte) []byte {
	end := bytes.IndexByte(text, '>')
	if open := bytes.IndexByte(text, '['); open >= 0 && (end < 0 || open < end) {
		return after(after(text, "]"), ">")
	}

	return after(text, ">")
}

func after(text []byte, marker string) []byte {
	i := bytes.Index(text, []byte(marker))
	if i < 0 {
		return nil
	}

	return text[i+len(marker):]
}
