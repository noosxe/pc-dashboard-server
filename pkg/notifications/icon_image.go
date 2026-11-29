package notifications

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	_ "image/gif"  // register decoder
	_ "image/jpeg" // register decoder
	"image/png"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register decoder
)

// This file turns image files into data URIs the client can decode: PNG or JPEG,
// small enough to send with every notification.

const (
	// Files within both limits are forwarded as they are.
	maxPayloadBytes    = 150 << 10
	maxPassthroughSide = 256

	// Hard limits on what is decoded at all.
	maxInputBytes = 10 << 20
	maxInputSide  = 4096
	maxSVGBytes   = 2 << 20

	maxFileCacheSize = 128
)

// fileCache remembers the result for a file, including failures, for as long as
// the file is unchanged.
type fileCache struct {
	mu      sync.Mutex
	entries map[string]cachedFile
}

type cachedFile struct {
	modTime time.Time
	size    int64
	result  string
}

// localPath turns an absolute path or file URI into a path, or returns "".
func localPath(ref string) string {
	if strings.HasPrefix(ref, "file://") {
		u, err := url.Parse(ref)
		if err == nil && (u.Host == "" || u.Host == "localhost") && u.Fragment == "" && u.RawQuery == "" {
			ref = u.Path
		} else {
			// Not properly encoded: take the rest literally.
			ref = strings.TrimPrefix(ref, "file://")
		}
	}
	if !filepath.IsAbs(ref) {
		return ""
	}
	return ref
}

// ExtractFromPath loads an absolute path or file URI as a data URI.
func (e *IconExtractor) ExtractFromPath(ref string) string {
	path := localPath(ref)
	if path == "" {
		return ""
	}

	// Anything but a regular file could block the read or never end.
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}

	e.files.mu.Lock()
	cached, ok := e.files.entries[path]
	e.files.mu.Unlock()
	if ok && cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
		return cached.result
	}

	result, err := loadIcon(path, info.Size())
	if err != nil {
		e.logger.Warn("Skipping unusable notification icon file", "path", path, "size", info.Size(), "error", err)
	}

	e.files.mu.Lock()
	defer e.files.mu.Unlock()
	if e.files.entries == nil || len(e.files.entries) >= maxFileCacheSize {
		e.files.entries = make(map[string]cachedFile)
	}
	e.files.entries[path] = cachedFile{modTime: info.ModTime(), size: info.Size(), result: result}
	return result
}

func loadIcon(path string, size int64) (string, error) {
	if size > maxInputBytes {
		return "", errors.New("file exceeds the input size limit")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxInputBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxInputBytes {
		return "", errors.New("file exceeds the input size limit")
	}

	if isSVG(path, data) {
		rendered, err := renderSVG(data)
		if err != nil {
			return "", err
		}
		return dataURI("image/png", rendered), nil
	}

	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > maxInputSide || config.Height > maxInputSide {
		return "", errors.New("image dimensions out of range")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", err
	}

	small := len(data) <= maxPayloadBytes && config.Width <= maxPassthroughSide && config.Height <= maxPassthroughSide
	if small && (format == "png" || format == "jpeg") {
		return dataURI("image/"+format, data), nil
	}
	return encodePNG(resizeImage(img, targetIconSize, targetIconSize))
}

func dataURI(mime string, data []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func encodePNG(img image.Image) (string, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", err
	}
	if buf.Len() > maxPayloadBytes {
		return "", errors.New("encoded icon exceeds the payload limit")
	}
	return dataURI("image/png", buf.Bytes()), nil
}

// resizeImage downscales to fit within maxW x maxH, keeping the aspect ratio.
func resizeImage(img image.Image, maxW, maxH int) image.Image {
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

	resized := image.NewNRGBA(image.Rect(0, 0, max(newW, 1), max(newH, 1)))
	draw.CatmullRom.Scale(resized, resized.Bounds(), img, bounds, draw.Src, nil)
	return resized
}
