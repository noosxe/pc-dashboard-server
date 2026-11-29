package notifications

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// pngBytes returns a solid square, so tests can tell icons apart by colour and size.
func pngBytes(t *testing.T, size int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

var (
	red   = color.NRGBA{R: 255, A: 255}
	green = color.NRGBA{G: 255, A: 255}
	blue  = color.NRGBA{B: 255, A: 255}
)

func decodeResult(t *testing.T, uri string) image.Image {
	t.Helper()
	_, body, ok := strings.Cut(uri, ";base64,")
	if !ok {
		t.Fatalf("not a base64 data URI: %q", uri)
	}
	data, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		t.Fatal(err)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func assertIcon(t *testing.T, uri string, c color.NRGBA, size int) {
	t.Helper()
	if uri == "" {
		t.Fatal("expected an icon, got none")
	}
	img := decodeResult(t, uri)
	if got := img.Bounds().Dx(); got != size {
		t.Errorf("width = %d, want %d", got, size)
	}
	got := color.NRGBAModel.Convert(img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2))
	if got != c {
		t.Errorf("colour = %v, want %v", got, c)
	}
}

func testExtractor(t *testing.T, dataDirs ...string) *IconExtractor {
	t.Helper()
	return NewIconExtractor(testLogger(), WithDataDirs(dataDirs...), WithConfigHome(t.TempDir()))
}

func TestLookup_DirsFromEnvironment(t *testing.T) {
	home, first, second, config := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("XDG_DATA_HOME", home)
	t.Setenv("XDG_DATA_DIRS", first+":relative/ignored:"+second)
	t.Setenv("XDG_CONFIG_HOME", config)

	writeFile(t, filepath.Join(second, "applications", "player.desktop"),
		[]byte("[Desktop Entry]\nName=Player\nIcon=player-icon\n"))
	writeFile(t, filepath.Join(first, "pixmaps", "player-icon.png"), pngBytes(t, 96, red))

	e := NewIconExtractor(testLogger())
	if want := []string{home, first, second}; strings.Join(e.lookup.dataDirs, ":") != strings.Join(want, ":") {
		t.Errorf("data dirs = %v, want %v", e.lookup.dataDirs, want)
	}
	assertIcon(t, e.Extract("player", "", nil), red, 96)
}

func TestLookup_DefaultDirs(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_DATA_DIRS", "")
	t.Setenv("HOME", "/home/someone")

	got := strings.Join(newIconLookup().dataDirs, ":")
	if want := "/home/someone/.local/share:/usr/local/share:/usr/share"; got != want {
		t.Errorf("data dirs = %q, want %q", got, want)
	}
}

func TestLookup_ImagePathThemedNameAndOrder(t *testing.T) {
	data := t.TempDir()
	apps := filepath.Join(data, "icons", "hicolor", "96x96", "apps")
	writeFile(t, filepath.Join(apps, "from-image-path.png"), pngBytes(t, 96, green))
	writeFile(t, filepath.Join(apps, "from-app-icon.png"), pngBytes(t, 96, blue))
	e := testExtractor(t, data)

	hints := map[string]dbus.Variant{"image-path": dbus.MakeVariant("from-image-path")}
	assertIcon(t, e.Extract("", "from-app-icon", hints), green, 96)
	assertIcon(t, e.Extract("", "from-app-icon", nil), blue, 96)

	hints["image-data"] = dbus.MakeVariant([]interface{}{
		int32(1), int32(1), int32(3), false, int32(8), int32(3), []byte{255, 0, 0},
	})
	assertIcon(t, e.Extract("", "from-app-icon", hints), red, 1)

	// icon_data is deprecated and ranks below app_icon.
	deprecated := map[string]dbus.Variant{"icon_data": hints["image-data"]}
	assertIcon(t, e.Extract("", "from-app-icon", deprecated), blue, 96)
}

func TestLookup_DesktopEntryMatching(t *testing.T) {
	data := t.TempDir()
	apps := filepath.Join(data, "applications")
	icons := filepath.Join(data, "pixmaps")
	entry := func(file, name, wmClass, icon string, c color.NRGBA) {
		writeFile(t, filepath.Join(apps, file), []byte("[Desktop Entry]\nName="+name+
			"\nStartupWMClass="+wmClass+"\nIcon="+icon+"\n"))
		writeFile(t, filepath.Join(icons, icon+".png"), pngBytes(t, 96, c))
	}
	entry("org.example.Chat.desktop", "Example Chat", "ExampleChatWindow", "chat", red)
	entry("code-helper.desktop", "Helper", "", "helper", green)
	entry("kde/viewer.desktop", "Viewer", "", "viewer", blue)
	e := testExtractor(t, data)

	hint := map[string]dbus.Variant{"desktop-entry": dbus.MakeVariant("org.example.Chat")}
	assertIcon(t, e.Extract("Helper", "", hint), red, 96) // desktop-entry beats appName
	assertIcon(t, e.Extract("org.example.chat", "", nil), red, 96)
	assertIcon(t, e.Extract("examplechatwindow", "", nil), red, 96)
	assertIcon(t, e.Extract("EXAMPLE CHAT", "", nil), red, 96)
	assertIcon(t, e.Extract("kde-viewer", "", nil), blue, 96)

	// A substring of a file name must not select that application.
	if got := e.Extract("code", "", nil); got != "" {
		t.Error("substring match picked an unrelated desktop entry")
	}
}

func TestLookup_DesktopEntryShadowing(t *testing.T) {
	user, system := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(user, "applications", "app.desktop"), []byte("[Desktop Entry]\nIcon=mine\n"))
	writeFile(t, filepath.Join(system, "applications", "app.desktop"), []byte("[Desktop Entry]\nIcon=theirs\n"))
	writeFile(t, filepath.Join(system, "pixmaps", "mine.png"), pngBytes(t, 96, red))
	writeFile(t, filepath.Join(system, "pixmaps", "theirs.png"), pngBytes(t, 96, blue))

	assertIcon(t, testExtractor(t, user, system).Extract("app", "", nil), red, 96)
}

func TestLookup_ThemeInheritanceContextsAndSizes(t *testing.T) {
	data, config := t.TempDir(), t.TempDir()
	icons := filepath.Join(data, "icons")
	writeFile(t, filepath.Join(config, "gtk-3.0", "settings.ini"),
		[]byte("[Settings]\ngtk-icon-theme-name=Child\n"))
	writeFile(t, filepath.Join(icons, "Child", "index.theme"), []byte(
		"[Icon Theme]\nName=Child\nInherits=Parent,hicolor\nDirectories=status/16,status/96,status/512\n"+
			"[status/16]\nSize=16\n[status/96]\nSize=96\n[status/512]\nSize=512\n"))
	writeFile(t, filepath.Join(icons, "Parent", "index.theme"), []byte(
		"[Icon Theme]\nName=Parent\nDirectories=devices/64\nScaledDirectories=devices/64@2x\n"+
			"[devices/64]\nSize=64\n[devices/64@2x]\nSize=64\nScale=2\n"))

	writeFile(t, filepath.Join(icons, "Child", "status", "16", "alert.png"), pngBytes(t, 16, green))
	writeFile(t, filepath.Join(icons, "Child", "status", "96", "alert.png"), pngBytes(t, 96, red))
	writeFile(t, filepath.Join(icons, "Child", "status", "512", "alert.png"), pngBytes(t, 200, green))
	writeFile(t, filepath.Join(icons, "Parent", "devices", "64", "headset.png"), pngBytes(t, 64, green))
	writeFile(t, filepath.Join(icons, "Parent", "devices", "64@2x", "headset.png"), pngBytes(t, 128, blue))
	writeFile(t, filepath.Join(icons, "hicolor", "48x48", "apps", "only-hicolor.png"), pngBytes(t, 48, red))
	writeFile(t, filepath.Join(icons, "hicolor", "96x96", "apps", "alert.png"), pngBytes(t, 96, blue))
	writeFile(t, filepath.Join(icons, "Unrelated", "96x96", "apps", "stray.png"), pngBytes(t, 96, blue))

	e := NewIconExtractor(testLogger(), WithDataDirs(data), WithConfigHome(config))
	assertIcon(t, e.Extract("", "alert", nil), red, 96)        // configured theme, best size
	assertIcon(t, e.Extract("", "headset", nil), blue, 128)    // inherited theme, scaled directory
	assertIcon(t, e.Extract("", "only-hicolor", nil), red, 48) // hicolor without index.theme
	if e.Extract("", "stray", nil) != "" {
		t.Error("resolved an icon from a theme outside the chain")
	}
}

func TestLookup_FallbackThemeAndNegativeCache(t *testing.T) {
	data := t.TempDir()
	writeFile(t, filepath.Join(data, "icons", "Chosen", "96x96", "apps", "app.png"), pngBytes(t, 96, red))

	e := NewIconExtractor(testLogger(), WithDataDirs(data), WithConfigHome(t.TempDir()), WithIconTheme("Chosen"))
	assertIcon(t, e.Extract("", "app", nil), red, 96)

	if e.Extract("", "later", nil) != "" {
		t.Fatal("expected no icon")
	}
	writeFile(t, filepath.Join(data, "pixmaps", "later.png"), pngBytes(t, 96, red))
	if e.Extract("", "later", nil) != "" {
		t.Error("expected the miss to be cached")
	}
}

func TestLookup_RejectsPathLikeNames(t *testing.T) {
	data := t.TempDir()
	writeFile(t, filepath.Join(data, "secret.png"), pngBytes(t, 96, red))
	writeFile(t, filepath.Join(data, "icons", "keep"), nil)
	e := testExtractor(t, data)

	for _, name := range []string{"../secret", "..", "sub/icon", "https://example.com/a.png"} {
		if got := e.lookup.themed(name); got != nil {
			t.Errorf("themed(%q) = %v, want nothing", name, got)
		}
	}
}

func TestLookup_DesktopEntryIDEndingInDesktop(t *testing.T) {
	data := t.TempDir()
	writeFile(t, filepath.Join(data, "applications", "org.example.desktop.desktop"),
		[]byte("[Desktop Entry]\nIcon=chat\n"))
	writeFile(t, filepath.Join(data, "applications", "plain.desktop"), []byte("[Desktop Entry]\nIcon=plain\n"))
	writeFile(t, filepath.Join(data, "pixmaps", "chat.png"), pngBytes(t, 96, red))
	writeFile(t, filepath.Join(data, "pixmaps", "plain.png"), pngBytes(t, 96, green))
	writeFile(t, filepath.Join(data, "pixmaps", "org.icononly.desktop.png"), pngBytes(t, 96, blue))
	e := testExtractor(t, data)

	hint := func(id string) map[string]dbus.Variant {
		return map[string]dbus.Variant{"desktop-entry": dbus.MakeVariant(id)}
	}
	assertIcon(t, e.Extract("", "", hint("org.example.desktop")), red, 96)
	assertIcon(t, e.Extract("", "", hint("plain.desktop")), green, 96)
	assertIcon(t, e.Extract("", "", hint("org.icononly.desktop")), blue, 96) // no entry installed
}
