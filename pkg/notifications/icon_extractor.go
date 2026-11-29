package notifications

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/godbus/dbus/v5"
)

// IconExtractor handles tiered resolution, extraction, and encoding of notification icons.
type IconExtractor struct {
	logger *slog.Logger
	lookup *iconLookup
	cache  sync.Map // maps string (file path) to string (data URI)
}

// NewIconExtractor instantiates a thread-safe IconExtractor.
func NewIconExtractor(logger *slog.Logger, opts ...Option) *IconExtractor {
	e := &IconExtractor{
		logger: logger,
		lookup: newIconLookup(),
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
	return e.resolveReference(strings.TrimSuffix(desktopEntry, ".desktop"))
}

func stringHint(hints map[string]dbus.Variant, key string) string {
	if v, ok := hints[key]; ok {
		if s, ok := v.Value().(string); ok {
			return s
		}
	}
	return ""
}

// resolveReference resolves an absolute path, file URI or themed icon name.
func (e *IconExtractor) resolveReference(ref string) string {
	if ref == "" {
		return ""
	}
	if strings.HasPrefix(ref, "file://") || filepath.IsAbs(ref) {
		return e.ExtractFromPath(ref)
	}
	for _, path := range e.lookup.themed(ref) {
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
	if width <= 0 || height <= 0 || width > 512 || height > 512 || bits != 8 {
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
			if srcIdx+int(channels) > len(data) {
				continue
			}
			destIdx := img.PixOffset(x, y)

			if channels == 4 {
				img.Pix[destIdx] = data[srcIdx]     // R
				img.Pix[destIdx+1] = data[srcIdx+1] // G
				img.Pix[destIdx+2] = data[srcIdx+2] // B
				img.Pix[destIdx+3] = data[srcIdx+3] // A (Alpha)
			} else if channels == 3 {
				img.Pix[destIdx] = data[srcIdx]     // R
				img.Pix[destIdx+1] = data[srcIdx+1] // G
				img.Pix[destIdx+2] = data[srcIdx+2] // B
				img.Pix[destIdx+3] = 255            // A (Opaque)
			} else {
				return "" // Unsupported channel configurations (e.g. grayscale)
			}
		}
	}

	// Aspect-ratio preserving downscale to 96x96 to save bandwidth
	var finalImg image.Image = img
	if width > 96 || height > 96 {
		finalImg = e.resizeImage(img, 96, 96)
	}

	// Compress to PNG bytes
	var buf bytes.Buffer
	if err := png.Encode(&buf, finalImg); err != nil {
		e.logger.Error("Failed to encode extracted raw notification image to PNG", "error", err)
		return ""
	}

	// Security Constraint: Enforce strict payload size limit (150 KB)
	if buf.Len() > 153600 {
		e.logger.Warn("Omitting resolved dynamic icon exceeding payload limit", "size", buf.Len())
		return ""
	}

	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

// ExtractFromPath reads, validates, and Base64-encodes absolute local file paths or file URIs.
func (e *IconExtractor) ExtractFromPath(path string) string {
	if path == "" {
		return ""
	}

	// Clear standard file URI prefix if present
	if strings.HasPrefix(path, "file://") {
		path = strings.TrimPrefix(path, "file://")
	}

	// Verify the path is absolute and exists
	if !filepath.IsAbs(path) {
		return ""
	}

	// Check cache first
	if cachedVal, ok := e.cache.Load(path); ok {
		return cachedVal.(string)
	}

	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return ""
	}

	// Security Constraint: Restrict file read to reasonable limits (150 KB)
	if info.Size() > 153600 {
		e.logger.Warn("Skipping notification icon file exceeding payload size limit", "path", path, "size", info.Size())
		return ""
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}

	base64Data := base64.StdEncoding.EncodeToString(data)
	ext := strings.ToLower(filepath.Ext(path))
	var mimeType string
	switch ext {
	case ".svg":
		mimeType = "data:image/svg+xml;base64,"
	case ".png":
		mimeType = "data:image/png;base64,"
	case ".jpg", ".jpeg":
		mimeType = "data:image/jpeg;base64,"
	default:
		mimeType = "data:image/png;base64,"
	}

	result := mimeType + base64Data
	e.cache.Store(path, result)
	return result
}

// resizeImage downscales NRGBA images keeping their original aspect ratio via nearest-neighbor mapping.
func (e *IconExtractor) resizeImage(img image.Image, maxW, maxH int) image.Image {
	bounds := img.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()
	if w <= maxW && h <= maxH {
		return img
	}

	ratio := float64(w) / float64(h)
	newW, newH := maxW, maxH
	if ratio > 1.0 {
		newH = int(float64(maxW) / ratio)
	} else {
		newW = int(float64(maxH) * ratio)
	}
	if newW < 1 {
		newW = 1
	}
	if newH < 1 {
		newH = 1
	}

	resized := image.NewNRGBA(image.Rect(0, 0, newW, newH))
	for y := 0; y < newH; y++ {
		for x := 0; x < newW; x++ {
			srcX := int(float64(x) * float64(w) / float64(newW))
			srcY := int(float64(y) * float64(h) / float64(newH))
			resized.Set(x, y, img.At(srcX, srcY))
		}
	}
	return resized
}
