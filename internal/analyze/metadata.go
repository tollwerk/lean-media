package analyze

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"io"
	"strings"
	"unicode/utf16"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
)

// Markers and tags read from JPEG, PNG, WebP, EXIF and ICC data.
const (
	jpegSOS          = 0xDA
	jpegAPP1         = 0xE1
	jpegAPP2         = 0xE2
	tagOrientation   = 0x0112
	tagGPSIFD        = 0x8825
	tagGPSLatitude   = 0x0002
	tiffEntrySize    = 12
	iccHeaderSize    = 128
	iccTagEntrySize  = 12
	maxICCSize       = 4 << 20
	pngSignatureSize = 8
)

var (
	exifHeader = []byte("Exif\x00\x00")
	xmpHeader  = []byte("http://ns.adobe.com/xap/1.0/\x00")
	iccHeader  = []byte("ICC_PROFILE\x00")
)

// embedded collects what a raster file carries besides its pixels.
type embedded struct {
	exif     []byte
	icc      []byte
	xmp      bool
	bitDepth int
}

// readEmbedded finds EXIF, XMP, ICC profile and bit depth in a JPEG, PNG or
// WebP file. Unknown or broken structures end the search quietly: metadata
// never stops an analysis.
func readEmbedded(format string, data []byte) embedded {
	switch format {
	case FormatJPEG:
		return jpegEmbedded(data)
	case FormatPNG:
		return pngEmbedded(data)
	case FormatWebP:
		return webpEmbedded(data)
	}

	return embedded{}
}

func jpegEmbedded(data []byte) embedded {
	var e embedded
	var icc []byte
	for pos := 2; pos+4 <= len(data) && data[pos] == 0xFF; {
		if data[pos+1] == 0xFF {
			// a fill byte: any number of them may precede a marker
			pos++
			continue
		}
		marker := data[pos+1]
		if marker == jpegSOS {
			break
		}
		length := int(binary.BigEndian.Uint16(data[pos+2:]))
		end := pos + 2 + length
		if length < 2 || end > len(data) {
			break
		}
		body := data[pos+4 : end]
		switch {
		case marker == jpegAPP1 && bytes.HasPrefix(body, exifHeader):
			e.exif = body[len(exifHeader):]
		case marker == jpegAPP1 && bytes.HasPrefix(body, xmpHeader):
			e.xmp = true
		case marker == jpegAPP2 && bytes.HasPrefix(body, iccHeader) && len(body) > len(iccHeader)+2:
			icc = append(icc, body[len(iccHeader)+2:]...)
		case marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC && len(body) > 0:
			e.bitDepth = int(body[0])
		}
		pos = end
	}
	e.icc = icc

	return e
}

func pngEmbedded(data []byte) embedded {
	var e embedded
	for pos := pngSignatureSize; pos+12 <= len(data); {
		length := int(binary.BigEndian.Uint32(data[pos:]))
		kind := string(data[pos+4 : pos+8])
		end := pos + 12 + length
		if length < 0 || end > len(data) {
			break
		}
		body := data[pos+8 : pos+8+length]
		switch kind {
		case "IHDR":
			if len(body) > 8 {
				e.bitDepth = int(body[8])
			}
		case "eXIf":
			e.exif = body
		case "iTXt":
			e.xmp = e.xmp || bytes.HasPrefix(body, []byte("XML:com.adobe.xmp\x00"))
		case "iCCP":
			e.icc = inflateICC(body)
		case "IEND":
			return e
		}
		pos = end
	}

	return e
}

// inflateICC unpacks the profile of an iCCP chunk: name, NUL, method, zlib data.
func inflateICC(body []byte) []byte {
	nul := bytes.IndexByte(body, 0)
	if nul < 0 || nul+2 > len(body) {
		return nil
	}
	r, err := zlib.NewReader(bytes.NewReader(body[nul+2:]))
	if err != nil {
		return nil
	}
	defer func() { _ = r.Close() }()
	icc, err := io.ReadAll(io.LimitReader(r, maxICCSize))
	if err != nil {
		return nil
	}

	return icc
}

func webpEmbedded(data []byte) embedded {
	e := embedded{bitDepth: 8}
	for pos := 12; pos+8 <= len(data); {
		kind := string(data[pos : pos+4])
		length := int(binary.LittleEndian.Uint32(data[pos+4:]))
		end := pos + 8 + length
		if length < 0 || end > len(data) {
			break
		}
		body := data[pos+8 : end]
		switch kind {
		case "EXIF":
			e.exif = bytes.TrimPrefix(body, exifHeader)
		case "XMP ":
			e.xmp = true
		case "ICCP":
			e.icc = body
		}
		pos = end + length%2
	}

	return e
}

// exifFacts reads orientation and the presence of a location from TIFF data.
func exifFacts(tiff []byte) (orientation int, gps bool) {
	if len(tiff) < 8 {
		return 0, false
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0, false
	}
	gpsRead := false
	for _, entry := range ifdEntries(tiff, order, order.Uint32(tiff[4:])) {
		tag := order.Uint16(entry)
		switch {
		case tag == tagOrientation:
			if o := int(order.Uint16(entry[8:])); o >= 1 && o <= 8 {
				orientation = o
			}
		case tag == tagGPSIFD && !gpsRead:
			// only the first pointer counts: thousands of them to one large
			// directory would otherwise take billions of steps
			gpsRead = true
			for _, g := range ifdEntries(tiff, order, order.Uint32(entry[8:])) {
				if order.Uint16(g) == tagGPSLatitude {
					gps = true
					break
				}
			}
		}
	}

	return orientation, gps
}

func ifdEntries(tiff []byte, order binary.ByteOrder, offset uint32) [][]byte {
	if uint64(offset)+2 > uint64(len(tiff)) {
		return nil
	}
	count := int(order.Uint16(tiff[offset:]))
	start := int(offset) + 2
	if start+count*tiffEntrySize > len(tiff) {
		return nil
	}
	entries := make([][]byte, count)
	for i := range count {
		entries[i] = tiff[start+i*tiffEntrySize : start+(i+1)*tiffEntrySize]
	}

	return entries
}

// iccDescription returns the description tag of an ICC profile.
func iccDescription(icc []byte) string {
	if len(icc) < iccHeaderSize+4 {
		return ""
	}
	count := int(binary.BigEndian.Uint32(icc[iccHeaderSize:]))
	for i := range count {
		entry := iccHeaderSize + 4 + i*iccTagEntrySize
		if entry+iccTagEntrySize > len(icc) {
			return ""
		}
		if string(icc[entry:entry+4]) != "desc" {
			continue
		}
		offset := int(binary.BigEndian.Uint32(icc[entry+4:]))
		size := int(binary.BigEndian.Uint32(icc[entry+8:]))
		if offset < 0 || size < 12 || offset+size > len(icc) {
			return ""
		}

		return decodeDescription(icc[offset : offset+size])
	}

	return ""
}

// decodeDescription reads a tag of type desc (ICC v2) or mluc (ICC v4).
func decodeDescription(tag []byte) string {
	switch string(tag[:4]) {
	case "desc":
		n := int(binary.BigEndian.Uint32(tag[8:]))
		if n <= 0 || 12+n > len(tag) {
			return ""
		}

		return strings.TrimRight(string(tag[12:12+n]), "\x00")
	case "mluc":
		if len(tag) < 28 || binary.BigEndian.Uint32(tag[8:]) == 0 {
			return ""
		}
		length := int(binary.BigEndian.Uint32(tag[20:]))
		offset := int(binary.BigEndian.Uint32(tag[24:]))
		if offset+length > len(tag) || length%2 != 0 {
			return ""
		}
		units := make([]uint16, length/2)
		for i := range units {
			units[i] = binary.BigEndian.Uint16(tag[offset+2*i:])
		}

		return strings.TrimRight(string(utf16.Decode(units)), "\x00")
	}

	return ""
}

// metadataOf turns the embedded data into the report.
func metadataOf(e embedded) *report.Metadata {
	m := &report.Metadata{EXIF: len(e.exif) > 0, XMP: e.xmp}
	if m.EXIF {
		m.Orientation, m.GPS = exifFacts(e.exif)
	}

	return m
}
