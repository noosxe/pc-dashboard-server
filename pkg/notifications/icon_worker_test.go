package notifications

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary act as the SVG renderer, as the daemon does.
func TestMain(m *testing.M) {
	if slices.Equal(os.Args[1:], SVGWorkerArgs) {
		if err := RunSVGWorker(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	// The race detector otherwise delays the exit of every child by a second.
	os.Setenv("GORACE", "atexit_sleep_ms=0")
	os.Exit(m.Run())
}

func TestWorker_HostileSVGsOnlyCostTheIcon(t *testing.T) {
	const open = `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="48" height="48">`
	for name, body := range map[string]string{
		// Unbounded recursion in the renderer: a fatal stack overflow.
		"self-referencing use": `<defs><g id="a"><use xlink:href="#a"/><rect width="4" height="4"/></g></defs><use xlink:href="#a"/>`,
		// Hundreds of millions of dashes: runs practically forever.
		"huge dashed stroke": `<circle cx="24" cy="24" r="1e8" stroke="#000" stroke-width="1e8" fill="none" stroke-dasharray="1 1"/>`,
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			_, err := renderSVG([]byte(open + body + `</svg>`))
			if err == nil {
				t.Error("expected rendering to fail")
			}
			t.Log(err)
			if took := time.Since(start); took > svgTimeout+3*time.Second {
				t.Errorf("rendering took %v", took)
			}
		})
	}

	// The process survived and still renders.
	if _, err := renderSVG([]byte(redSVG)); err != nil {
		t.Fatalf("valid SVG failed afterwards: %v", err)
	}
}

func TestWorker_DoesNotNest(t *testing.T) {
	t.Setenv(svgWorkerEnv, "1")
	if _, err := renderSVG([]byte(redSVG)); err == nil {
		t.Error("a renderer must not start another renderer")
	}
}

func TestWorker_OutputIsCapped(t *testing.T) {
	b := &limitedBuffer{max: 4}
	if _, err := b.ReadFrom(strings.NewReader("12345")); err == nil || b.Len() > 4 {
		t.Error("limit bypassed")
	}
	if _, err := b.Write([]byte("12345")); err == nil {
		t.Error("expected the write to fail")
	}
}
