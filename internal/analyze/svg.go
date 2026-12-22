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

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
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
		lower := strings.ToLower(string(data))
		animated := false
		for _, m := range animationMarkers {
			animated = animated || strings.Contains(lower, m)
		}
		result.Animated = &animated

		return result, nil
	}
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
		data, err := io.ReadAll(input)
		if err != nil {
			return nil, err
		}
		runes := make([]rune, len(data))
		for i, b := range data {
			runes[i] = rune(b)
		}

		return strings.NewReader(string(runes)), nil
	}

	return input, nil
}
