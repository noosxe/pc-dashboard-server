package notifications

import (
	"image"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/godbus/dbus/v5"
)

// IconExtractor handles tiered resolution, extraction, and encoding of notification icons.
type IconExtractor struct {
	logger *slog.Logger
	lookup *iconLookup
	files  *cache[cachedFile]
}

// NewIconExtractor instantiates a thread-safe IconExtractor.
func NewIconExtractor(logger *slog.Logger, opts ...Option) *IconExtractor {
	e := &IconExtractor{
		logger: logger,
		lookup: newIconLookup(),
		files:  newCache[cachedFile](maxFileCacheSize, 0),
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

// Extract resolves the sender's icon to a data URI, or returns "" if there is none.
//
// The order is that of the notification specification (image-data, image-path,
// app_icon, icon_data), followed by the sender's desktop entry.
func (e *IconExtractor) Extract(appName, appIcon string, hints map[string]dbus.Variant) string {
	if result := e.extractImageData(hints, "image-data", "image_data"); result != "" {
		return result
	}

	for _, key := range []string{"image-path", "image_path"} {
		if result := e.resolveReference(stringHint(hints, key)); result != "" {
			return result
		}
	}

	if result := e.resolveReference(appIcon); result != "" {
		return result
	}

	if result := e.extractImageData(hints, "icon_data"); result != "" {
		return result
	}

	desktopEntry := stringHint(hints, "desktop-entry")
	for _, query := range []string{desktopEntry, appName} {
		if result := e.resolveReference(e.lookup.desktopIcon(query)); result != "" {
			return result
		}
	}

	// Desktop entry IDs are conventionally also icon names.
	for _, name := range idForms(desktopEntry) {
		if result := e.resolveReference(name); result != "" {
			return result
		}
	}
	return ""
}

func stringHint(hints map[string]dbus.Variant, key string) string {
	if v, ok := hints[key]; ok {
		if s, ok := v.Value().(string); ok {
			return s
		}
	}
	return ""
}

// maxCandidates bounds the files tried for one icon name.
const maxCandidates = 6

// resolveReference resolves an absolute path, file URI or themed icon name.
func (e *IconExtractor) resolveReference(ref string) string {
	if ref == "" {
		return ""
	}
	if strings.HasPrefix(ref, "file://") || filepath.IsAbs(ref) {
		return e.ExtractFromPath(ref)
	}
	paths := e.lookup.themed(ref)
	for _, path := range paths[:min(len(paths), maxCandidates)] {
		if result := e.ExtractFromPath(path); result != "" {
			return result
		}
	}
	return ""
}

// ExtractFromHints decodes raw D-Bus pixel arrays (image-data / icon_data) into Base64 PNGs.
func (e *IconExtractor) ExtractFromHints(hints map[string]dbus.Variant) string {
	return e.extractImageData(hints, "image-data", "image_data", "icon_data")
}

// extractImageData decodes the first of the given hints that holds a valid image.
func (e *IconExtractor) extractImageData(hints map[string]dbus.Variant, keys ...string) string {
	for _, key := range keys {
		if raw, ok := hints[key]; ok {
			if result := e.decodeImageHint(raw); result != "" {
				return result
			}
		}
	}
	return ""
}

func (e *IconExtractor) decodeImageHint(rawImage dbus.Variant) string {
	// Freedesktop struct spec: (iiibiiay)
	// [width, height, rowstride, has_alpha, bits_per_sample, channels, data]
	val := rawImage.Value()
	slice, ok := val.([]interface{})
	if !ok || len(slice) < 7 {
		return ""
	}

	w, ok1 := slice[0].(int32)
	h, ok2 := slice[1].(int32)
	rs, ok3 := slice[2].(int32)
	_, ok4 := slice[3].(bool)
	bits, ok5 := slice[4].(int32)
	channels, ok6 := slice[5].(int32)
	data, ok7 := slice[6].([]byte)

	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || !ok7 {
		return ""
	}

	width := int(w)
	height := int(h)
	rowstride := int(rs)

	// Security Constraint: Reject massive canvases to avoid memory spikes/exhaustion
	if !validDimensions(width, height) || bits != 8 {
		e.logger.Warn("Skipping dynamic notification image hint due to validation failure",
			"width", width, "height", height, "bits", bits)
		return ""
	}

	// Only 8-bit RGB and RGBA are supported.
	if (channels != 3 && channels != 4) || rowstride < width*int(channels) {
		return ""
	}

	// GdkPixbuf does not pad the last row, so it is only width*channels long.
	if len(data) < (height-1)*rowstride+width*int(channels) {
		return ""
	}

	// Convert raw pixels to Go NRGBA image
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			srcIdx := y*rowstride + x*int(channels)
			destIdx := img.PixOffset(x, y)

			if channels == 4 {
				img.Pix[destIdx] = data[srcIdx]     // R
				img.Pix[destIdx+1] = data[srcIdx+1] // G
				img.Pix[destIdx+2] = data[srcIdx+2] // B
				img.Pix[destIdx+3] = data[srcIdx+3] // A (Alpha)
			} else {
				img.Pix[destIdx] = data[srcIdx]     // R
				img.Pix[destIdx+1] = data[srcIdx+1] // G
				img.Pix[destIdx+2] = data[srcIdx+2] // B
				img.Pix[destIdx+3] = 255            // A (Opaque)
			}
		}
	}

	result, err := encodePNG(resizeImage(img, targetIconSize, targetIconSize))
	if err != nil {
		e.logger.Warn("Failed to encode raw notification image", "error", err)
		return ""
	}
	return result
}
