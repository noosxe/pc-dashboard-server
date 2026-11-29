package notifications

import (
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

// Helper to create a dummy logger discarding output.
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// Test extracting from D-Bus raw image-data hints.
func TestIconExtractor_ExtractFromHints(t *testing.T) {
	logger := testLogger()
	extractor := NewIconExtractor(logger)

	// 1. Prepare raw 2x2 RGBA pixels (Red, Green, Blue, Alpha)
	rgbaData := []byte{
		255, 0, 0, 255, // Red
		0, 255, 0, 255, // Green
		0, 0, 255, 255, // Blue
		255, 255, 255, 128, // Semitransparent White
	}

	// Structure matching (iiibiiay):
	// width (2), height (2), rowstride (8), has_alpha (true), bits_per_sample (8), channels (4), data
	hintVal := []interface{}{
		int32(2), int32(2), int32(8), true, int32(8), int32(4), rgbaData,
	}
	hints := map[string]dbus.Variant{
		"image-data": dbus.MakeVariant(hintVal),
	}

	base64Str := extractor.Extract("TestApp", "", hints)
	if base64Str == "" {
		t.Fatal("Expected successfully extracted base64 icon from raw RGBA image hint, got empty string")
	}
	if !strings.HasPrefix(base64Str, "data:image/png;base64,") {
		t.Errorf("Expected PNG data URI prefix, got: %s", base64Str)
	}

	// Verify it decodes back to a valid image
	rawEncoded := strings.TrimPrefix(base64Str, "data:image/png;base64,")
	decodedBytes, err := base64.StdEncoding.DecodeString(rawEncoded)
	if err != nil {
		t.Fatalf("Failed to decode base64 result: %v", err)
	}
	img, err := png.Decode(strings.NewReader(string(decodedBytes)))
	if err != nil {
		t.Fatalf("Failed to parse output PNG: %v", err)
	}
	if bounds := img.Bounds(); bounds.Dx() != 2 || bounds.Dy() != 2 {
		t.Errorf("Expected output size 2x2, got %dx%d", bounds.Dx(), bounds.Dy())
	}

	// 2. Test RGB (3 channels) raw image mapping
	rgbData := []byte{
		255, 0, 0, // Red
		0, 255, 0, // Green
		0, 0, 255, // Blue
		255, 255, 255, // White
	}
	hintValRGB := []interface{}{
		int32(2), int32(2), int32(6), false, int32(8), int32(3), rgbData,
	}
	hintsRGB := map[string]dbus.Variant{
		"image_data": dbus.MakeVariant(hintValRGB), // alternative key
	}
	base64StrRGB := extractor.Extract("TestApp", "", hintsRGB)
	if base64StrRGB == "" {
		t.Fatal("Expected successfully extracted base64 icon from raw RGB image hint, got empty string")
	}

	// 3. Large raw images are downscaled; absurd ones are rejected.
	large := func(side int) map[string]dbus.Variant {
		return map[string]dbus.Variant{"icon_data": dbus.MakeVariant([]interface{}{ // deprecated key
			int32(side), int32(side), int32(side * 4), true, int32(8), int32(4), make([]byte, side*side*4),
		})}
	}
	if got := decodeResult(t, extractor.Extract("TestApp", "", large(600))).Bounds(); got.Dx() != 96 || got.Dy() != 96 {
		t.Errorf("expected 600x600 to be downscaled to 96x96, got %v", got)
	}
	if extractor.Extract("TestApp", "", large(4097)) != "" {
		t.Error("Expected resolution failure for raw image beyond the input limit, but got a result")
	}
}

// Test extracting from absolute paths and file URIs.
func TestIconExtractor_ExtractFromPath(t *testing.T) {
	logger := testLogger()
	extractor := NewIconExtractor(logger)

	tempDir := t.TempDir()
	tempPng := filepath.Join(tempDir, "test_icon.png")

	// Create a dummy valid PNG file
	img := image.NewRGBA(image.Rect(0, 0, 10, 10))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	f, err := os.Create(tempPng)
	if err != nil {
		t.Fatalf("Failed to create temp PNG: %v", err)
	}
	_ = png.Encode(f, img)
	f.Close()

	// 1. Extract using direct absolute path
	res1 := extractor.Extract("", tempPng, nil)
	if res1 == "" {
		t.Fatal("Expected base64 output from absolute path, got empty")
	}
	if !strings.HasPrefix(res1, "data:image/png;base64,") {
		t.Errorf("Expected PNG mime prefix, got: %s", res1)
	}

	// 2. Extract using file:// URI schema
	res2 := extractor.Extract("", "file://"+tempPng, nil)
	if res2 == "" {
		t.Fatal("Expected base64 output from file:// URI, got empty")
	}

	// 3. A large file that is not an image is rejected
	tempHuge := filepath.Join(tempDir, "huge_icon.png")
	hugeFile, err := os.Create(tempHuge)
	if err != nil {
		t.Fatalf("Failed to create huge file: %v", err)
	}
	_, _ = hugeFile.Write(make([]byte, 160*1024)) // 160 KB
	hugeFile.Close()

	resHuge := extractor.Extract("", tempHuge, nil)
	if resHuge != "" {
		t.Error("Expected extractor to reject an undecodable file, but got output")
	}
}

// Test the pure-Go aspect ratio preserving resizing utility.
func TestIconExtractor_ResizeImage(t *testing.T) {
	// Create high resolution 200x100 canvas
	img := image.NewNRGBA(image.Rect(0, 0, 200, 100))

	// Downscale maintaining aspect ratio to max 96x96
	resized := resizeImage(img, 96, 96)
	bounds := resized.Bounds()

	// Original ratio 2.0 (200/100). Max width 96 -> New height should be 48 (96/2.0)
	if bounds.Dx() != 96 || bounds.Dy() != 48 {
		t.Errorf("Expected resized dimensions to preserve 2.0 ratio as 96x48, got %dx%d",
			bounds.Dx(), bounds.Dy())
	}
}

// GdkPixbuf leaves the last row unpadded.
func TestIconExtractor_UnpaddedLastRow(t *testing.T) {
	extractor := NewIconExtractor(testLogger())
	hint := func(n int) map[string]dbus.Variant {
		return map[string]dbus.Variant{"image-data": dbus.MakeVariant([]interface{}{
			int32(3), int32(3), int32(12), false, int32(8), int32(3), make([]byte, n),
		})}
	}

	if extractor.ExtractFromHints(hint(33)) == "" {
		t.Error("expected 3x3 RGB with rowstride 12 and 33 bytes to decode")
	}
	if extractor.ExtractFromHints(hint(32)) != "" {
		t.Error("expected truncated pixel data to be rejected")
	}
}
