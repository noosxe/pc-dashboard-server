package notifications

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// This file resolves icon names and desktop entries to files, following the XDG
// base directory, desktop entry and icon theme specifications.

const (
	defaultIconTheme = "hicolor"
	targetIconSize   = 96

	lookupCacheTTL     = 5 * time.Minute
	settingsCacheTTL   = 30 * time.Second
	maxLookupCacheSize = 512
	maxThemeCacheSize  = 64

	maxThemeChain          = 16
	maxCandidatesPerSource = 3
	maxDesktopFileSize     = 256 << 10
	maxIniFileSize         = 4 << 20
)

// iconLookup holds the search locations and the caches built from them. No lock
// is held while reading the disk; concurrent callers share work through the
// flight groups.
type iconLookup struct {
	dataDirs      []string // XDG data directories, highest priority first
	userIconDir   string   // legacy $HOME/.icons
	configHome    string
	fallbackTheme string

	names      *cache[[]string] // theme + name -> candidate files, possibly none
	themes     *cache[*iconTheme]
	settings   *cache[string] // the configured theme
	desktops   atomic.Pointer[desktopIndex]
	nameCalls  flightGroup[[]string]
	themeCalls flightGroup[*iconTheme]
	indexCalls flightGroup[*desktopIndex]
}

// Option customizes an IconExtractor.
type Option func(*IconExtractor)

// WithDataDirs replaces the XDG data directories, highest priority first.
func WithDataDirs(dirs ...string) Option {
	return func(e *IconExtractor) {
		e.lookup.dataDirs = dirs
		e.lookup.userIconDir = ""
	}
}

// WithConfigHome replaces $XDG_CONFIG_HOME, where the GTK icon theme setting is read.
func WithConfigHome(dir string) Option {
	return func(e *IconExtractor) { e.lookup.configHome = dir }
}

// WithIconTheme sets the icon theme used when the GTK settings do not name one.
func WithIconTheme(name string) Option {
	return func(e *IconExtractor) { e.lookup.fallbackTheme = name }
}

// newIconLookup reads the search locations from the environment.
func newIconLookup() *iconLookup {
	home, _ := os.UserHomeDir()
	underHome := func(rel string) string {
		if home == "" {
			return ""
		}
		return filepath.Join(home, rel)
	}
	// The specification requires relative paths in these variables to be ignored.
	envDir := func(key, fallback string) string {
		if v := os.Getenv(key); filepath.IsAbs(v) {
			return v
		}
		return fallback
	}

	dataDirs := os.Getenv("XDG_DATA_DIRS")
	if dataDirs == "" {
		dataDirs = "/usr/local/share:/usr/share"
	}

	var dirs []string
	for _, d := range append([]string{envDir("XDG_DATA_HOME", underHome(".local/share"))}, filepath.SplitList(dataDirs)...) {
		if filepath.IsAbs(d) && !slices.Contains(dirs, filepath.Clean(d)) {
			dirs = append(dirs, filepath.Clean(d))
		}
	}

	return &iconLookup{
		dataDirs:    dirs,
		userIconDir: underHome(".icons"),
		configHome:  envDir("XDG_CONFIG_HOME", underHome(".config")),
		names:       newCache[[]string](maxLookupCacheSize, lookupCacheTTL),
		themes:      newCache[*iconTheme](maxThemeCacheSize, lookupCacheTTL),
		settings:    newCache[string](1, settingsCacheTTL),
	}
}

func (l *iconLookup) subDirs(name string) []string {
	dirs := make([]string, 0, len(l.dataDirs))
	for _, d := range l.dataDirs {
		dirs = append(dirs, filepath.Join(d, name))
	}
	return dirs
}

func (l *iconLookup) iconBaseDirs() []string {
	dirs := l.subDirs("icons")
	if l.userIconDir != "" {
		dirs = append([]string{l.userIconDir}, dirs...)
	}
	return dirs
}

// currentTheme returns the user's configured icon theme.
func (l *iconLookup) currentTheme() string {
	if theme, ok := l.settings.get(""); ok {
		return theme
	}
	theme := l.readTheme()
	l.settings.put("", theme)
	return theme
}

func (l *iconLookup) readTheme() string {
	if l.configHome != "" {
		settings := parseIni(filepath.Join(l.configHome, "gtk-3.0", "settings.ini"), maxIniFileSize)
		if name := strings.Trim(settings["Settings"]["gtk-icon-theme-name"], `"'`); safeName(name) {
			return name
		}
	}
	if safeName(l.fallbackTheme) {
		return l.fallbackTheme
	}
	return defaultIconTheme
}

// safeName reports whether s can be used as a single path element.
func safeName(s string) bool {
	return s != "" && s != "." && s != ".." && len(s) <= 255 && !strings.ContainsAny(s, "/\\\x00")
}

// themed returns the files for an icon name, best first. Several are returned so
// that the caller can move on when one cannot be decoded.
func (l *iconLookup) themed(name string) []string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".svg", ".xpm":
		name = name[:len(name)-4]
	}
	if !safeName(name) {
		return nil
	}

	theme := l.currentTheme()
	key := theme + "\x00" + name
	if paths, ok := l.names.get(key); ok {
		return paths
	}
	return l.nameCalls.do(key, func() []string {
		if paths, ok := l.names.get(key); ok {
			return paths
		}
		paths := l.search(theme, name)
		l.names.put(key, paths)
		return paths
	})
}

// search looks a name up on disk.
func (l *iconLookup) search(theme, name string) []string {
	var paths []string
	for _, t := range l.themeChain(theme) {
		paths = append(paths, findInTheme(t, name)...)
	}

	// Unthemed icons.
	var flat []string
	for _, dir := range append(l.iconBaseDirs(), l.subDirs("pixmaps")...) {
		for _, ext := range []string{".png", ".svg"} {
			if p := filepath.Join(dir, name+ext); isRegularFile(p) {
				flat = append(flat, p)
			}
		}
	}
	return append(paths, flat[:min(len(flat), maxCandidatesPerSource)]...)
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// iconTheme is a theme's layout as described by its index.theme.
type iconTheme struct {
	inherits []string
	dirs     []themeDir // only the directories that exist
}

type themeDir struct {
	path string
	size int // nominal size in pixels, including the scale factor
}

// themeChain lists the theme, its ancestors depth first, and finally hicolor.
func (l *iconLookup) themeChain(name string) []*iconTheme {
	var chain []*iconTheme
	seen := map[string]bool{defaultIconTheme: true}

	var visit func(string)
	visit = func(n string) {
		if seen[n] || !safeName(n) || len(seen) > maxThemeChain {
			return
		}
		seen[n] = true
		t := l.theme(n)
		chain = append(chain, t)
		for _, parent := range t.inherits {
			visit(parent)
		}
	}
	visit(name)

	return append(chain, l.theme(defaultIconTheme))
}

func (l *iconLookup) theme(name string) *iconTheme {
	if t, ok := l.themes.get(name); ok {
		return t
	}
	return l.themeCalls.do(name, func() *iconTheme {
		if t, ok := l.themes.get(name); ok {
			return t
		}
		t := l.loadTheme(name)
		l.themes.put(name, t)
		return t
	})
}

func (l *iconLookup) loadTheme(name string) *iconTheme {
	theme := &iconTheme{}
	var roots []string
	var index map[string]map[string]string
	for _, base := range l.iconBaseDirs() {
		root := filepath.Join(base, name)
		if !isDir(root) {
			continue
		}
		roots = append(roots, root)
		// The first index.theme describes the directories of every root.
		if index == nil {
			if sections := parseIni(filepath.Join(root, "index.theme"), maxIniFileSize); sections["Icon Theme"] != nil {
				index = sections
			}
		}
	}

	var declared []themeDir // relative to the roots
	if index != nil {
		header := index["Icon Theme"]
		theme.inherits = splitList(header["Inherits"])
		for _, dir := range append(splitList(header["Directories"]), splitList(header["ScaledDirectories"])...) {
			if section := index[dir]; section != nil && filepath.IsLocal(dir) {
				declared = append(declared, themeDir{path: dir, size: nominalSize(section)})
			}
		}
	} else {
		declared = scanThemeDirs(roots)
	}

	// Themes declare far more directories than are installed, so checking once
	// here saves looking for every name in all of them.
	for _, dir := range declared {
		for _, root := range roots {
			if path := filepath.Join(root, dir.path); isDir(path) {
				theme.dirs = append(theme.dirs, themeDir{path: path, size: dir.size})
			}
		}
	}
	return theme
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// nominalSize is the pixel size a theme directory offers, as close to the target
// as a scalable directory allows.
func nominalSize(section map[string]string) int {
	number := func(key string, fallback int) int {
		if n, err := strconv.Atoi(section[key]); err == nil && n > 0 {
			return n
		}
		return fallback
	}
	size := number("Size", 48)
	scale := number("Scale", 1)
	if section["Type"] == "Scalable" {
		low := number("MinSize", size) * scale
		high := number("MaxSize", size) * scale
		return max(low, min(high, targetIconSize))
	}
	return size * scale
}

// scanThemeDirs covers themes without an index.theme, reading sizes from the
// conventional <size>/<context> layout.
func scanThemeDirs(roots []string) []themeDir {
	var dirs []themeDir
	seen := make(map[string]bool)
	for _, root := range roots {
		matches, err := filepath.Glob(filepath.Join(root, "*", "*"))
		if err != nil {
			continue
		}
		for _, match := range matches {
			rel, err := filepath.Rel(root, match)
			if err != nil || seen[rel] {
				continue
			}
			seen[rel] = true
			sizeName, _, _ := strings.Cut(rel, string(filepath.Separator))
			size := targetIconSize // "scalable" and unknown layouts
			base, scale, _ := strings.Cut(sizeName, "@")
			width, _, _ := strings.Cut(base, "x")
			if n, err := strconv.Atoi(width); err == nil {
				size = n
				if s, err := strconv.Atoi(strings.TrimSuffix(scale, "x")); err == nil {
					size *= s
				}
			}
			dirs = append(dirs, themeDir{path: rel, size: size})
		}
	}
	return dirs
}

// iconRank orders candidates within one theme; lower is better. A PNG slightly
// above the target is ideal, a reasonably detailed SVG beats a small or huge PNG,
// and tiny variants (often simplified drawings) come last.
func iconRank(svg bool, size int) int {
	var tier int
	switch {
	case svg && size >= 48:
		tier = 3
	case svg:
		tier = 5
	case size >= targetIconSize && size <= 128:
		tier = 0
	case size > 128 && size <= 256:
		tier = 1
	case size >= 72 && size < targetIconSize:
		tier = 2
	case size >= 48:
		tier = 4
	default:
		tier = 6
	}
	distance := size - targetIconSize
	if distance < 0 {
		distance = -distance
	}
	return tier*10000 + min(distance, 9999)
}

func findInTheme(theme *iconTheme, name string) []string {
	type candidate struct {
		path string
		rank int
	}
	var found []candidate
	for _, dir := range theme.dirs {
		for _, ext := range []string{".png", ".svg"} {
			path := filepath.Join(dir.path, name+ext)
			if isRegularFile(path) {
				found = append(found, candidate{path, iconRank(ext == ".svg", dir.size)})
			}
		}
	}
	slices.SortStableFunc(found, func(a, b candidate) int { return a.rank - b.rank })

	var paths []string
	for _, c := range found[:min(len(found), maxCandidatesPerSource)] {
		paths = append(paths, c.path)
	}
	return paths
}

// desktopIndex maps the ways a sender can identify itself to an Icon= value.
type desktopIndex struct {
	byID, byLowerID, byWMClass, byName map[string]string
	expires                            time.Time
}

// desktopIndex returns the current index, rebuilding it when it has expired.
func (l *iconLookup) desktopIndex() *desktopIndex {
	fresh := func() *desktopIndex {
		if index := l.desktops.Load(); index != nil && time.Now().Before(index.expires) {
			return index
		}
		return nil
	}
	if index := fresh(); index != nil {
		return index
	}
	return l.indexCalls.do("", func() *desktopIndex {
		if index := fresh(); index != nil {
			return index
		}
		index := buildDesktopIndex(l.subDirs("applications"))
		l.desktops.Store(index)
		return index
	})
}

// desktopIcon returns the Icon= value for a desktop entry ID or application
// name, matching the file name, then StartupWMClass, then Name.
func (l *iconLookup) desktopIcon(query string) string {
	if query == "" {
		return ""
	}

	index := l.desktopIndex()
	for _, q := range idForms(query) {
		if icon := index.byID[q]; icon != "" {
			return icon
		}
		lower := strings.ToLower(q)
		for _, m := range []map[string]string{index.byLowerID, index.byWMClass, index.byName} {
			if icon := m[lower]; icon != "" {
				return icon
			}
		}
	}
	return ""
}

// idForms returns an ID as given and, for senders that pass the file name,
// without the ".desktop" suffix. Some IDs, such as org.telegram.desktop, end in
// ".desktop" themselves, so the form as given comes first.
func idForms(id string) []string {
	if trimmed, ok := strings.CutSuffix(id, ".desktop"); ok {
		return []string{id, trimmed}
	}
	return []string{id}
}

func buildDesktopIndex(dirs []string) *desktopIndex {
	index := &desktopIndex{
		byID:      make(map[string]string),
		byLowerID: make(map[string]string),
		byWMClass: make(map[string]string),
		byName:    make(map[string]string),
		expires:   time.Now().Add(lookupCacheTTL),
	}
	setFirst := func(m map[string]string, key, icon string) {
		if key != "" && m[key] == "" {
			m[key] = icon
		}
	}

	seen := make(map[string]bool)
	add := func(path, id string) {
		// An entry shadows same-ID entries in lower priority directories.
		if seen[id] {
			return
		}
		seen[id] = true
		entry := parseIni(path, maxDesktopFileSize)["Desktop Entry"]
		icon := entry["Icon"]
		if icon == "" || entry["Hidden"] == "true" {
			return
		}
		setFirst(index.byID, id, icon)
		setFirst(index.byLowerID, strings.ToLower(id), icon)
		setFirst(index.byWMClass, strings.ToLower(entry["StartupWMClass"]), icon)
		setFirst(index.byName, strings.ToLower(entry["Name"]), icon)
	}

	for _, dir := range dirs {
		// Entries one directory down have IDs of the form <subdir>-<name>.
		for _, pattern := range []string{"*.desktop", filepath.Join("*", "*.desktop")} {
			matches, err := filepath.Glob(filepath.Join(dir, pattern))
			if err != nil {
				continue
			}
			for _, path := range matches {
				rel, err := filepath.Rel(dir, path)
				if err != nil {
					continue
				}
				id := strings.ReplaceAll(strings.TrimSuffix(rel, ".desktop"), string(filepath.Separator), "-")
				add(path, id)
			}
		}
	}
	return index
}

// parseIni reads a desktop-entry style file into section -> key -> value. It
// returns an empty result for missing, irregular or oversized files.
func parseIni(path string, maxSize int64) map[string]map[string]string {
	sections := make(map[string]map[string]string)

	file, info, err := openRegular(path)
	if err != nil {
		return sections
	}
	defer file.Close()
	if info.Size() > maxSize {
		return sections
	}

	var section map[string]string
	scanner := bufio.NewScanner(io.LimitReader(file, maxSize))
	scanner.Buffer(nil, 1<<20) // index.theme directory lists are long lines
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			name := line[1 : len(line)-1]
			if sections[name] == nil {
				sections[name] = make(map[string]string)
			}
			section = sections[name]
			continue
		}
		if section == nil || strings.HasPrefix(line, "#") {
			continue
		}
		if key, value, ok := strings.Cut(line, "="); ok {
			section[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return sections
}

func splitList(value string) []string {
	var out []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}
