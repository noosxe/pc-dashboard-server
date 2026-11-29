package notifications

import (
	"context"
	"fmt"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func TestLimits_PixelCount(t *testing.T) {
	if !validDimensions(3840, 2160) {
		t.Error("a 4K screenshot should be accepted")
	}
	if validDimensions(4096, 4096) {
		t.Error("4096x4096 exceeds the pixel budget")
	}
	// The header alone is enough to refuse it.
	if extractFile(t, "square.png", pngBytes(t, 4096, red)) != "" {
		t.Error("decoded an image beyond the pixel budget")
	}
}

func TestLimits_FIFOIsNotOpenedBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "icon.png")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skip("cannot create a FIFO:", err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := openRegular(path) // would block forever without O_NONBLOCK
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("accepted a FIFO")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("open blocked on a FIFO")
	}
}

func TestLimits_CandidatesPerName(t *testing.T) {
	data := t.TempDir()
	// More undecodable candidates than are tried, then a good one in pixmaps.
	icons := filepath.Join(data, "icons")
	writeFile(t, filepath.Join(icons, "A", "index.theme"), []byte("[Icon Theme]\nInherits=B\n"))
	for _, theme := range []string{"A", "B", "hicolor"} {
		for size := range 3 {
			writeFile(t, filepath.Join(icons, theme, fmt.Sprintf("%dx%d", 96+size, 96+size), "apps", "app.png"), []byte("junk"))
		}
	}
	writeFile(t, filepath.Join(data, "pixmaps", "app.png"), pngBytes(t, 96, red))
	e := NewIconExtractor(testLogger(), WithDataDirs(data), WithConfigHome(t.TempDir()), WithIconTheme("A"))

	if got := len(e.lookup.themed("app")); got <= maxCandidates {
		t.Fatalf("only %d candidates, the test needs more than %d", got, maxCandidates)
	}
	if e.Extract("", "app", nil) != "" {
		t.Error("tried more candidates than the limit")
	}
}

func TestLimits_ConcurrentExtractions(t *testing.T) {
	m := &DbusNotificationManager{
		extractor: testExtractor(t, t.TempDir()),
		slots:     make(chan struct{}, 1),
	}
	hints := map[string]dbus.Variant{}
	if _, ok := m.extractIcon(context.Background(), "", "", hints); !ok || len(m.slots) != 0 {
		t.Fatal("expected the slot to be taken and returned")
	}

	m.slots <- struct{}{} // all slots busy
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, ok := m.extractIcon(ctx, "", "", hints); ok {
		t.Error("extracted without a free slot")
	}
}
