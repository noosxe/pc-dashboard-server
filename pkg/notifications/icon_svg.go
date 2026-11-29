package notifications

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"regexp"
	"strings"

	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
)

// isSVG reports whether a file looks like an SVG document.
func isSVG(path string, data []byte) bool {
	if strings.HasSuffix(strings.ToLower(path), ".svg") {
		return true
	}
	head := bytes.TrimSpace(data[:min(len(data), 4096)])
	return bytes.HasPrefix(head, []byte("<")) && bytes.Contains(head, []byte("<svg"))
}

// rasterizeSVG renders an SVG with its longer side at the target size. The
// client cannot decode SVG itself. Only call it from the worker process.
func rasterizeSVG(data []byte) (img image.Image, err error) {
	if len(data) > maxSVGBytes {
		return nil, errors.New("SVG exceeds the input size limit")
	}
	// The renderer is not hardened against malformed documents.
	defer func() {
		if r := recover(); r != nil {
			img, err = nil, fmt.Errorf("SVG renderer failed: %v", r)
		}
	}()

	data = splitRepeatedArcs(resolveCurrentColor(data))
	icon, err := oksvg.ReadIconStream(bytes.NewReader(data), oksvg.IgnoreErrorMode)
	if err != nil {
		return nil, err
	}
	box := icon.ViewBox
	if !(box.W > 0 && box.H > 0) {
		return nil, errors.New("SVG has no usable size")
	}
	scale := targetIconSize / max(box.W, box.H)
	width := max(1, int(box.W*scale+0.5))
	height := max(1, int(box.H*scale+0.5))
	if width > targetIconSize || height > targetIconSize {
		return nil, errors.New("SVG has no usable size")
	}

	// Map the view box, whose origin need not be zero, onto the canvas.
	icon.Transform = rasterx.Identity.Scale(scale, scale).Translate(-box.X, -box.Y)
	canvas := image.NewRGBA(image.Rect(0, 0, width, height))
	scanner := rasterx.NewScannerGV(width, height, canvas, canvas.Bounds())
	icon.Draw(rasterx.NewDasher(width, height, scanner), 1)

	// Unsupported features are skipped silently, which can leave nothing at all.
	for i := 3; i < len(canvas.Pix); i += 4 {
		if canvas.Pix[i] != 0 {
			return canvas, nil
		}
	}
	return nil, errors.New("SVG rendered as an empty image")
}

var (
	svgTag     = regexp.MustCompile(`<[^<>]*>`)
	cssColor   = regexp.MustCompile(`\.([\w-]+)\s*\{\s*color\s*:\s*(#[0-9a-fA-F]{3,8})`)
	classAttr  = regexp.MustCompile(`\sclass\s*=\s*["']([^"']*)["']`)
	pathData   = regexp.MustCompile(`\sd\s*=\s*("[^"]*"|'[^']*')`)
	arcCommand = regexp.MustCompile(`[aA][\d\s,.+\-eE]*`)
	svgNumber  = regexp.MustCompile(`[-+]?(?:\d*\.\d+|\d+\.?)(?:[eE][-+]?\d+)?`)
)

// resolveCurrentColor substitutes the currentColor keyword, which the renderer
// does not know, using the element's color class as themes such as Papirus and
// Breeze define them.
func resolveCurrentColor(data []byte) []byte {
	if !bytes.Contains(data, []byte("currentColor")) {
		return data
	}
	colors := make(map[string]string)
	for _, m := range cssColor.FindAllSubmatch(data, -1) {
		colors[string(m[1])] = string(m[2])
	}
	return svgTag.ReplaceAllFunc(data, func(tag []byte) []byte {
		color := "#808080"
		if m := classAttr.FindSubmatch(tag); m != nil {
			for _, class := range strings.Fields(string(m[1])) {
				if c, ok := colors[class]; ok {
					color = c
				}
			}
		}
		return bytes.ReplaceAll(tag, []byte("currentColor"), []byte(color))
	})
}

// splitRepeatedArcs gives every arc its own command letter. The renderer draws
// all arcs of one command with the parameters of the first.
func splitRepeatedArcs(data []byte) []byte {
	return pathData.ReplaceAllFunc(data, func(attr []byte) []byte {
		return arcCommand.ReplaceAllFunc(attr, func(command []byte) []byte {
			args := svgNumber.FindAll(command[1:], -1)
			if len(args) <= 7 || len(args)%7 != 0 {
				return command
			}
			var out []byte
			for i := 0; i < len(args); i += 7 {
				out = append(out, command[0], ' ')
				out = append(out, bytes.Join(args[i:i+7], []byte(" "))...)
				out = append(out, ' ')
			}
			return out
		})
	})
}
