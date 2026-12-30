// Command barcarolle is the desktop program: the whole server plus the APK patcher in one executable,
// working on one data folder. Double-clicking it (no arguments, in a console) opens the menu (menu.go).
//
//	barcarolle menu                   the player's menu: prepare, phone, emulator, server
//	barcarolle [serve]                start the server (game API, asset CDN, admin page)
//	barcarolle prepare                make the server's files from the game's (the menu's step 1)
//	barcarolle setup -from-repo DIR   fill the data folder from a barcarolle-rev checkout, then patch the APK
//	barcarolle patch [-root URL]      patch the APK in the data folder again (another server address)
//	barcarolle patch -standalone      the server inside the APK, started with the game
//	barcarolle verify FILE.apk        check a patched APK against the original
//	barcarolle admin                  open the admin page of the server inside the APK (phone on adb)
//	barcarolle push                   copy the bundle cache onto the phone (only what it lacks)
//	barcarolle translate              the translators' editor, a page in the browser (translate.go)
//	barcarolle android ...            (on the phone) the server inside the APK, started by the game
//
// The data folder is -data; else the folder named in barcarolle-data.txt next to the executable; else
// "barcarolle-data" next to it; run from a repository checkout (raw/ present) or from its build/ folder
// without that folder, the repository itself is used (its usual paths).
// It holds the player's own game files: never share it or the patched APK.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"barcarolle-rev/internal/apkpatch"
	"barcarolle-rev/internal/app"
	"barcarolle-rev/internal/server"
)

const usage = `barcarolle: Grisaia Barcarolle X server and APK patcher (personal and preservation use only)

Commands:
  barcarolle menu                    the menu: prepare the game files, set up a phone or an emulator, start the
                                     server (what a double-click opens)
  barcarolle serve                   start the server (also the default when not started from a terminal)
  barcarolle prepare                 make the server's files from the game files already in place (the menu's
                                     step 1): bundle lists, rebuilt screens, asset manifest
  barcarolle setup -from-repo DIR    copy the game files from a barcarolle-rev checkout into the data
                                     folder (resumable; accounts are copied only once), then patch the APK
  barcarolle patch [-root URL]       patch the original APK again, e.g. for a phone on your network
  barcarolle patch -standalone       put the server inside the APK (a phone needs no PC)
  barcarolle verify FILE.apk         check a patched APK against the original
  barcarolle admin                   open the admin page of the server inside the APK, from this PC
                                     (the phone connected with adb; the page needs the phone's key)
  barcarolle push                    copy the game's bundles onto the phone over adb (only those it
                                     lacks); for the server inside the APK
  barcarolle data-apps               put the game's bundles into a few data apps (APKs) for a phone with
                                     no network or cable: install them with the game, open the game once,
                                     then uninstall them
  barcarolle translate               the translators' editor: translate the game's texts in the browser, share
                                     the result, build it for the game (then: barcarolle serve -translated)

Every command takes -data DIR. Without it: the folder named in barcarolle-data.txt next to this
program, else barcarolle-data next to it, else the repository it is run from. Run "barcarolle <command> -h" for a command's options.
`

func main() {
	args := os.Args[1:]
	double := len(args) == 0 // started by a double-click (or with no arguments)
	cmd := "serve"
	if double && isTerminal(os.Stdin) { // a double-click (or no arguments in a terminal): the menu
		cmd = "menu"
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "menu":
		err = runMenu()
	case "serve":
		err = serve(args, double)
	case "prepare":
		err = prepareCmd(args)
	case "setup":
		err = setup(args)
	case "patch":
		err = patch(args)
	case "verify":
		err = verify(args)
	case "android":
		err = androidServe(args)
	case "admin":
		err = phoneAdmin(args)
	case "push":
		err = phonePush(args)
	case "data-apps":
		err = dataAppsCmd(args)
	case "translate":
		err = translateCmd(args)
	case "help":
		fmt.Print(usage)
	default:
		fmt.Fprint(os.Stderr, usage)
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		if double && runtime.GOOS == "windows" { // keep the console window open to show the error
			fmt.Fprintln(os.Stderr, "Press Enter to close.")
			bufio.NewReader(os.Stdin).ReadString('\n')
		}
		os.Exit(1)
	}
}

// ---------------------------------------------------------------------------- data folder

type layout struct {
	dir, kind                                     string // kind: "data folder" or "repository"
	master, cache, deps, rebuilt, manifest        string
	db, calendar, logs, help, key, apk, out, conf string
	texts, translated                             string // the player's translation, and the files made of it
}

func packageLayout(dir string) layout {
	j := func(p ...string) string { return filepath.Join(append([]string{dir}, p...)...) }
	return layout{dir: dir, kind: "data folder",
		master: j("master"), cache: j("cache"), deps: j("bundle_deps.json"), rebuilt: j("rebuilt"),
		manifest: j("manifest", "DmmAndroid"), db: j("state", "users.json"), calendar: j("state", "calendar.json"),
		logs: j("logs"), help: j("help"), key: j("key"), apk: j("apk", "original.apk"),
		out: j("barcarolle-x-patched.apk"), conf: j("config.json"),
		texts: j("my-translation", "en"), translated: j("translated", "en")}
}

func repoLayout(dir string) layout {
	j := func(p ...string) string { return filepath.Join(append([]string{dir}, p...)...) }
	return layout{dir: dir, kind: "repository",
		master: j("raw", "w.dgs.rel.mas"), cache: j("raw", "UnityCache", "Shared"), deps: j("notes", "bundle_deps.json"),
		rebuilt: j("build", "rebuilt"), manifest: j("build", "assetbundles", "DmmAndroid"),
		db: j("state", "users.json"), calendar: j("state", "calendar.json"), logs: j("logs"), help: j("help"),
		key: j("build", "debug-key"), apk: j("raw", "apk", "new.apk"), out: j("build", "barcarolle-x-patched.apk"),
		conf:  j("state", "desktop.json"),
		texts: j("my-translation", "en"), translated: j("build", "my-translation", "en")}
}

func isRepo(dir string) bool {
	_, e1 := os.Stat(filepath.Join(dir, "raw", "w.dgs.rel.mas"))
	_, e2 := os.Stat(filepath.Join(dir, "notes", "bundle_deps.json"))
	return e1 == nil && e2 == nil
}

// resolve picks the data folder: -data, else barcarolle-data next to the executable, else the
// repository in the working directory, else barcarolle-data next to the executable (to be set up).
func resolve(flagDir string) layout {
	if flagDir != "" {
		if isRepo(flagDir) {
			return repoLayout(flagDir)
		}
		return packageLayout(flagDir)
	}
	exeDir := "."
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
	}
	// A pointer file names a data folder kept elsewhere, e.g. the repository inside WSL as seen from
	// Windows (\\wsl.localhost\<distro>\...): a double-click then needs no -data.
	if b, err := os.ReadFile(filepath.Join(exeDir, "barcarolle-data.txt")); err == nil {
		if p := strings.TrimSpace(strings.SplitN(strings.TrimPrefix(string(b), "\uFEFF"), "\n", 2)[0]); p != "" {
			if !filepath.IsAbs(p) && !strings.HasPrefix(p, `\\`) {
				p = filepath.Join(exeDir, p)
			}
			return resolve(p)
		}
	}
	def := filepath.Join(exeDir, "barcarolle-data")
	if _, err := os.Stat(def); err == nil {
		return packageLayout(def)
	}
	if wd, err := os.Getwd(); err == nil && isRepo(wd) {
		return repoLayout(wd)
	}
	// Built into the repository's build/ and double-clicked there: the working folder is build/.
	if up := filepath.Dir(exeDir); isRepo(up) {
		return repoLayout(up)
	}
	return packageLayout(def)
}

func prepareCmd(args []string) error {
	fs := flag.NewFlagSet("prepare", flag.ExitOnError)
	data := fs.String("data", "", "data folder (default: see barcarolle help)")
	fs.Parse(args)
	l := resolve(*data)
	if _, err := os.Stat(l.cache); err != nil {
		return fmt.Errorf("the game's bundles aren't in %s", l.cache)
	}
	return prepareFiles(l)
}

// config remembers the address the APK was patched for, so serve links the help pages under it.
type config struct {
	Root string `json:"root"`
	// The Wi-Fi transfer of the last app made for it: the code and the addresses it tries (wifi.go).
	TransferToken string   `json:"transferToken,omitempty"`
	TransferURLs  []string `json:"transferURLs,omitempty"`
	// The code in the private link to the phone's admin page (adminlink.go).
	AdminCode string `json:"adminCode,omitempty"`
}

func (l layout) loadConfig() config {
	c := config{Root: apkpatch.DefaultRoot}
	if b, err := os.ReadFile(l.conf); err == nil {
		json.Unmarshal(b, &c)
	}
	return c
}

func (l layout) saveConfig(c config) error {
	if err := os.MkdirAll(filepath.Dir(l.conf), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	if err := os.WriteFile(l.conf, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Chmod(l.conf, 0o600) // it holds codes; older versions made it readable for everyone
}

// missing lists what serve needs and the data folder lacks.
func (l layout) missing() []string {
	var out []string
	for _, p := range []struct{ path, what string }{
		{l.master, "master data (w.dgs.rel.mas)"},
		{l.cache, "bundle cache (UnityCache/Shared)"},
		{l.deps, "bundle list (notes/bundle_deps.json)"},
		{l.manifest, "asset manifest (barcarolle prepare)"},
		{filepath.Join(l.rebuilt, "bundles.json"), "rebuilt screens (barcarolle prepare)"},
	} {
		if _, err := os.Stat(p.path); err != nil {
			out = append(out, fmt.Sprintf("%s: %s", p.what, p.path))
		}
	}
	return out
}

// ---------------------------------------------------------------------------- serve

func serve(args []string, double bool) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	data := fs.String("data", "", "data folder")
	addr := fs.String("addr", "", "game server listen address (IPv4; default 127.0.0.1:8080, or 0.0.0.0:8080 with -lan)")
	lan := fs.Bool("lan", false, "let other devices on your network reach the game server (a phone over Wi-Fi; a Windows emulator when this runs in WSL)")
	admin := fs.String("admin", "127.0.0.1:8081", "admin page address (loopback only; empty = off)")
	public := fs.String("public-url", "", "address the device reaches the server at (default: the root the APK was patched for)")
	skipTut := fs.Bool("skip-tutorial", false, "new guests start with the tutorial done (no prologue)")
	translated := fs.Bool("translated", false, "serve the game with the translation built in the editor (barcarolle translate)")
	open := fs.Bool("open", double && runtime.GOOS == "windows", "open the admin page in the browser")
	fs.Parse(args)
	l := resolve(*data)
	if miss := l.missing(); len(miss) > 0 {
		return fmt.Errorf("the %s %s is not set up; missing:\n  %s\nRun: barcarolle setup -from-repo <barcarolle-rev checkout>",
			l.kind, l.dir, strings.Join(miss, "\n  "))
	}
	o := app.Defaults()
	o.Addr, o.AdminAddr, o.SkipTutorial = *addr, *admin, *skipTut
	if o.Addr == "" {
		o.Addr = "127.0.0.1:8080" // only this PC: nothing exposed unless the player asks (-lan)
		if *lan {
			o.Addr = "0.0.0.0:8080"
		}
	}
	o.MasterDir, o.CacheDir, o.BundleDeps, o.RebuiltDir, o.Manifest = l.master, l.cache, l.deps, l.rebuilt, l.manifest
	o.DB, o.CalendarPath, o.LogDir, o.HelpDir = l.db, l.calendar, l.logs, l.help
	o.TranslationState = filepath.Join(filepath.Dir(l.db), "translation.json") // also without: it takes the texts out again
	if *translated {
		if !l.hasTranslation() {
			return fmt.Errorf("no translation is built in %s: open the editor (barcarolle translate) and choose \"Build for the game\"", l.translated)
		}
		o.Translation = l.translated
	}
	o.PublicURL = l.loadConfig().Root
	if *public != "" {
		o.PublicURL = *public
	}
	fmt.Printf("barcarolle: %s %s\n", l.kind, l.dir)
	return app.Run(o, func(adminURL string) {
		fmt.Println()
		fmt.Printf("  Game server:  %s (the patched APK connects to %s)\n", o.Addr, o.PublicURL)
		if adminURL != "" {
			fmt.Printf("  Admin page:   %s\n", adminURL)
		}
		if hint := lanHint(o.Addr, o.PublicURL, isWSL()); hint != "" {
			fmt.Println("  Note:        ", hint)
		}
		fmt.Println("  Stop:         close this window or press Ctrl+C")
		fmt.Println()
		if *open && adminURL != "" {
			openBrowser(adminURL)
		}
	})
}

// lanHint explains why a device may not reach a server that listens on loopback only.
func lanHint(addr, publicURL string, wsl bool) string {
	if h, _, err := net.SplitHostPort(addr); err != nil || !net.ParseIP(h).IsLoopback() {
		return ""
	}
	host := ""
	if u, err := url.Parse(publicURL); err == nil {
		host = u.Hostname()
	}
	switch {
	case host != "" && host != "10.0.2.2" && !(net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()) && host != "localhost":
		return "the APK connects to " + host + ", but this server only accepts this PC: start it with -lan"
	case wsl:
		return "running in WSL: a Windows emulator can't reach a server that only accepts this PC: start it with -lan"
	}
	return ""
}

// isWSL reports whether this runs inside the Windows Subsystem for Linux.
func isWSL() bool {
	if runtime.GOOS != "linux" {
		// On Windows, "/proc/..." is resolved on the current drive, which is the WSL share when the program
		// runs from there: the Windows program would think it runs inside WSL.
		return false
	}
	b, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return strings.Contains(strings.ToLower(string(b)), "microsoft")
}

func openBrowser(url string) {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		c = exec.Command("open", url)
	default:
		c = exec.Command("xdg-open", url)
	}
	if err := c.Start(); err != nil {
		log.Printf("open %s: %v", url, err)
	}
}

// ---------------------------------------------------------------------------- patch / verify

type patchOpts struct {
	root                         *string
	skip, standalone, noAccounts *bool
	quiet                        bool            // the menu: one line instead of the patch report and the next-step hints
	wifi                         *transferConfig // with standalone: the app fetches missing bundles from this PC
	translation                  *string         // with standalone: a built translation that goes into the app ("" = none)
}

func patchFlags(fs *flag.FlagSet) patchOpts {
	return patchOpts{
		root:        fs.String("root", "", "server address the game connects to, at most 34 bytes (default: the last one used, or "+apkpatch.DefaultRoot+" for the emulator)"),
		skip:        fs.Bool("skip-tutorial-battles", false, "skip the prologue's two training battles"),
		standalone:  fs.Bool("standalone", false, "put the server inside the APK: it starts with the game, no PC needed ("+standaloneRoot+"); writes "+standaloneName),
		noAccounts:  fs.Bool("no-accounts", false, "with -standalone: don't copy this folder's accounts into the APK (they seed a phone that has none)"),
		translation: fs.String("translation", "", "with -standalone: put this built translation into the APK, e.g. barcarolle-data/translated/en (made by \"Build for the game\" in the editor)"),
	}
}

const (
	standaloneRoot = "http://127.0.0.1:8080"
	standaloneName = "barcarolle-x-standalone.apk"
)

func doPatch(l layout, po patchOpts) error {
	c := l.loadConfig()
	root := *po.root
	if *po.standalone {
		if root != "" && root != standaloneRoot {
			return fmt.Errorf("-standalone always uses %s", standaloneRoot)
		}
		root = standaloneRoot
	} else if *po.translation != "" {
		return errors.New("-translation needs -standalone; with the server on this computer use: barcarolle serve -translated")
	} else if root == "" {
		root = c.Root
	}
	if !apkpatch.RootFits(root) {
		return fmt.Errorf("root %q is %d bytes; at most 34 fit", root, len(root))
	}
	if _, err := os.Stat(l.apk); err != nil {
		return fmt.Errorf("the original APK is not in the %s (%s)", l.kind, l.apk)
	}
	opts := apkpatch.Options{APK: l.apk, Out: l.out, Root: root, KeyDir: l.key, SkipBattles: *po.skip, Log: os.Stdout}
	if *po.standalone {
		e, err := embedFiles(l, !*po.noAccounts, *po.translation)
		if err != nil {
			return err
		}
		if po.wifi != nil {
			b, err := json.Marshal(po.wifi)
			if err != nil {
				return err
			}
			e.Assets[transferFile] = b
		}
		code, err := l.adminCode()
		if err != nil {
			return err
		}
		e.Assets[adminLinkFile] = []byte(server.AdminLinkHash(code) + "\n")
		opts.Embed = e
		opts.Out = filepath.Join(filepath.Dir(l.out), standaloneName)
	}
	if po.quiet {
		opts.Log = io.Discard
	}
	if err := apkpatch.Build(opts); err != nil {
		return err
	}
	if !*po.standalone {
		c.Root = root
		if err := l.saveConfig(c); err != nil {
			return err
		}
	}
	if po.quiet {
		fmt.Printf("  %s (all checks passed)\n", opts.Out)
		return nil
	}
	fmt.Printf("\nInstall it with: adb install -r %s\n", opts.Out)
	if !*po.standalone && lanHint("127.0.0.1:8080", opts.Root, false) != "" {
		fmt.Println("The APK connects over your network: start the server with: barcarolle serve -lan")
	}
	if *po.standalone {
		fmt.Println("Then install it, start the game once, close it and run \"barcarolle push\" with the phone on adb: it copies the game's bundles (README, \"Getting started\").")
		fmt.Print(l.adminLinkText())
	}
	return nil
}

const gamePackage = "jp.co.fanzagames.grisaia_barcarolle_x"

// embedFiles gathers what the server inside the APK needs: the server built for Android (static Linux
// builds, made by tools/build_desktop.sh) and its data (master data, manifest, rebuilt screens, help
// pages; the accounts and calendar as a seed; a built translation, if there is one).
func embedFiles(l layout, accounts bool, translation string) (*apkpatch.Embed, error) {
	exeDir := "."
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
	}
	dirs := []string{filepath.Join(exeDir, "android"), filepath.Join(l.dir, "android"), filepath.Join(l.dir, "build", "android")}
	find := func(name string) []byte {
		for _, d := range dirs {
			if b, err := os.ReadFile(filepath.Join(d, name)); err == nil {
				return b
			}
		}
		return nil
	}
	e := &apkpatch.Embed{ARM64: find("barcarolle-linux-arm64"), ARM: find("barcarolle-linux-arm"),
		X8664: find("barcarolle-linux-amd64"), Assets: map[string][]byte{}}
	if e.ARM64 == nil {
		return nil, fmt.Errorf("the server built for Android (barcarolle-linux-arm64) is not in %s: run tools/build_desktop.sh",
			strings.Join(dirs, ", "))
	}
	if e.ARM == nil || e.X8664 == nil {
		fmt.Println("  note: barcarolle-linux-arm or -amd64 missing: no server for 32-bit phones or x86_64 emulators")
	}
	add := func(src, dst string, need bool) error {
		info, err := os.Stat(src)
		if err != nil {
			if need {
				return fmt.Errorf("%s: %w", src, err)
			}
			return nil
		}
		if !info.IsDir() {
			b, err := os.ReadFile(src)
			e.Assets[dst] = b
			return err
		}
		return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(src, p)
			b, err := os.ReadFile(p)
			e.Assets[dst+"/"+filepath.ToSlash(rel)] = b
			return err
		})
	}
	for _, s := range []struct {
		src, dst string
		need     bool
	}{
		{l.master, "master", true}, {l.manifest, "manifest/DmmAndroid", true}, {l.rebuilt, "rebuilt", true},
		{l.help, "help", false}, {l.deps, "bundle_deps.json", true},
	} {
		if err := add(s.src, s.dst, s.need); err != nil {
			return nil, err
		}
	}
	// The bundles the game deletes from its own cache (app.NestedBundles): the phone keeps a copy.
	if b, err := os.ReadFile(l.deps); err == nil {
		var deps map[string]struct {
			Hash128 string `json:"hash128"`
		}
		if err := json.Unmarshal(b, &deps); err != nil {
			return nil, fmt.Errorf("%s: %w", l.deps, err)
		}
		names := make([]string, 0, len(deps))
		for n := range deps {
			names = append(names, n)
		}
		for _, n := range app.NestedBundles(names) {
			rel := n + "/" + deps[n].Hash128 + "/__data"
			if err := add(filepath.Join(l.cache, filepath.FromSlash(rel)), "keep/"+rel, false); err != nil {
				return nil, err
			}
		}
	}
	if translation != "" {
		if err := embedTranslation(l, translation, add); err != nil {
			return nil, err
		}
	}
	if accounts {
		for _, s := range []struct{ src, dst string }{{l.db, "seed/state/users.json"}, {l.calendar, "seed/state/calendar.json"}} {
			if err := add(s.src, s.dst, false); err != nil {
				return nil, err
			}
		}
	}
	var total int
	for _, b := range e.Assets {
		total += len(b)
	}
	fmt.Printf("  server inside the APK: %d data files (%s)\n", len(e.Assets), human(int64(total)))
	return e, nil
}

// embedTranslation adds a built translation, and copies of the originals of its bundles: the phone has those only in
// the game's own cache, where the game may clear a bundle's other versions, and the player can switch back to them.
func embedTranslation(l layout, dir string, add func(src, dst string, need bool) error) error {
	read := func(p string) (list map[string]struct {
		Hash128 string `json:"hash128"`
	}, err error) {
		b, err := os.ReadFile(p)
		if err == nil {
			err = json.Unmarshal(b, &list)
		}
		if err != nil {
			err = fmt.Errorf("translation: %w", err)
		}
		return
	}
	for _, f := range []string{"master.json", "DmmAndroid"} {
		if !exists(filepath.Join(dir, f)) {
			return fmt.Errorf("no built translation in %s (%s is missing): open the editor (barcarolle translate) and choose \"Build for the game\"", dir, f)
		}
	}
	bundles, err := read(filepath.Join(dir, "bundles.json"))
	if err != nil {
		return err
	}
	rebuilt, err := read(filepath.Join(l.rebuilt, "bundles.json"))
	if err != nil {
		return err
	}
	deps, err := read(l.deps)
	if err != nil {
		return err
	}
	// Only the listed files: a folder built into more than once can hold older versions.
	for _, f := range []string{"bundles.json", "master.json", "DmmAndroid"} {
		if err := add(filepath.Join(dir, f), translatedAssets+"/"+f, true); err != nil {
			return err
		}
	}
	for n, b := range bundles {
		rel := n + "/" + b.Hash128 + "/__data"
		if err := add(filepath.Join(dir, filepath.FromSlash(rel)), translatedAssets+"/"+rel, true); err != nil {
			return err
		}
		if _, ok := rebuilt[n]; ok {
			continue // its original is in the app already
		}
		if d, ok := deps[n]; ok {
			rel := n + "/" + d.Hash128 + "/__data"
			if err := add(filepath.Join(l.cache, filepath.FromSlash(rel)), "keep/"+rel, false); err != nil {
				return err
			}
		}
	}
	fmt.Printf("  translation in the app: %d files from %s\n", len(bundles), dir)
	return nil
}

func patch(args []string) error {
	fs := flag.NewFlagSet("patch", flag.ExitOnError)
	data := fs.String("data", "", "data folder")
	po := patchFlags(fs)
	fs.Parse(args)
	return doPatch(resolve(*data), po)
}

func verify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	data := fs.String("data", "", "data folder")
	fs.Parse(args)
	l := resolve(*data)
	path := l.out
	if fs.NArg() > 0 {
		path = fs.Arg(0)
	}
	return apkpatch.Verify(path, l.apk, "", os.Stdout)
}

// ---------------------------------------------------------------------------- setup

func setup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	data := fs.String("data", "", "data folder to fill (default: barcarolle-data next to this program)")
	repo := fs.String("from-repo", "", "a barcarolle-rev checkout with the game files in place (raw/, build/, notes/)")
	apk := fs.String("apk", "", "the original APK (default: the repository's raw/apk/new.apk)")
	noPatch := fs.Bool("no-patch", false, "only copy, don't patch the APK")
	po := patchFlags(fs)
	fs.Parse(args)
	dir := *data
	if dir == "" {
		exeDir := "."
		if exe, err := os.Executable(); err == nil {
			exeDir = filepath.Dir(exe)
		}
		dir = filepath.Join(exeDir, "barcarolle-data")
	}
	l := packageLayout(dir)
	if *repo != "" {
		if !isRepo(*repo) {
			return fmt.Errorf("%s does not look like a barcarolle-rev checkout with the game files (raw/w.dgs.rel.mas, notes/bundle_deps.json)", *repo)
		}
		r := repoLayout(*repo)
		fmt.Printf("copying from %s into %s\n", r.dir, l.dir)
		steps := []struct {
			src, dst, what string
			once           bool // never overwrite (player data, signing key)
		}{
			{r.master, l.master, "master data", false},
			{r.deps, l.deps, "bundle list", false},
			{r.rebuilt, l.rebuilt, "rebuilt screens", false},
			{r.manifest, l.manifest, "asset manifest", false},
			{r.help, l.help, "help pages", false},
			{r.key, l.key, "signing key (so the new APK upgrades the installed one)", true},
			{r.db, l.db, "accounts", true},
			{r.calendar, l.calendar, "event calendar", true},
			{r.apk, l.apk, "original APK", false},
			{r.cache, l.cache, "bundle cache (about 5 GB; the first copy takes a while)", false},
		}
		var need int64
		for _, s := range steps {
			if _, err := os.Stat(s.dst); err == nil && s.once {
				continue
			}
			need += bytesToCopy(s.src, s.dst)
		}
		if err := os.MkdirAll(l.dir, 0o755); err != nil {
			return err
		}
		if free := freeBytes(l.dir); free >= 0 && need+256<<20 > free {
			return fmt.Errorf("not enough disk space in %s: the copy needs %s more, %s is free (keep 256 MB spare)",
				l.dir, human(need), human(free))
		}
		for _, s := range steps {
			if _, err := os.Stat(s.src); err != nil {
				fmt.Printf("  %-58s not in the repository, skipped\n", s.what)
				continue
			}
			if _, err := os.Stat(s.dst); err == nil && s.once {
				fmt.Printf("  %-58s already there, kept\n", s.what)
				continue
			}
			n, bytes, err := copyTree(s.src, s.dst)
			if err != nil {
				return fmt.Errorf("%s: %w", s.what, err)
			}
			fmt.Printf("  %-58s %d files copied (%s)\n", s.what, n, human(bytes))
		}
	}
	if *apk != "" {
		if _, _, err := copyTree(*apk, l.apk); err != nil {
			return fmt.Errorf("APK: %w", err)
		}
	}
	if miss := l.missing(); len(miss) > 0 {
		fmt.Printf("\nStill missing (the server needs them):\n  %s\n", strings.Join(miss, "\n  "))
		fmt.Println("Once the game files are there, \"barcarolle prepare\" makes the asset manifest and the rebuilt screens.")
	}
	if *noPatch {
		return nil
	}
	fmt.Println()
	return doPatch(l, po)
}

// bytesToCopy is how much copyTree(src, dst) would copy: the files dst lacks or has with another size.
func bytesToCopy(src, dst string) (total int64) {
	filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		if st, err := os.Stat(filepath.Join(dst, rel)); err != nil || st.Size() != fi.Size() {
			total += fi.Size()
		}
		return nil
	})
	return total
}

// copyTree copies a file or a folder, skipping files that already exist with the same size (resumable).
func copyTree(src, dst string) (files int, total int64, err error) {
	info, err := os.Stat(src)
	if err != nil {
		return 0, 0, err
	}
	if !info.IsDir() {
		c, err := copyFile(src, dst, info)
		if c {
			return 1, info.Size(), err
		}
		return 0, 0, err
	}
	last := time.Now()
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		copied, err := copyFile(p, target, fi)
		if copied {
			files++
			total += fi.Size()
			if time.Since(last) > 5*time.Second {
				fmt.Printf("    ... %d files, %s\n", files, human(total))
				last = time.Now()
			}
		}
		return err
	})
	return files, total, err
}

func copyFile(src, dst string, fi fs.FileInfo) (bool, error) {
	if st, err := os.Stat(dst); err == nil && st.Size() == fi.Size() {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false, err
	}
	in, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer in.Close()
	tmp := dst + ".part"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm()|0o200)
	if err != nil {
		return false, err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return false, err
	}
	if err := out.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return false, errors.Join(err, os.Remove(tmp))
	}
	return true, nil
}

func human(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
