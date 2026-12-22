package analyze

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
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

// length reads a plain or pixel length; other units give 0.
func length(value string) int {
	n, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(value), "px"), 64)
	if err != nil || n < 0 {
		return 0
	}

	return int(n + 0.5)
}
