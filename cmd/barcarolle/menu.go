package main

// The menu a double-click opens: the whole setup for a player, one numbered choice at a time.
// The folder it works in holds tools/ (a repository checkout or a player package, both in the
// repository layout); the player only drops the game files into game-files/.

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"barcarolle-rev/internal/apkpatch"
)

// Python packages the tools need, at the versions they were tested with: rebuild_ui.py relies on UnityPy
// internals, and the tutorial masks it draws come out differently with another Pillow (seen with 13.0).
var pythonPackages = []string{"UnityPy==1.25.4", "Pillow==12.3.0", "pycryptodome==4.7.0", "msgpack==1.2.4"}

// pythonCheck exits 0 when every pinned package is installed at its version.
func pythonCheck() string {
	var pins []string
	for _, p := range pythonPackages {
		n, v, _ := strings.Cut(p, "==")
		pins = append(pins, fmt.Sprintf("(%q, %q)", n, v))
	}
	return "import sys\nfrom importlib.metadata import version\n" +
		"try:\n    sys.exit(0 if all(version(n) == v for n, v in [" + strings.Join(pins, ", ") + "]) else 1)\n" +
		"except Exception:\n    sys.exit(1)\n"
}

const gameActivity = gamePackage + "/com.dmm.asdk.api.ui.DmmMainActivity"

type menu struct {
	root string // folder with tools/; "" for a data folder made by setup (no prepare step)
	l    layout
	in   *bufio.Reader
	adb  *adbTool
}

var errBack = errors.New("back to the menu")

func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// menuRoot finds the folder the menu works in: the repository the program resolves to (pointer file,
// working folder, the folder above build/), else a folder with tools/ next to the program or above it.
func menuRoot() (string, layout) {
	if l := resolve(""); l.kind == "repository" {
		return l.dir, l
	}
	var cands []string
	if exe, err := os.Executable(); err == nil {
		cands = append(cands, filepath.Dir(exe), filepath.Dir(filepath.Dir(exe)))
	}
	if wd, err := os.Getwd(); err == nil {
		cands = append(cands, wd)
	}
	for _, d := range cands {
		if _, err := os.Stat(filepath.Join(d, "tools", "rebuild_ui.py")); err == nil {
			return d, repoLayout(d)
		}
	}
	return "", resolve("")
}

func runMenu() error {
	m := &menu{in: bufio.NewReader(os.Stdin), adb: &adbTool{}}
	m.root, m.l = menuRoot()
	if m.root != "" {
		m.adb.dirs = []string{m.root}
		m.makeGameFilesFolder()
	}
	for {
		fmt.Print("\n==== barcarolle: Grisaia Barcarolle X (personal and preservation use only) ====\n\n")
		m.status()
		fmt.Print(`
  1. Prepare the game files (once; about 10 minutes)
  2. Phone: make the app, install it and copy the game data
  3. Phone: copy missing game data again (if a screen won't open)
  4. Phone: open the admin page
  5. Emulator: make the app and install it, then start the server
  6. Start the server (for the emulator)
  0. Quit

`)
		choice, ok := m.ask("Choose a number: ")
		if !ok {
			return nil
		}
		var err error
		switch strings.TrimSpace(choice) {
		case "1":
			err = m.prepare()
		case "2":
			err = m.phone()
		case "3":
			err = m.phoneAgain()
		case "4":
			err = m.phoneAdmin()
		case "5":
			err = m.emulator()
		case "6":
			err = m.serve()
		case "0", "q", "Q":
			return nil
		default:
			continue
		}
		switch {
		case errors.Is(err, errBack):
		case err != nil:
			fmt.Println("\nERROR:", err)
		}
		if _, ok := m.ask("\nPress Enter to return to the menu."); !ok {
			return nil
		}
	}
}

// ask prints a prompt and reads one line; false at the end of input (window closed, Ctrl+D).
func (m *menu) ask(prompt string) (string, bool) {
	fmt.Print(prompt)
	s, err := m.in.ReadString('\n')
	if err != nil && s == "" {
		return "", false
	}
	return strings.TrimSpace(s), true
}

func (m *menu) yes(prompt string) bool {
	a, ok := m.ask(prompt + " [Y/n] ")
	return ok && (a == "" || strings.EqualFold(a, "y") || strings.EqualFold(a, "yes"))
}

// yesOrNo asks a question whose default is no.
func (m *menu) yesOrNo(prompt string) bool {
	a, ok := m.ask(prompt + " [y/N] ")
	return ok && (strings.EqualFold(a, "y") || strings.EqualFold(a, "yes"))
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func (m *menu) haveGameFiles() bool {
	return exists(m.l.apk) && exists(m.l.master) && exists(m.l.cache)
}

func (m *menu) prepared() bool {
	return m.haveGameFiles() && exists(m.l.deps) && exists(m.l.manifest) &&
		exists(filepath.Join(m.l.rebuilt, "bundles.json"))
}

func (m *menu) status() {
	files := "ready"
	if !m.haveGameFiles() {
		files = "not yet: put them in " + filepath.Join(m.root, "game-files") + " (see the README.txt there), then choose 1"
	}
	prep := "done"
	if !m.prepared() {
		prep = "not yet (choose 1)"
	}
	adb := "found"
	if m.adb.find() != nil {
		adb = "not found (offered for download when needed)"
	}
	m.adb.path = ""
	fmt.Printf("  Folder:      %s\n  Game files:  %s\n  Prepared:    %s\n  adb:         %s\n", m.l.dir, files, prep, adb)
}

const gameFilesReadme = `Your copy of the game goes in this folder:

  - the game app, version 1.23.0 (one .apk file)
  - the game's data, from a phone that played it: the w.dgs.rel.mas and UnityCache folders inside
      Android/data/jp.co.fanzagames.grisaia_barcarolle_x/files
    (about 5 GB)

Then start barcarolle and choose 1. It moves the files from here into the raw folder.

Or leave them where they are: choose 1, and when it asks, drag their folder onto its window.
It copies them itself. (Windows Explorer may refuse to copy UnityCache with "Destination Path Too
Long": its paths are long. The copy made by barcarolle has no such limit.)
Never share these files, or the app barcarolle makes from them.
`

func (m *menu) makeGameFilesFolder() {
	if m.haveGameFiles() {
		return
	}
	dir := filepath.Join(m.root, "game-files")
	if os.MkdirAll(dir, 0o755) == nil && !exists(filepath.Join(dir, "README.txt")) {
		os.WriteFile(filepath.Join(dir, "README.txt"), []byte(strings.ReplaceAll(gameFilesReadme, "\n", lineEnd())), 0o644)
	}
}

func lineEnd() string {
	if runtime.GOOS == "windows" {
		return "\r\n"
	}
	return "\n"
}

// ---------------------------------------------------------------------------- 1. prepare

func (m *menu) prepare() error {
	if m.root == "" {
		return errors.New("this folder has no tools/ folder: use the barcarolle package (or a repository checkout)")
	}
	if err := m.pathTooLong(); err != nil {
		return err
	}
	if err := m.gatherGameFiles(); err != nil {
		return err
	}
	py, err := findPython()
	if err != nil {
		return err
	}
	deps := filepath.Join(m.root, ".pydeps")
	if runtime.GOOS == "windows" {
		deps += "-windows" // never mixed with a Linux .pydeps in the same checkout (WSL)
	}
	env := append(os.Environ(), "PYTHONPATH="+deps, "PYTHONUTF8=1")
	check := exec.Command(py[0], append(py[1:], "-c", pythonCheck())...)
	check.Env = env
	if check.Run() != nil {
		fmt.Printf("\nThe tools need a few Python packages (%s), installed into %s.\n", strings.Join(pythonPackages, ", "), deps)
		if !m.yes("Download them from the Python Package Index (pypi.org) now?") {
			return errBack
		}
		// A fresh folder swapped in afterwards: pip --target over an older install leaves the old versions'
		// metadata behind (the check would then fail forever), and a failed install keeps the old folder.
		fresh := deps + ".new"
		os.RemoveAll(fresh)
		args := append(append(py[1:], "-m", "pip", "install", "--disable-pip-version-check", "--target", fresh), pythonPackages...)
		if err := runShown(m.root, nil, py[0], args...); err != nil {
			os.RemoveAll(fresh)
			return fmt.Errorf("installing the Python packages failed (%v). If pip is missing, install it (on Ubuntu: sudo apt install python3-pip)", err)
		}
		if err := os.RemoveAll(deps); err != nil {
			return err
		}
		if err := os.Rename(fresh, deps); err != nil {
			return err
		}
	}
	steps := []struct {
		what string
		args []string
	}{
		{"Listing the game's bundles", []string{"tools/asset_inventory.py", filepath.Join("raw", "UnityCache", "Shared"), filepath.Join("notes", "asset_inventory.json")}},
		{"Reading which bundles need which (a few minutes the first time)", []string{"tools/bundle_deps.py"}},
		{"Rebuilding the screens the phone never downloaded", []string{"tools/rebuild_ui.py"}},
		{"Writing the asset manifest", []string{"tools/make_manifest.py"}},
	}
	for i, s := range steps {
		fmt.Printf("\n[%d/%d] %s...\n", i+1, len(steps), s.what)
		if err := runShown(m.root, env, py[0], append(py[1:], s.args...)...); err != nil {
			return fmt.Errorf("%s failed: %v", strings.ToLower(s.what[:1])+s.what[1:], err)
		}
	}
	fmt.Println("\nThe game files are prepared. Next: 2 for a phone, or 5 for an emulator.")
	return nil
}

// gameFiles is what a folder holds of the game: .apk files, the master data, the bundle cache.
type gameFiles struct {
	apks          []string
	master, cache string
}

func (g gameFiles) empty() bool { return len(g.apks) == 0 && g.master == "" && g.cache == "" }

// findGameFiles looks for the game's files in dir (at most depth folders down), or takes dir itself when
// it is an .apk file or one of the two folders.
func findGameFiles(dir string, depth int) gameFiles {
	var g gameFiles
	base := strings.Count(filepath.Clean(dir), string(filepath.Separator))
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		switch {
		case d.IsDir() && d.Name() == "w.dgs.rel.mas":
			g.master = p
			return filepath.SkipDir
		case d.IsDir() && d.Name() == "Shared" && filepath.Base(filepath.Dir(p)) == "UnityCache":
			g.cache = p
			return filepath.SkipDir
		case d.IsDir() && d.Name() == "UnityCache" && exists(filepath.Join(p, "Shared")):
			g.cache = filepath.Join(p, "Shared")
			return filepath.SkipDir
		case d.IsDir() && strings.Count(filepath.Clean(p), string(filepath.Separator))-base >= depth:
			return filepath.SkipDir
		case !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".apk"):
			g.apks = append(g.apks, p)
		}
		return nil
	})
	return g
}

func (m *menu) missingGameFiles() []string {
	var out []string
	for _, f := range []struct{ path, what string }{
		{m.l.apk, "the game app (.apk, version 1.23.0)"},
		{m.l.master, "the w.dgs.rel.mas folder"},
		{m.l.cache, "the UnityCache folder"},
	} {
		if !exists(f.path) {
			out = append(out, f.what)
		}
	}
	return out
}

// gatherGameFiles puts the game's files into the raw/ layout the tools read: what the player put in
// game-files/ is moved there (instant on the same disk); anything still missing is copied from a folder
// the player drags onto the window. The program copies itself because Windows Explorer refuses paths
// over 260 characters, and the bundle cache has paths of 126 characters inside UnityCache alone.
func (m *menu) gatherGameFiles() error {
	if m.haveGameFiles() {
		return nil
	}
	if err := m.place(findGameFiles(filepath.Join(m.root, "game-files"), 8), true); err != nil {
		return err
	}
	for !m.haveGameFiles() {
		fmt.Printf("\nStill needed: %s.\n", strings.Join(m.missingGameFiles(), ", "))
		fmt.Println("Drag the folder that holds them (for example the phone's \"files\" folder, or the folder with the .apk)")
		fmt.Println("onto this window, or type its path, then press Enter. The files are copied from there.")
		a, ok := m.ask("Folder (Enter alone goes back): ")
		if !ok || a == "" {
			return errBack
		}
		dir := cleanDroppedPath(a)
		if _, err := os.Stat(dir); err != nil {
			fmt.Println("  not found:", dir)
			continue
		}
		g := findGameFiles(dir, 6)
		if g.empty() {
			fmt.Println("  none of the game's files are in", dir)
			continue
		}
		if err := m.place(g, false); err != nil {
			return err
		}
	}
	return nil
}

// cleanDroppedPath undoes what a terminal adds to a dragged path: quotes, and on Linux backslash escapes.
func cleanDroppedPath(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		s = s[1 : len(s)-1]
	} else if runtime.GOOS != "windows" {
		s = strings.ReplaceAll(s, "\\ ", " ")
	}
	return s
}

// place moves (same disk) or copies the files found into raw/. A copy goes into a .partial folder first,
// so an interrupted one never looks complete; running it again resumes it.
func (m *menu) place(g gameFiles, move bool) error {
	if !exists(m.l.apk) && len(g.apks) > 1 {
		return fmt.Errorf("found %d .apk files; keep only the game app, version 1.23.0:\n  %s", len(g.apks),
			strings.Join(g.apks, "\n  "))
	}
	apk := ""
	if len(g.apks) == 1 {
		apk = g.apks[0]
	}
	for _, f := range []struct{ from, to, what string }{
		{apk, m.l.apk, "the game app"},
		{g.master, m.l.master, "the w.dgs.rel.mas folder"},
		{g.cache, m.l.cache, "the UnityCache folder"},
	} {
		if f.from == "" || exists(f.to) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(f.to), 0o755); err != nil {
			return err
		}
		if move {
			fmt.Printf("Moving %s into %s\n", f.what, filepath.Dir(f.to))
			if os.Rename(f.from, f.to) == nil {
				continue
			}
			// Another disk: copy instead.
		}
		partial := f.to + ".partial"
		need := bytesToCopy(f.from, partial)
		if free := freeBytes(filepath.Dir(f.to)); free >= 0 && need+256<<20 > free {
			return fmt.Errorf("not enough disk space for %s: it needs %s more, %s is free in %s (keep 256 MB spare)",
				f.what, human(need), human(free), filepath.Dir(f.to))
		}
		fmt.Printf("Copying %s from %s (%s)...\n", f.what, f.from, human(need))
		if _, _, err := copyTree(f.from, partial); err != nil {
			return fmt.Errorf("copying %s: %v (choose 1 again to resume)", f.what, err)
		}
		if err := os.Rename(partial, f.to); err != nil {
			return err
		}
	}
	return nil
}

// pathTooLong reports whether this folder sits too deep for the Python tools on Windows, which (unless
// long paths are turned on in the registry) can't open paths over 259 characters.
func (m *menu) pathTooLong() error {
	if runtime.GOOS != "windows" {
		return nil
	}
	const longest = 130 // the longest bundle path inside UnityCache/Shared is 126 characters
	if n := len(m.l.cache) + 1 + longest; n > 259 {
		return fmt.Errorf("this folder's path is too long for Windows (%d characters; the bundles need %d more): move the "+
			"barcarolle folder to a short path, for example D:\\barcarolle, and start it again from there", len(m.root), longest+24)
	}
	return nil
}

// findPython returns the command for Python 3.10 or newer.
func findPython() ([]string, error) {
	cands := [][]string{{"python3"}, {"python"}}
	if runtime.GOOS == "windows" {
		cands = [][]string{{"py", "-3"}, {"python"}, {"python3"}}
	}
	for _, c := range cands {
		if _, err := exec.LookPath(c[0]); err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		out, err := exec.CommandContext(ctx, c[0], append(c[1:], "-c",
			"import sys; print(sys.version_info[0] * 100 + sys.version_info[1])")...).Output()
		cancel()
		if v, e := strconv.Atoi(strings.TrimSpace(string(out))); err == nil && e == nil && v >= 310 {
			return c, nil
		}
	}
	hint := "install it from your distribution (e.g. sudo apt install python3 python3-pip)"
	if runtime.GOOS == "windows" {
		hint = "install it from https://www.python.org/downloads/ (tick \"Add python.exe to PATH\"), then start barcarolle again"
	}
	return nil, errors.New("Python 3.10 or newer is needed to prepare the game files: " + hint)
}

// runShown runs a command in dir with its output shown.
func runShown(dir string, env []string, name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Dir, c.Env, c.Stdout, c.Stderr = dir, env, os.Stdout, os.Stderr
	return c.Run()
}

// ---------------------------------------------------------------------------- 2-4. phone

func (m *menu) needPrepared() error {
	if !m.prepared() {
		return errors.New("prepare the game files first (choose 1)")
	}
	return nil
}

// How the game data gets onto the phone.
type transport int

const (
	viaWifi transport = iota
	viaUSB
	viaDataApps
)

// transport asks how the game data reaches the phone.
func (m *menu) transport() (transport, error) {
	fmt.Print(`
How should the game data get onto the phone?
  1. Over Wi-Fi: no cable. The phone and this computer must be on the same network.
  2. With a USB cable (needs USB debugging turned on in the phone's Developer options).
  3. As data apps: three more APKs (under 2 GB each) that you copy to the phone yourself (USB stick,
     cloud drive, Quick Share...) and install with the game. No network needed; uninstall them afterwards.
`)
	for {
		a, ok := m.ask("Choose 1, 2 or 3 (Enter alone goes back): ")
		switch {
		case !ok || a == "":
			return 0, errBack
		case a == "1":
			return viaWifi, nil
		case a == "2":
			return viaUSB, nil
		case a == "3":
			return viaDataApps, nil
		}
	}
}

func (m *menu) phone() error {
	if err := m.needPrepared(); err != nil {
		return err
	}
	via, err := m.transport()
	if err != nil {
		return err
	}
	switch via {
	case viaWifi:
		return m.phoneWifi(true)
	case viaDataApps:
		return m.phoneDataApps(true)
	}
	if err := m.ensureADB(); err != nil {
		return err
	}
	po := m.phoneOpts()
	fmt.Println("\n[1/4] Making the app (the server goes inside it)...")
	if err := doPatch(m.l, po); err != nil {
		return err
	}
	apk := filepath.Join(filepath.Dir(m.l.out), standaloneName)
	fmt.Println("\n[2/4] Installing it on the phone...")
	if err := m.waitDevice(); err != nil {
		return err
	}
	if err := m.install(apk); err != nil {
		return err
	}
	fmt.Println("\n[3/4] Starting the game once, so its server can make its folders...")
	if err := m.startGameAndWait(); err != nil {
		return err
	}
	fmt.Println("\n[4/4] Copying the game data onto the phone...")
	if err := pushBundles(m.l, m.adb, false); err != nil {
		return err
	}
	m.adb.run("shell", "am", "start", "-n", gameActivity)
	fmt.Print(`
Done: the game is starting on the phone. This first start takes a few minutes while the game data moves
into place; after that, every start shows a black screen for up to a minute. The computer isn't needed to play.
Don't uninstall the game: Android would delete your accounts with it.
`)
	return nil
}

func (m *menu) phoneAgain() error {
	if err := m.needPrepared(); err != nil {
		return err
	}
	via, err := m.transport()
	if err != nil {
		return err
	}
	switch via {
	case viaWifi:
		return m.phoneWifi(false)
	case viaDataApps:
		return m.phoneDataApps(false)
	}
	if err := m.ensureADB(); err != nil {
		return err
	}
	if err := m.waitDevice(); err != nil {
		return err
	}
	if err := pushBundles(m.l, m.adb, false); err != nil {
		return err
	}
	m.adb.run("shell", "am", "start", "-n", gameActivity)
	return nil
}

// phoneWifi makes the app for a Wi-Fi transfer (makeApp) or reuses the last one's code, then shares the
// game data until the player stops it.
func (m *menu) phoneWifi(makeApp bool) error {
	if isWSL() {
		return errors.New("the phone can't reach a program running inside WSL: use barcarolle.exe on Windows for the Wi-Fi transfer")
	}
	urls := lanURLs()
	if len(urls) == 0 {
		return errors.New("this computer has no home-network address: connect it to the Wi-Fi or Ethernet the phone uses")
	}
	c := m.l.loadConfig()
	if !makeApp && c.TransferToken == "" {
		return errors.New("no app was made for a Wi-Fi transfer yet: choose 2 first")
	}
	step := func(n int, s string) {
		total := 2
		if makeApp {
			total = 3
		}
		fmt.Printf("\n[%d/%d] %s\n", n, total, s)
	}
	step(1, "Checking the game data (the first time takes a minute or two)...")
	sums, err := bundleSums(m.l)
	if err != nil {
		return err
	}
	cfg := &transferConfig{Token: c.TransferToken, URLs: c.TransferURLs, Bundles: sums}
	if makeApp {
		cfg.Token, cfg.URLs = newToken(), urls
		po := m.phoneOpts()
		step(2, "Making the app (the server goes inside it, with this computer's address)...")
		po.wifi = cfg
		if err := doPatch(m.l, po); err != nil {
			return err
		}
		c = m.l.loadConfig()
		c.TransferToken, c.TransferURLs = cfg.Token, cfg.URLs
		if err := m.l.saveConfig(c); err != nil {
			return err
		}
		fmt.Printf(`
Now, on the phone:
  1. Copy the app to it any way you like (a cloud drive, a chat app, a USB stick or cable):
       %s
  2. Open it there and install it (allow "install unknown apps" if the phone asks; if it warns about an
     unknown app, choose to install anyway).
  3. Open the game. Keep this window open meanwhile: the game fetches its data from here, which takes
     10-20 minutes the first time. The game works meanwhile, but screens open slowly until it's done.
`, filepath.Join(filepath.Dir(m.l.out), standaloneName))
	} else if strings.Join(urls, " ") != strings.Join(c.TransferURLs, " ") {
		fmt.Printf("\nNote: this computer's address changed since the app was made (now %s, the app tries %s).\n"+
			"If the phone doesn't connect, make the app again with 2 and install it over the old one.\n",
			strings.Join(urls, ", "), strings.Join(c.TransferURLs, ", "))
	} else {
		fmt.Println("\nOpen the game on the phone (close it first if it's running): it fetches what it lacks from here.")
	}
	if runtime.GOOS == "windows" {
		fmt.Println("If Windows asks whether to allow barcarolle on networks, allow it on private networks.")
	}
	step(map[bool]int{true: 3, false: 2}[makeApp], "Waiting for the phone...")
	return serveTransfer(m.l.cache, cfg, m.in)
}

// phoneDataApps makes the data apps (and, with makeApp, the game app) for a phone the player copies
// files to themselves.
func (m *menu) phoneDataApps(makeApp bool) error {
	total := 1
	if makeApp {
		total = 2
	}
	if makeApp {
		po := m.phoneOpts()
		fmt.Printf("\n[1/%d] Making the app (the server goes inside it)...\n", total)
		if err := doPatch(m.l, po); err != nil {
			return err
		}
	}
	fmt.Printf("\n[%d/%d] Making the data apps (about 3 minutes; they take 4.5 GB on this computer)...\n", total, total)
	paths, err := makeDataApps(m.l, true)
	if err != nil {
		return err
	}
	fmt.Println("\nNow, on the phone:\n  1. Copy these files to it any way you like (each is under 2 GB):")
	if makeApp {
		fmt.Printf("       %s\n", filepath.Join(filepath.Dir(m.l.out), standaloneName))
	}
	for _, p := range paths {
		fmt.Printf("       %s\n", p)
	}
	fmt.Printf(`  2. Install them all (allow "install unknown apps" if the phone asks; if it warns about an unknown
     app, choose to install anyway). The data apps show no icon: they only carry the game data.
  3. Open the game and play to the home screen: meanwhile it copies the data into its own folder.
  4. Uninstall the data apps (Settings > Apps > "Barcarolle data 1 of %d" and the others). The game keeps
     its copy. If a screen won't open later, install them again and open the game: it copies what's missing.
This needs about 9.5 GB free on the phone for a while. With less, install one data app at a time: install it,
open the game for a few minutes, close it, uninstall the data app, then the next one.
`, len(paths))
	return nil
}

func (m *menu) phoneAdmin() error {
	if err := m.ensureADB(); err != nil {
		return err
	}
	if err := m.waitDevice(); err != nil {
		return err
	}
	return openPhoneAdmin(m.adb, 8091)
}

// startGameAndWait starts the game and waits for its server's first start (the admin key appears).
func (m *menu) startGameAndWait() error {
	if _, err := m.adb.run("shell", "am", "start", "-n", gameActivity); err != nil {
		return err
	}
	for i := 0; i < 60; i++ {
		if _, err := m.adb.phoneKey(); err == nil {
			return nil
		}
		time.Sleep(2 * time.Second)
	}
	return errors.New("the game's server didn't start within 2 minutes: open the game on the phone, wait a moment, then choose 3")
}

func (m *menu) install(apk string) error {
	var out bytes.Buffer
	c := exec.Command(m.adb.path, m.adb.args([]string{"install", "-r", apk})...)
	c.Stdout, c.Stderr = io.MultiWriter(os.Stdout, &out), io.MultiWriter(os.Stderr, &out)
	if err := c.Run(); err != nil {
		if strings.Contains(out.String(), "INSTALL_FAILED_UPDATE_INCOMPATIBLE") {
			return errors.New("the phone already has a copy of the game signed by someone else (the store version, " +
				"or an app made on another computer). Uninstalling it deletes its data: if it holds game data you " +
				"haven't copied to the computer yet, copy it first. Then uninstall it and choose this again")
		}
		return fmt.Errorf("installing the app failed: %v", err)
	}
	return nil
}

// waitDevice waits until adb sees exactly one phone or emulator, or the player picks one.
func (m *menu) waitDevice() error {
	m.adb.serial = ""
	for {
		out, err := exec.Command(m.adb.path, "devices").Output()
		if err != nil {
			return fmt.Errorf("adb devices: %v", err)
		}
		var ready, unauthorized []string
		for _, line := range strings.Split(string(out), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			switch f[1] {
			case "device":
				ready = append(ready, f[0])
			case "unauthorized":
				unauthorized = append(unauthorized, f[0])
			}
		}
		switch {
		case len(ready) == 1:
			m.adb.serial = ready[0]
			return nil
		case len(ready) > 1:
			for i, s := range ready {
				fmt.Printf("  %d. %s\n", i+1, s)
			}
			a, ok := m.ask("More than one device is connected; which one? ")
			if !ok {
				return errBack
			}
			if n, err := strconv.Atoi(a); err == nil && n >= 1 && n <= len(ready) {
				m.adb.serial = ready[n-1]
				return nil
			}
			continue
		case len(unauthorized) > 0:
			fmt.Println("\nThe phone asks whether to allow USB debugging: tap Allow (tick \"Always allow from this computer\").")
		default:
			fmt.Print(`
No phone or emulator found. On the phone:
  1. Settings > About phone: tap "Build number" seven times (this turns on Developer options).
  2. Settings > System > Developer options: turn on "USB debugging".
  3. Connect the phone with a USB cable and tap Allow when it asks.
For an emulator: start it first.
`)
		}
		if a, ok := m.ask("Press Enter to check again, or type q to go back: "); !ok || strings.EqualFold(a, "q") {
			return errBack
		}
	}
}

// ---------------------------------------------------------------------------- 5-6. emulator and server

func (m *menu) emulator() error {
	if err := m.needPrepared(); err != nil {
		return err
	}
	if err := m.ensureADB(); err != nil {
		return err
	}
	fmt.Println("\n[1/3] Making the app (it connects to the server on this computer)...")
	if err := doPatch(m.l, newPatchOpts(apkpatch.DefaultRoot, false)); err != nil {
		return err
	}
	fmt.Println("\n[2/3] Installing it on the emulator...")
	if err := m.waitDevice(); err != nil {
		return err
	}
	if err := m.install(m.l.out); err != nil {
		return err
	}
	fmt.Println("\n[3/3] Starting the server. Start the game in the emulator.")
	return m.serve()
}

func (m *menu) serve() error {
	if err := m.needPrepared(); err != nil {
		return err
	}
	args := []string{"-data", m.l.dir, "-open=" + strconv.FormatBool(runtime.GOOS == "windows")}
	if isWSL() { // a Windows emulator can't reach a WSL listener on 127.0.0.1
		args = append(args, "-lan")
	}
	return serve(args, false)
}

func newPatchOpts(root string, standalone bool) patchOpts {
	f := false
	return patchOpts{root: &root, skip: &f, standalone: &standalone, noAccounts: &f, quiet: true}
}

// phoneOpts are the options for the phone's app. This computer's accounts go into it only when the player says
// so: they come with their login tokens, so whoever gets the app gets the accounts.
func (m *menu) phoneOpts() patchOpts {
	po := newPatchOpts("", true)
	noAccounts := true
	if exists(m.l.db) {
		fmt.Println("\nThis computer has game accounts. You can copy them into the app, so a phone without any starts with them.\n" +
			"Anyone you give that app to could then play as you. (A phone that already has accounts keeps its own.)")
		noAccounts = !m.yesOrNo("Copy this computer's accounts into the app?")
	}
	po.noAccounts = &noAccounts
	return po
}

// ---------------------------------------------------------------------------- adb download

// ensureADB finds adb, or offers to download Google's platform tools next to the program.
func (m *menu) ensureADB() error {
	if m.adb.find() == nil {
		return nil
	}
	dest := m.root
	if dest == "" {
		dest = m.l.dir
	}
	url := platformToolsURL()
	fmt.Printf(`
adb (Google's Android platform tools) is needed to talk to the phone and isn't installed.
It can be downloaded now from %s into %s.
By downloading it, you accept Google's terms for it: https://developer.android.com/studio/releases/platform-tools
`, url, filepath.Join(dest, "platform-tools"))
	if !m.yes("Download it?") {
		return errors.New("adb is needed: install the Android platform tools, then choose again")
	}
	if err := downloadPlatformTools(http.DefaultClient, url, dest); err != nil {
		return fmt.Errorf("downloading the platform tools: %v", err)
	}
	m.adb.path = ""
	return m.adb.find()
}

func platformToolsURL() string {
	osName := map[string]string{"windows": "windows", "darwin": "darwin"}[runtime.GOOS]
	if osName == "" {
		osName = "linux"
	}
	return "https://dl.google.com/android/repository/platform-tools-latest-" + osName + ".zip"
}

const maxPlatformTools = 256 << 20

// downloadPlatformTools fetches the platform tools zip over HTTPS and unpacks its platform-tools/ folder
// into dest. Entries outside that folder, links and oversized files are refused.
func downloadPlatformTools(client *http.Client, url, dest string) error {
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	if resp.Request.URL.Scheme != "https" {
		return fmt.Errorf("%s: redirected to %s, not HTTPS", url, resp.Request.URL)
	}
	tmp, err := os.CreateTemp(dest, ".platform-tools-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	fmt.Println("downloading...")
	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxPlatformTools+1))
	if err != nil {
		return err
	}
	if n > maxPlatformTools {
		return errors.New("the download is larger than expected; stopped")
	}
	zr, err := zip.NewReader(tmp, n)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp(dest, ".platform-tools-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	var total uint64
	for _, f := range zr.File {
		name := path.Clean(f.Name)
		if strings.Contains(f.Name, `\`) || path.IsAbs(f.Name) || name == ".." || strings.HasPrefix(name, "../") ||
			(name != "platform-tools" && !strings.HasPrefix(name, "platform-tools/")) {
			return fmt.Errorf("unexpected entry %q in the download", f.Name)
		}
		target := filepath.Join(work, filepath.FromSlash(name))
		mode := f.Mode()
		switch {
		case mode.IsDir():
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		case !mode.IsRegular():
			continue // links: adb doesn't need them
		}
		if total += f.UncompressedSize64; total > maxPlatformTools {
			return errors.New("the download unpacks larger than expected; stopped")
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		w, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode.Perm()|0o600)
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(w, io.LimitReader(rc, int64(f.UncompressedSize64)))
		rc.Close()
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	final := filepath.Join(dest, "platform-tools")
	if exists(final) {
		if err := os.RemoveAll(final); err != nil {
			return err
		}
	}
	return os.Rename(filepath.Join(work, "platform-tools"), final)
}
