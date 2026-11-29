package notifications

import (
	"fmt"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func TestCache_EvictsLeastRecentlyUsed(t *testing.T) {
	c := newCache[int](3, time.Hour)
	for i, k := range []string{"a", "b", "c"} {
		c.put(k, i)
	}
	c.get("a") // now "b" is the least recently used
	c.put("d", 3)

	if len(c.entries) != 3 {
		t.Fatalf("size = %d, want 3", len(c.entries))
	}
	for key, want := range map[string]bool{"a": true, "b": false, "c": true, "d": true} {
		if _, ok := c.get(key); ok != want {
			t.Errorf("get(%q) present = %v, want %v", key, ok, want)
		}
	}
	c.put("a", 9) // replacing an entry evicts nothing
	if v, _ := c.get("a"); v != 9 || len(c.entries) != 3 {
		t.Errorf("a = %d, size = %d", v, len(c.entries))
	}
}

func TestCache_Expiry(t *testing.T) {
	c := newCache[int](2, time.Millisecond)
	c.put("a", 1)
	c.put("b", 2)
	time.Sleep(5 * time.Millisecond)
	if _, ok := c.get("a"); ok {
		t.Error("expired entry returned")
	}
	c.put("c", 3) // expired entries go first
	if len(c.entries) != 1 {
		t.Errorf("size = %d, want 1", len(c.entries))
	}
}

func TestCache_NamesStayBounded(t *testing.T) {
	e := testExtractor(t, t.TempDir())
	for i := range maxLookupCacheSize + 20 {
		e.lookup.themed("missing-" + strconv.Itoa(i))
	}
	if got := len(e.lookup.names.entries); got != maxLookupCacheSize {
		t.Errorf("names cached = %d, want %d", got, maxLookupCacheSize)
	}
}

func TestFlightGroup_SharesWork(t *testing.T) {
	var g flightGroup[int]
	var calls atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{})
	var wg sync.WaitGroup

	results := make(chan int, 5)
	wg.Add(1)
	go func() {
		defer wg.Done()
		results <- g.do("k", func() int { calls.Add(1); close(started); <-release; return 7 })
	}()
	<-started
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- g.do("k", func() int { calls.Add(1); <-release; return 7 })
		}()
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(results)

	for v := range results {
		if v != 7 {
			t.Errorf("result = %d", v)
		}
	}
	if calls.Load() != 1 {
		t.Errorf("computed %d times", calls.Load())
	}
}

func TestLookup_InheritsLoopsAndLongChains(t *testing.T) {
	data := t.TempDir()
	icons := filepath.Join(data, "icons")
	theme := func(name, inherits string) {
		writeFile(t, filepath.Join(icons, name, "index.theme"), []byte("[Icon Theme]\nInherits="+inherits+"\n"))
	}
	theme("Self", "Self")
	theme("A", "B")
	theme("B", "A")
	const long = maxThemeChain + 10
	for i := range long {
		theme(fmt.Sprintf("T%d", i), fmt.Sprintf("T%d", i+1))
	}
	writeFile(t, filepath.Join(data, "pixmaps", "app.png"), pngBytes(t, 96, red))

	for name, want := range map[string]int{
		"Self": 2, // itself and hicolor
		"A":    3,
		"T0":   maxThemeChain + 1,
	} {
		e := NewIconExtractor(testLogger(), WithDataDirs(data), WithConfigHome(t.TempDir()), WithIconTheme(name))
		if got := len(e.lookup.themeChain(name)); got != want {
			t.Errorf("chain of %s has %d themes, want %d", name, got, want)
		}
		assertIcon(t, e.Extract("", "app", nil), red, 96)
	}
}

func TestExtract_Concurrent(t *testing.T) {
	data := t.TempDir()
	writeFile(t, filepath.Join(data, "applications", "app.desktop"), []byte("[Desktop Entry]\nName=App\nIcon=app\n"))
	writeFile(t, filepath.Join(data, "icons", "hicolor", "96x96", "apps", "app.png"), pngBytes(t, 96, red))
	writeFile(t, filepath.Join(data, "icons", "hicolor", "scalable", "apps", "vector.svg"), []byte(redSVG))
	e := testExtractor(t, data)

	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var got string
			switch i % 3 {
			case 0:
				got = e.Extract("App", "", nil)
			case 1:
				got = e.Extract("", "vector", nil)
			default:
				got = e.Extract("", "", map[string]dbus.Variant{"image-path": dbus.MakeVariant("app")})
			}
			if got == "" {
				t.Errorf("call %d found no icon", i)
			}
		}()
	}
	wg.Wait()
}
