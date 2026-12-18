// Package staticsvg validates a conservative, passive SVG subset for delivery.
// Original bytes are never rendered, rewritten, or fetched by the gateway.
package staticsvg

import (
	"bytes"
	"encoding/xml"
	"io"
	"regexp"
	"strings"
)

const ns = "http://www.w3.org/2000/svg"

var paint = regexp.MustCompile(`^(#[a-fA-F0-9]{3,8}|[a-zA-Z]+|(rgb|rgba|hsl|hsla)\([0-9.,% +\-]+\)|url\(#[a-zA-Z_][a-zA-Z0-9_.-]*\))$`)

func Valid(data []byte) bool {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	if len(data) > 8<<20 || !bytes.HasPrefix(bytes.TrimSpace(data), []byte("<")) {
		return false
	}
	decoder := xml.NewDecoder(bytes.NewReader(data))
	depth, nodes := 0, 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nodes > 0 && depth == 0
		}
		if err != nil {
			return false
		}
		switch v := token.(type) {
		case xml.StartElement:
			if depth == 0 && (nodes > 0 || v.Name.Local != "svg") {
				return false
			}
			if v.Name.Space != "" && v.Name.Space != ns {
				return false
			}
			switch v.Name.Local {
			case "svg", "g", "defs", "path", "rect", "circle", "ellipse", "line", "polyline", "polygon", "title", "desc", "text", "tspan", "linearGradient", "radialGradient", "stop", "clipPath":
			default:
				return false
			}
			depth++
			nodes++
			if depth > 64 || nodes > 100000 || len(v.Attr) > 128 {
				return false
			}
			seen := make(map[xml.Name]bool, len(v.Attr))
			for _, a := range v.Attr {
				if seen[a.Name] || a.Name.Space != "" {
					return false
				}
				seen[a.Name] = true
				switch a.Name.Local {
				case "xmlns":
					if a.Value != ns {
						return false
					}
				case "fill", "stroke", "color", "stop-color", "clip-path":
					if !paint.MatchString(strings.TrimSpace(a.Value)) {
						return false
					}
				case "id", "version", "viewBox", "preserveAspectRatio", "width", "height", "x", "y", "x1", "y1", "x2", "y2", "cx", "cy", "r", "rx", "ry", "fx", "fy", "points", "d", "transform", "opacity", "fill-opacity", "stroke-opacity", "stroke-width", "fill-rule", "clip-rule", "stroke-linecap", "stroke-linejoin", "stroke-miterlimit", "stroke-dasharray", "stroke-dashoffset", "font-size", "text-anchor", "gradientUnits", "gradientTransform", "spreadMethod", "offset", "stop-opacity", "clipPathUnits", "dx", "dy":
				default:
					return false
				}
			}
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(v)) != 0 {
				return false
			}
		case xml.Comment:
		case xml.ProcInst:
			if v.Target != "xml" || nodes != 0 {
				return false
			}
		default:
			return false
		}
	}
}
