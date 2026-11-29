package notifications

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const redSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 48 48">
<rect x="0" y="0" width="48" height="48" fill="#ff0000"/></svg>`

// noisePNG is incompressible, so its file is larger than the pass-through limit.
func noisePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewPCG(1, 2))
	for i := range img.Pix {
		img.Pix[i] = byte(r.Uint32())
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func extractFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	writeFile(t, path, data)
	return NewIconExtractor(testLogger()).ExtractFromPath(path)
}

func TestImage_SVGIsRasterized(t *testing.T) {
	uri := extractFile(t, "icon.svg", []byte(redSVG))
	if !strings.HasPrefix(uri, "data:image/png;base64,") {
		t.Fatalf("expected a PNG data URI, got %.40q", uri)
	}
	assertIcon(t, uri, red, 96)
}

func TestImage_SVGViewBoxOriginAndAspect(t *testing.T) {
	svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="100 200 40 20">
<rect x="100" y="200" width="40" height="20" fill="#0000ff"/></svg>`
	img := decodeResult(t, extractFile(t, "icon.svg", []byte(svg)))
	if b := img.Bounds(); b.Dx() != 96 || b.Dy() != 48 {
		t.Fatalf("size = %v, want 96x48", b)
	}
	for _, p := range []image.Point{{1, 1}, {94, 46}} {
		if got := color.NRGBAModel.Convert(img.At(p.X, p.Y)); got != blue {
			t.Errorf("pixel %v = %v, want blue", p, got)
		}
	}
}

func TestImage_UnrenderableSVGFallsBackToNextCandidate(t *testing.T) {
	data := t.TempDir()
	icons := filepath.Join(data, "icons", "hicolor")
	writeFile(t, filepath.Join(icons, "scalable", "apps", "app.svg"), []byte("<svg broken"))
	writeFile(t, filepath.Join(icons, "64x64", "apps", "app.svg"),
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 8 8"></svg>`)) // renders nothing
	writeFile(t, filepath.Join(icons, "32x32", "apps", "app.png"), pngBytes(t, 32, green))

	assertIcon(t, testExtractor(t, data).Extract("", "app", nil), green, 32)
}

func TestImage_LargeFilesAreDownscaled(t *testing.T) {
	noise := noisePNG(t, 400, 200)
	if len(noise) <= maxPayloadBytes {
		t.Fatalf("test image is only %d bytes", len(noise))
	}
	if b := decodeResult(t, extractFile(t, "shot.png", noise)).Bounds(); b.Dx() != 96 || b.Dy() != 48 {
		t.Errorf("size = %v, want 96x48", b)
	}

	// Few bytes but many pixels.
	assertIcon(t, extractFile(t, "big.png", pngBytes(t, 1024, red)), red, 96)
}

func TestImage_FormatFromContent(t *testing.T) {
	var jpg, gf bytes.Buffer
	img := image.NewPaletted(image.Rect(0, 0, 8, 8), color.Palette{red})
	if err := jpeg.Encode(&jpg, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := gif.Encode(&gf, img, nil); err != nil {
		t.Fatal(err)
	}

	if uri := extractFile(t, "photo.png", jpg.Bytes()); !strings.HasPrefix(uri, "data:image/jpeg;") {
		t.Errorf("JPEG content labelled %.30q", uri)
	}
	if uri := extractFile(t, "anim.gif", gf.Bytes()); !strings.HasPrefix(uri, "data:image/png;") {
		t.Errorf("GIF not converted to PNG: %.30q", uri)
	}
}

func TestImage_InputLimits(t *testing.T) {
	oversized := append(pngBytes(t, 8, red), make([]byte, maxInputBytes)...)
	if extractFile(t, "huge.png", oversized) != "" {
		t.Error("accepted a file beyond the input size limit")
	}
	var wide bytes.Buffer
	if err := png.Encode(&wide, image.NewGray(image.Rect(0, 0, maxInputSide+1, 1))); err != nil {
		t.Fatal(err)
	}
	if extractFile(t, "wide.png", wide.Bytes()) != "" {
		t.Error("accepted an image beyond the dimension limit")
	}
	if NewIconExtractor(testLogger()).ExtractFromPath(t.TempDir()) != "" {
		t.Error("accepted a directory")
	}
}

func TestImage_PercentEncodedFileURI(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my icons")
	writeFile(t, filepath.Join(dir, "a#1.png"), pngBytes(t, 8, red))
	e := NewIconExtractor(testLogger())

	encoded := "file://" + strings.NewReplacer(" ", "%20", "#", "%23").Replace(filepath.Join(dir, "a#1.png"))
	assertIcon(t, e.ExtractFromPath(encoded), red, 8)
	assertIcon(t, e.ExtractFromPath("file://"+filepath.Join(dir, "a#1.png")), red, 8) // unencoded
}

func TestImage_ReusedPathIsNotStale(t *testing.T) {
	path := filepath.Join(t.TempDir(), "avatar.png")
	e := NewIconExtractor(testLogger())

	writeFile(t, path, pngBytes(t, 8, red))
	assertIcon(t, e.ExtractFromPath(path), red, 8)

	writeFile(t, path, pngBytes(t, 8, blue))
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	assertIcon(t, e.ExtractFromPath(path), blue, 8)
}

func TestImage_SVGRepeatedArcs(t *testing.T) {
	// Two arcs in one command: a large circle's left half, then a tiny step.
	// Reusing the first arc's parameters for the second paints far outside.
	svg := `<svg xmlns="http://www.w3.org/2000/svg" width="48" height="48">
<path fill="#ff0000" d="M 24,4 A 20,20 0 0 0 4,24 20,20 0 0 0 4.0215,24.582 20,20 0 0 1 24,5 Z"/></svg>`
	img := decodeResult(t, extractFile(t, "arcs.svg", []byte(svg)))
	for _, p := range []image.Point{{2, 2}, {48, 48}, {90, 90}} {
		if _, _, _, a := img.At(p.X, p.Y).RGBA(); a != 0 {
			t.Errorf("pixel %v painted outside the shape", p)
		}
	}
}

func TestImage_SVGCurrentColor(t *testing.T) {
	svg := `<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24">
<defs><style type="text/css">.ColorScheme-Text { color:#0000ff; }</style></defs>
<rect class="ColorScheme-Text" style="fill:currentColor" x="0" y="0" width="24" height="24"/></svg>`
	assertIcon(t, extractFile(t, "symbolic.svg", []byte(svg)), blue, 96)
}
