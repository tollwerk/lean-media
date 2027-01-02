package analyze

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tollwerk/lean-media/internal/report"
)

// animationMarkers reveal SMIL or CSS animation in an SVG document.
var animationMarkers = []string{"<animate", "<set ", "<set>", "@keyframes"}

// vector analyzes an SVG document.
func vector(data []byte) (report.Analysis, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = false
	d.CharsetReader = charsetReader
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return report.Analysis{}, errors.New("svg: no root element")
		}
		if err != nil {
			return report.Analysis{}, fmt.Errorf("svg: %w", err)
		}
		root, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		result := report.Analysis{Kind: report.KindVector, Format: FormatSVG}
		for _, attr := range root.Attr {
			switch attr.Name.Local {
			case "width":
				result.Width = length(attr.Value)
			case "height":
				result.Height = length(attr.Value)
			case "viewBox":
				result.ViewBox = strings.Join(strings.Fields(attr.Value), " ")
			}
		}
		animated := hasAnimation(data)
		result.Animated = &animated

		return result, nil
	}
}

// hasAnimation looks for the markers in parts, as a lowercase copy of a large
// document would take its size in memory once more.
func hasAnimation(data []byte) bool {
	const part, overlap = 64 << 10, 16 // no marker is longer than the overlap
	for start := 0; start < len(data); start += part {
		lower := bytes.ToLower(data[start:min(start+part+overlap, len(data))])
		for _, m := range animationMarkers {
			if bytes.Contains(lower, []byte(m)) {
				return true
			}
		}
	}

	return false
}

// maxLength bounds a length; larger values, infinity and NaN count as unknown.
const maxLength = math.MaxInt32

// length reads a plain or pixel length; other units give 0.
func length(value string) int {
	n, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(value), "px"), 64)
	if err != nil || !(n >= 0 && n <= maxLength) {
		return 0
	}

	return int(n + 0.5)
}

// charsetReader turns ISO-8859-1 into UTF-8 and passes every other encoding
// through: only the name and attributes of the root element count, and they
// are ASCII in practice.
func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(charset) {
	case "iso-8859-1", "iso8859-1", "latin1", "l1":
		return &latin1{in: input}, nil
	}

	return input, nil
}

// latin1 turns ISO-8859-1 into UTF-8 while it is read.
type latin1 struct {
	in   io.Reader
	rest []byte
}

func (l *latin1) Read(p []byte) (int, error) {
	if len(l.rest) == 0 {
		raw := make([]byte, 4096)
		n, err := l.in.Read(raw)
		if n == 0 {
			return 0, err
		}
		l.rest = make([]byte, 0, 2*n)
		for _, b := range raw[:n] {
			l.rest = utf8.AppendRune(l.rest, rune(b))
		}
	}
	n := copy(p, l.rest)
	l.rest = l.rest[n:]

	return n, nil
}
