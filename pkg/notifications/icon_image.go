package notifications

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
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
	"syscall"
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
	// Bounds the memory one decode takes while still admitting a 4K screenshot.
	maxInputPixels = 4096 * 2160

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

// validDimensions reports whether an image of this size may be decoded.
func validDimensions(width, height int) bool {
	return width > 0 && height > 0 && width <= maxInputSide && height <= maxInputSide &&
		width*height <= maxInputPixels
}

// openRegular opens a regular file. Checking the opened descriptor, without
// blocking in open, means a path swapped for a FIFO cannot stall the caller.
func openRegular(path string) (*os.File, os.FileInfo, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, nil, errors.New("not a regular file")
	}
	return file, info, nil
}

// ExtractFromPath loads an absolute path or file URI as a data URI.
func (e *IconExtractor) ExtractFromPath(ref string) string {
	path := localPath(ref)
	if path == "" {
		return ""
	}

	// Anything but a regular file could block the read or never end.
	file, info, err := openRegular(path)
	if err != nil {
		return ""
	}
	defer file.Close()

	e.files.mu.Lock()
	cached, ok := e.files.entries[path]
	e.files.mu.Unlock()
	if ok && cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
		return cached.result
	}

	result, err := loadIcon(path, file, info.Size())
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

func loadIcon(path string, file io.Reader, size int64) (result string, err error) {
	if size > maxInputBytes {
		return "", errors.New("file exceeds the input size limit")
	}
	// A decoder fed a hostile file must not take the daemon down.
	defer func() {
		if r := recover(); r != nil {
			result, err = "", fmt.Errorf("image decoder failed: %v", r)
		}
	}()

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
	if !validDimensions(config.Width, config.Height) {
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
