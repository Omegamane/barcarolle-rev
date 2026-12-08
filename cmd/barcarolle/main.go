// Command barcarolle is the desktop program: the whole server plus the APK patcher in one executable,
// working on one data folder. Double-clicking it (no arguments) starts the server.
//
//	barcarolle [serve]                start the server (game API, asset CDN, admin page)
//	barcarolle setup -from-repo DIR   fill the data folder from a barcarolle-rev checkout, then patch the APK
//	barcarolle patch [-root URL]      patch the APK in the data folder again (another server address)
//	barcarolle verify FILE.apk        check a patched APK against the original
//
// The data folder is -data; else the folder named in barcarolle-data.txt next to the executable; else
// "barcarolle-data" next to it; run from a repository checkout (raw/ present) without that folder, the
// repository itself is used (its usual paths).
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
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"barcarolle-rev/internal/apkpatch"
	"barcarolle-rev/internal/app"
)

const usage = `barcarolle: Grisaia Barcarolle X server and APK patcher (personal and preservation use only)

Commands:
  barcarolle [serve]                 start the server (the default; double-click does this)
  barcarolle setup -from-repo DIR    copy the game files from a barcarolle-rev checkout into the data
                                     folder (resumable; accounts are copied only once), then patch the APK
  barcarolle patch [-root URL]       patch the original APK again, e.g. for a phone on your network
  barcarolle verify FILE.apk         check a patched APK against the original

Every command takes -data DIR. Without it: the folder named in barcarolle-data.txt next to this
program, else barcarolle-data next to it, else the repository it is run from. Run "barcarolle <command> -h" for a command's options.
`

func main() {
	args := os.Args[1:]
	double := len(args) == 0 // started by a double-click (or with no arguments)
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(args, double)
	case "setup":
		err = setup(args)
	case "patch":
		err = patch(args)
	case "verify":
		err = verify(args)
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
}

func packageLayout(dir string) layout {
	j := func(p ...string) string { return filepath.Join(append([]string{dir}, p...)...) }
	return layout{dir: dir, kind: "data folder",
		master: j("master"), cache: j("cache"), deps: j("bundle_deps.json"), rebuilt: j("rebuilt"),
		manifest: j("manifest", "DmmAndroid"), db: j("state", "users.json"), calendar: j("state", "calendar.json"),
		logs: j("logs"), help: j("help"), key: j("key"), apk: j("apk", "original.apk"),
		out: j("barcarolle-x-patched.apk"), conf: j("config.json")}
}

func repoLayout(dir string) layout {
	j := func(p ...string) string { return filepath.Join(append([]string{dir}, p...)...) }
	return layout{dir: dir, kind: "repository",
		master: j("raw", "w.dgs.rel.mas"), cache: j("raw", "UnityCache", "Shared"), deps: j("notes", "bundle_deps.json"),
		rebuilt: j("build", "rebuilt"), manifest: j("build", "assetbundles", "DmmAndroid"),
		db: j("state", "users.json"), calendar: j("state", "calendar.json"), logs: j("logs"), help: j("help"),
		key: j("build", "debug-key"), apk: j("raw", "apk", "new.apk"), out: j("build", "barcarolle-x-patched.apk"),
		conf: j("state", "desktop.json")}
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
	return packageLayout(def)
}

// config remembers the address the APK was patched for, so serve links the help pages under it.
type config struct {
	Root string `json:"root"`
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
	return os.WriteFile(l.conf, append(b, '\n'), 0o644)
}

// missing lists what serve needs and the data folder lacks.
func (l layout) missing() []string {
	var out []string
	for _, p := range []struct{ path, what string }{
		{l.master, "master data (w.dgs.rel.mas)"},
		{l.cache, "bundle cache (UnityCache/Shared)"},
		{l.deps, "bundle list (notes/bundle_deps.json)"},
		{l.manifest, "asset manifest (tools/make_manifest.py)"},
		{filepath.Join(l.rebuilt, "bundles.json"), "rebuilt screens (tools/rebuild_ui.py)"},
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
	addr := fs.String("addr", "0.0.0.0:8080", "game server listen address (IPv4)")
	admin := fs.String("admin", "127.0.0.1:8081", "admin page address (loopback only; empty = off)")
	public := fs.String("public-url", "", "address the device reaches the server at (default: the root the APK was patched for)")
	skipTut := fs.Bool("skip-tutorial", false, "new guests start with the tutorial done (no prologue)")
	open := fs.Bool("open", double && runtime.GOOS == "windows", "open the admin page in the browser")
	fs.Parse(args)
	l := resolve(*data)
	if miss := l.missing(); len(miss) > 0 {
		return fmt.Errorf("the %s %s is not set up; missing:\n  %s\nRun: barcarolle setup -from-repo <barcarolle-rev checkout>",
			l.kind, l.dir, strings.Join(miss, "\n  "))
	}
	o := app.Defaults()
	o.Addr, o.AdminAddr, o.SkipTutorial = *addr, *admin, *skipTut
	o.MasterDir, o.CacheDir, o.BundleDeps, o.RebuiltDir, o.Manifest = l.master, l.cache, l.deps, l.rebuilt, l.manifest
	o.DB, o.CalendarPath, o.LogDir, o.HelpDir = l.db, l.calendar, l.logs, l.help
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
		fmt.Println("  Stop:         close this window or press Ctrl+C")
		fmt.Println()
		if *open && adminURL != "" {
			openBrowser(adminURL)
		}
	})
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

func patchFlags(fs *flag.FlagSet) (root *string, skip *bool) {
	root = fs.String("root", "", "server address the game connects to, at most 34 bytes (default: the last one used, or "+apkpatch.DefaultRoot+" for the emulator)")
	skip = fs.Bool("skip-tutorial-battles", false, "skip the prologue's two training battles")
	return
}

func doPatch(l layout, root string, skip bool) error {
	c := l.loadConfig()
	if root == "" {
		root = c.Root
	}
	if !apkpatch.RootFits(root) {
		return fmt.Errorf("root %q is %d bytes; at most 34 fit", root, len(root))
	}
	if _, err := os.Stat(l.apk); err != nil {
		return fmt.Errorf("the original APK is not in the %s (%s)", l.kind, l.apk)
	}
	if err := apkpatch.Build(apkpatch.Options{APK: l.apk, Out: l.out, Root: root, KeyDir: l.key,
		SkipBattles: skip, Log: os.Stdout}); err != nil {
		return err
	}
	c.Root = root
	if err := l.saveConfig(c); err != nil {
		return err
	}
	fmt.Printf("\nInstall it with: adb install -r %s\n", l.out)
	return nil
}

func patch(args []string) error {
	fs := flag.NewFlagSet("patch", flag.ExitOnError)
	data := fs.String("data", "", "data folder")
	root, skip := patchFlags(fs)
	fs.Parse(args)
	return doPatch(resolve(*data), *root, *skip)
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
	root, skip := patchFlags(fs)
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
		fmt.Println("The asset manifest and the rebuilt screens are made by the Python tools in tools/ (see the README); then run setup -from-repo again.")
	}
	if *noPatch {
		return nil
	}
	fmt.Println()
	return doPatch(l, *root, *skip)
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
