package main

import (
	"archive/zip"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"barcarolle-rev/internal/apkpatch"
	"barcarolle-rev/internal/app"
)

// androidServe is the server inside the APK (patch -standalone), started by the game's Application
// class (internal/apkpatch/dexgen.go) as <nativeLibraryDir>/libbarcarolle.so android -apk ... -files ...
// Nobody reads its stdout or stderr, so everything goes to <files>/barcarolle/server.log. It listens on
// 127.0.0.1 only and exits when the game's process is gone.
//
// It must not start other programs: Android (before 12 for pidfd_open, every version seen by Go's authors for
// faccessat2) kills an app's process for system calls os/exec makes in a GOOS=linux build. The server died
// that way before opening its port, and the game stayed on a black screen.
func androidServe(args []string) error {
	fs := flag.NewFlagSet("android", flag.ExitOnError)
	apk := fs.String("apk", "", "the installed APK (its "+apkpatch.AssetsDir+" holds the server's data)")
	lib := fs.String("lib", "", "the app's native library folder")
	files := fs.String("files", "", "the app's private files folder")
	sdkFlag := fs.String("sdk", "", "the phone's Android API level")
	var dataAPKs []string // the data apps' APKs, found by the start-up code ("" for each one not installed)
	fs.Func("data", "a data app's APK (repeatable; dataapps.go)", func(v string) error {
		dataAPKs = append(dataAPKs, v)
		return nil
	})
	fs.Parse(args)
	if *apk == "" || *files == "" {
		return errors.New("android: -apk and -files are required (the game starts this itself)")
	}
	// The app's external folder (Android/data/<package>/files, beside the game's Unity cache) when we can
	// write there: adb can then pull the log and the accounts (backups) and push them back. Other apps
	// can't read it. Else the private files folder.
	dir := filepath.Join(*files, "barcarolle")
	if ext := externalFiles(*files); ext != "" && writable(filepath.Join(ext, "barcarolle")) {
		dir = filepath.Join(ext, "barcarolle")
	}
	if err := os.MkdirAll(dir, 0o770); err != nil {
		return err
	}
	shareWithAdb(dir) // adb's shell reads the log, the accounts and the admin key, and pushes the cache
	logPath := filepath.Join(dir, "server.log")
	if st, err := os.Stat(logPath); err == nil && st.Size() > 4<<20 {
		os.Rename(logPath, logPath+".1")
	}
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o660)
	if err != nil {
		return err
	}
	redirectOutput(f) // stdout and stderr too (panics, the "ERROR:" line in main)
	log.SetOutput(f)
	log.Printf("barcarolle android: pid %d, parent %d, lib %s, data %s", os.Getpid(), os.Getppid(), *lib, dir)

	if sdk, _ := strconv.Atoi(*sdkFlag); sdk > 0 && sdk < 30 {
		log.Printf("WARNING: Android API %d (10 or older): apps with storage permission can read and change this folder "+
			"(accounts, login tokens, the admin key). Install only apps you trust on this phone.", sdk)
	}

	go func(parent int) { // the game's process gone (we were re-parented): stop
		for range time.Tick(2 * time.Second) {
			if os.Getppid() != parent {
				log.Printf("the game's process %d is gone: stopping", parent)
				os.Exit(0)
			}
		}
	}(os.Getppid())

	if private := filepath.Join(*files, "barcarolle"); private != dir {
		if err := takeOverAccounts(private, dir); err != nil {
			log.Printf("accounts in the private folder: %v", err)
		}
	}
	if err := unpackAssets(*apk, dir); err != nil {
		return fmt.Errorf("unpacking the server's data from %s: %w", *apk, err)
	}
	l := packageLayout(dir)
	unity := ""
	if ext := externalFiles(*files); ext != "" {
		unity = filepath.Join(ext, "UnityCache", "Shared")
	}
	wifi := loadTransfer(dir, unity)      // an app made for a Wi-Fi transfer: fetch missing bundles from the PC
	data := openDataApps(dataAPKs, unity) // data apps installed: copy their bundles into the game's cache
	if unity != "" {
		go func() {
			importCache(l.cache, unity)
			left := 0
			if data != nil {
				left = data.run()
			}
			checkUnityCache(unity, time.Now(), wifi != nil, data != nil, left)
			if wifi != nil {
				wifi.run()
			}
		}()
	}
	pruneLogs(l.logs, 30*24*time.Hour)
	o := app.Defaults()
	o.Addr, o.AdminAddr, o.PublicURL = "127.0.0.1:8080", "127.0.0.1:8081", "http://127.0.0.1:8080"
	o.MasterDir, o.CacheDir, o.BundleDeps, o.RebuiltDir, o.Manifest = l.master, l.cache, l.deps, l.rebuilt, l.manifest
	o.DB, o.CalendarPath, o.LogDir, o.HelpDir = l.db, l.calendar, l.logs, l.help
	o.KeepDir = filepath.Join(dir, "keep")                                     // bundles the game deletes from its own cache (app.NestedBundles)
	o.TranslationState = filepath.Join(filepath.Dir(l.db), "translation.json") // also without: it takes the texts out again
	if l.hasTranslation() {                                                    // in this app (embedTranslation); the player can switch it off in the help screen
		o.Translation = l.translated
	}
	o.CacheFallback = unity // bundles not moved yet are in l.cache, the rest in the game's cache
	// A bundle the game asks for before the copy or the transfer brought it: fetched first.
	var fetch []func(name, hash string) (string, error)
	if data != nil {
		fetch = append(fetch, data.fetchBundle)
	}
	if wifi != nil {
		fetch = append(fetch, wifi.fetchBundle)
	}
	if len(fetch) > 0 {
		o.BundleFetch = func(name, hash string) (p string, err error) {
			for _, f := range fetch {
				if p, err = f(name, hash); err == nil {
					return p, nil
				}
			}
			return "", err
		}
	}
	if o.AdminKey, err = adminKey(filepath.Join(dir, adminKeyFile)); err != nil {
		return err
	}
	o.AdminLink = loadAdminLink(dir)
	err = app.Run(o, func(adminURL string) {
		log.Printf("ready: game server %s, admin page %s (needs the private link shown when the app was made, or the key in %s: `barcarolle admin` on a PC)",
			o.Addr, adminURL, adminKeyFile)
	})
	if errors.Is(err, syscall.EADDRINUSE) {
		log.Printf("%v: a server is already running", err)
		return nil
	}
	return err
}

// translatedAssets is where a translation lies in the app's data (packageLayout's translated).
const translatedAssets = "translated/en"

// unpackAssets copies the server's data out of the APK when the APK changed (install or upgrade).
// seed/ files (accounts, calendar from the PC) are copied only where the phone has none yet.
func unpackAssets(apk, dir string) error {
	st, err := os.Stat(apk)
	if err != nil {
		return err
	}
	stamp := fmt.Sprintf("%d %d\n", st.Size(), st.ModTime().UnixNano())
	stampPath := filepath.Join(dir, ".apk-stamp")
	if b, err := os.ReadFile(stampPath); err == nil && string(b) == stamp {
		return nil
	}
	zr, err := zip.OpenReader(apk)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, sub := range []string{"master", "rebuilt", "manifest", "help", "keep", "translated", transferFile, adminLinkFile} {
		if err := os.RemoveAll(filepath.Join(dir, sub)); err != nil {
			return err
		}
	}
	n := 0
	for _, zf := range zr.File {
		rel, ok := strings.CutPrefix(zf.Name, apkpatch.AssetsDir)
		if !ok || strings.HasSuffix(rel, "/") || !filepath.IsLocal(rel) {
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(rel))
		if seed, ok := strings.CutPrefix(rel, "seed/"); ok {
			target = filepath.Join(dir, filepath.FromSlash(seed))
			if _, err := os.Stat(target); err == nil {
				log.Printf("kept %s (the phone's own)", seed)
				continue
			}
		}
		if err := extractFile(zf, target); err != nil {
			return err
		}
		n++
	}
	log.Printf("unpacked %d data files from the APK", n)
	return os.WriteFile(stampPath, []byte(stamp), 0o660)
}

func extractFile(zf *zip.File, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o770); err != nil {
		return err
	}
	r, err := zf.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	tmp := target + ".part"
	w, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o660)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, r); err != nil {
		w.Close()
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

// pruneLogs deletes request logs older than age (they grow a few MB a day).
func pruneLogs(dir string, age time.Duration) {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && !e.IsDir() && time.Since(fi.ModTime()) > age {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// externalFiles maps the app's private files folder (/data/user/<N>/<package>/files or
// /data/data/<package>/files) to its external one (/storage/emulated/<N>/Android/data/<package>/files).
func externalFiles(files string) string {
	parts := strings.Split(filepath.Clean(files), "/")
	switch {
	case len(parts) == 6 && parts[1] == "data" && parts[2] == "user" && parts[5] == "files":
		return filepath.Join("/storage/emulated", parts[3], "Android/data", parts[4], "files")
	case len(parts) == 5 && parts[1] == "data" && parts[2] == "data" && parts[4] == "files":
		return filepath.Join("/storage/emulated/0/Android/data", parts[3], "files")
	}
	return ""
}

// takeOverAccounts copies the accounts and the calendar of a start that used the app's private folder (the
// shared one didn't exist yet: up to v0.1.0-rc.11, on the first start after an install) into dir, if dir has
// no accounts of its own. The private copy is kept under another name.
func takeOverAccounts(private, dir string) error {
	src, dst := filepath.Join(private, "state"), filepath.Join(dir, "state")
	const accounts = "users.json"
	if st, err := os.Stat(filepath.Join(src, accounts)); err != nil || !st.Mode().IsRegular() {
		return nil
	}
	if own, err := filepath.Glob(filepath.Join(dst, accounts+"*")); err != nil || len(own) > 0 {
		return err // accounts, or a daily or damaged copy of some: never replaced
	}
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o770); err != nil {
		return err
	}
	take := func(name string) error {
		to := filepath.Join(dst, name)
		if _, err := os.Lstat(to); err == nil {
			return nil
		}
		b, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			return err
		}
		tmp := filepath.Join(dst, ".taking-over")
		if err := os.WriteFile(tmp, b, 0o660); err != nil {
			os.Remove(tmp)
			return err
		}
		return os.Rename(tmp, to)
	}
	// The accounts first: once they are there, this never runs again.
	if err := take(accounts); err != nil {
		return err
	}
	for _, e := range ents {
		if e.Type().IsRegular() && e.Name() != accounts {
			if err := take(e.Name()); err != nil {
				log.Printf("%s from the private folder: %v", e.Name(), err)
			}
		}
	}
	log.Printf("took over the accounts of an earlier start from the app's private folder")
	return os.Rename(src, src+".moved-"+time.Now().Format("20060102-150405"))
}

func writable(dir string) bool {
	if err := os.MkdirAll(dir, 0o770); err != nil {
		return false
	}
	p := filepath.Join(dir, ".write-test")
	if err := os.WriteFile(p, []byte("ok"), 0o660); err != nil {
		return false
	}
	return os.Remove(p) == nil
}

// importCache moves the bundles a player pushed into the server's cache/ folder (src) into the game's Unity
// cache (dst): adb can't write into the Unity cache itself (the game makes its folders without group write
// access), but it can write into the server's folder, and the server runs as the game. A bundle the game
// already has is deleted from src instead. Until moved, the server serves them over HTTP from src.
func importCache(src, dst string) {
	var dirs []string // <name>/<hash128> folders holding a __data
	filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "__data" {
			dirs = append(dirs, filepath.Dir(p))
		}
		return nil
	})
	if len(dirs) == 0 {
		return
	}
	log.Printf("importing %d bundles from %s into the game's cache", len(dirs), src)
	moved, had := 0, 0
	for _, d := range dirs {
		rel, _ := filepath.Rel(src, d)
		there, err := importBundle(d, filepath.Join(dst, rel))
		if err != nil {
			log.Printf("importing bundles: %v (stopped; the rest are served from %s)", err, src)
			return
		}
		if there {
			had++
		} else {
			moved++
		}
	}
	log.Printf("imported %d bundles (%d were already in the game's cache)", moved, had)
	os.RemoveAll(src) // only empty folders and the root __info are left
}

// importBundle moves the bundle folder d to its place in the Unity cache; there: the game already has it.
func importBundle(d, to string) (there bool, err error) {
	l := placeLock(to)
	l.Lock()
	defer l.Unlock()
	if exists(filepath.Join(to, "__data")) {
		os.RemoveAll(d)
		return true, nil
	}
	touchInfo(filepath.Join(d, "__info"), time.Now()) // before the game can see it (see checkUnityCache)
	if err := os.MkdirAll(filepath.Dir(to), 0o770); err != nil {
		return false, err
	}
	// A folder without __data (a copy that failed, up to v0.1.0-rc.11): a folder can't be moved onto it.
	if err := os.Remove(filepath.Join(to, "__info")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := os.Remove(to); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return false, os.Rename(d, to)
}

// placeLocks keep two copies of one bundle (the bulk copy, and one the game is waiting for) from getting in
// each other's way.
var placeLocks [64]sync.Mutex

func placeLock(bundleDir string) *sync.Mutex {
	h := fnv.New32a()
	h.Write([]byte(bundleDir))
	return &placeLocks[h.Sum32()%uint32(len(placeLocks))]
}

// placeBundle moves the finished file tmp into the Unity cache as data (<name>/<hash128>/__data) with its
// __info. After an error neither is left there. tmp must be on the cache's filesystem (cacheTemp).
func placeBundle(tmp, data string) error {
	dir := filepath.Dir(data)
	l := placeLock(dir)
	l.Lock()
	defer l.Unlock()
	if exists(data) {
		return os.Remove(tmp)
	}
	info := filepath.Join(dir, "__info")
	err := os.MkdirAll(dir, 0o770)
	if err == nil {
		err = os.WriteFile(info, []byte(fmt.Sprintf("-1\n%d\n1\n__data\n", time.Now().Unix())), 0o660)
	}
	if err == nil {
		err = os.Rename(tmp, data)
	}
	if err != nil {
		os.Remove(tmp)
		os.Remove(info)
		os.Remove(dir) // only when empty
	}
	return err
}

// cacheTemp is a folder for unfinished bundles on the same filesystem as the game's Unity cache
// (<files>/UnityCache/Shared): <files>/barcarolle/<name>. The app's private folder is on another one, and a
// file can't be renamed from there into the cache.
func cacheTemp(unity, name string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(unity)), "barcarolle", name)
}

// adminKeyFile holds the admin page's key, beside server.log: only the game and adb (the phone's owner) can read it.
const adminKeyFile = "admin-key"

// adminKey reads the admin page's key, making one on the first start. Any other app on the phone can reach the
// loopback admin port, so the page needs a secret they can't read.
func adminKey(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) >= 16 {
		return strings.TrimSpace(string(b)), nil
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	key := hex.EncodeToString(b)
	if err := os.WriteFile(path, []byte(key+"\n"), 0o660); err != nil {
		return "", fmt.Errorf("admin key: %w", err)
	}
	return key, nil
}

// cacheBundles is about how many bundles a complete copy of the game's Unity cache holds (17,694 in
// notes/asset_inventory.json); a phone well below it was never given the cache.
const cacheBundles = 17000

// checkUnityCache logs how many bundles the game's Unity cache holds, and marks the ones unused for 30 days as
// used now. The server inside the APK has no bundles of its own: the game loads them from that cache, and a
// missing one leaves its screen closed (a 404 in the log), so a near-empty cache means the player skipped
// copying it. Unity deletes cached bundles unused for 150 days (Caching expirationDelay's default; the game
// keeps it) when the game starts, and the copied ones date from when the original game ran, so without the
// refresh it deleted them (seen on the emulator 2026-12-08: 7,623 of 17,694 gone).
// wifi: an app made for a Wi-Fi transfer, which fetches the missing bundles itself. data: data apps were
// installed (and copied), so the rest is in the ones not installed yet, but for left bundles that are still only
// in the installed ones. A folder with an __info and no __data is no bundle.
func checkUnityCache(dir string, now time.Time, wifi, data bool, left int) {
	n, touched := 0, 0
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "__data" {
			return nil
		}
		n++
		info := filepath.Join(filepath.Dir(p), "__info")
		if t, ok := infoTime(info); ok && now.Sub(t) > 30*24*time.Hour && touchInfo(info, now) == nil {
			touched++
		}
		return nil
	})
	if touched > 0 {
		log.Printf("Unity cache: %d bundles marked as used now (Unity deletes those unused for 150 days)", touched)
	}
	if n < cacheBundles && wifi {
		log.Printf("Unity cache: %d bundles of about 17,700; the Wi-Fi transfer fetches the rest from the PC", n)
		return
	}
	if left > 0 && n+left >= cacheBundles {
		log.Printf("Unity cache: %d bundles of about 17,700; %d more are in the installed data apps: keep those installed", n, left)
		return
	}
	if n < cacheBundles && data {
		log.Printf("WARNING: the game's Unity cache holds only %d bundles of about 17,700: install the data apps "+
			"not installed yet (Barcarolle data 1, 2...) and open the game again; screens whose bundles are missing won't open.", n)
		return
	}
	if n < cacheBundles {
		log.Printf("WARNING: the game's Unity cache (%s) holds only %d bundles of about 17,700: screens whose "+
			"bundles are missing won't open. On the PC, choose 3 in the barcarolle menu (Wi-Fi, USB or data apps).", dir, n)
		return
	}
	log.Printf("Unity cache: %d bundles", n)
}

// A bundle's __info in the Unity cache: "-1", the time it was last used (Unix seconds), the file count,
// then the file names, one per line.
func infoTime(p string) (time.Time, bool) {
	b, err := os.ReadFile(p)
	if err != nil {
		return time.Time{}, false
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) < 2 {
		return time.Time{}, false
	}
	sec, err := strconv.ParseInt(strings.TrimSpace(lines[1]), 10, 64)
	return time.Unix(sec, 0), err == nil
}

func touchInfo(p string, now time.Time) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) < 2 {
		return fmt.Errorf("%s: not a Unity cache entry", p)
	}
	lines[1] = strconv.FormatInt(now.Unix(), 10)
	return os.WriteFile(p, []byte(strings.Join(lines, "\n")), 0o660)
}

// adbTool runs adb for the phone commands (admin, push).
type adbTool struct {
	path, serial string
	dirs         []string // more folders whose platform-tools/ may hold adb (the menu's folder)
}

func adbFlags(fs *flag.FlagSet) *adbTool {
	t := &adbTool{}
	fs.StringVar(&t.path, "adb", "", "the adb program (default: adb on the PATH)")
	fs.StringVar(&t.serial, "s", "", "the phone's serial, when adb sees more than one device (adb devices)")
	return t
}

func (t *adbTool) args(a []string) []string {
	if t.serial != "" {
		a = append([]string{"-s", t.serial}, a...)
	}
	return a
}

func (t *adbTool) find() error {
	if t.path != "" {
		return nil
	}
	if p, err := exec.LookPath("adb"); err == nil {
		t.path = p
		return nil
	}
	// The platform tools unzipped next to this program, as a player on Windows is likely to do, or
	// downloaded by the menu.
	name := "adb"
	if runtime.GOOS == "windows" {
		name = "adb.exe"
	}
	var dirs []string
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe), filepath.Join(filepath.Dir(exe), "platform-tools"))
	}
	for _, d := range t.dirs {
		dirs = append(dirs, filepath.Join(d, "platform-tools"))
	}
	for _, dir := range dirs {
		if st, err := os.Stat(filepath.Join(dir, name)); err == nil && !st.IsDir() {
			t.path = filepath.Join(dir, name)
			return nil
		}
	}
	return errors.New("adb not found: install the Android SDK platform tools (put their folder on the PATH or " +
		"next to this program, as platform-tools/), or pass -adb PATH")
}

// run runs adb and returns its output.
func (t *adbTool) run(a ...string) ([]byte, error) {
	out, err := exec.Command(t.path, t.args(a)...).Output()
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
		err = fmt.Errorf("adb %s: %v: %s", strings.Join(a, " "), err, strings.TrimSpace(string(ee.Stderr)))
	}
	return out, err
}

// phoneFiles is the game's external files folder on the phone, as adb's shell sees it.
const phoneFiles = "/sdcard/Android/data/" + gamePackage + "/files"

// phoneKey reads the admin key of the server inside the APK; it exists once the game has started with that APK.
func (t *adbTool) phoneKey() (string, error) {
	keyPath := phoneFiles + "/barcarolle/" + adminKeyFile
	out, err := t.run("exec-out", "cat", keyPath)
	key := strings.TrimSpace(string(out))
	if err != nil || len(key) != 32 || strings.Trim(key, "0123456789abcdef") != "" {
		if err == nil {
			err = errors.New(strings.TrimSpace(string(out)))
		}
		return "", fmt.Errorf("the server inside the APK hasn't run on this phone (no %s): install the standalone APK and "+
			"start the game once (%v)", keyPath, err)
	}
	return key, nil
}

// phoneAdmin opens the admin page of the server inside the APK in this PC's browser: adb forwards a local port
// to the phone's admin port and reads the key (which only the game and adb can read).
func phoneAdmin(args []string) error {
	fs := flag.NewFlagSet("admin", flag.ExitOnError)
	adb := adbFlags(fs)
	port := fs.Int("port", 8091, "the port on this PC (8081 is the desktop server's own admin page)")
	fs.Parse(args)
	if err := adb.find(); err != nil {
		return err
	}
	return openPhoneAdmin(adb, *port)
}

// openPhoneAdmin forwards the phone's admin page to this PC and opens it with the phone's key.
func openPhoneAdmin(adb *adbTool, port int) error {
	key, err := adb.phoneKey()
	if err != nil {
		return err
	}
	if _, err := adb.run("forward", fmt.Sprintf("tcp:%d", port), "tcp:8081"); err != nil {
		return err
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/admin/", port)
	fmt.Printf("The phone's admin page is at %s (forwarded by adb while the phone stays connected).\n", url)
	fmt.Println("Opening it in the browser with the phone's key; the browser then keeps it in a cookie.")
	openBrowser(url + "?key=" + key)
	return nil
}

// phonePush copies the data folder's bundle cache onto the phone, into the server's import folder (adb can't
// write into the game's Unity cache; the server moves the bundles there at its next start). Only bundles the
// phone lacks are sent, unless -all.
func phonePush(args []string) error {
	fs := flag.NewFlagSet("push", flag.ExitOnError)
	data := fs.String("data", "", "data folder")
	adb := adbFlags(fs)
	all := fs.Bool("all", false, "send every bundle, even those the phone has")
	fs.Parse(args)
	if err := adb.find(); err != nil {
		return err
	}
	return pushBundles(resolve(*data), adb, *all)
}

// pushBundles sends the bundles the phone lacks into the server's import folder (files/barcarolle/cache/);
// the server inside the APK moves them into the game's Unity cache at its next start.
func pushBundles(l layout, adb *adbTool, all bool) error {
	local, err := listBundles(l.cache)
	if err != nil || len(local) == 0 {
		return fmt.Errorf("no bundles in %s (%v): run barcarolle setup first", l.cache, err)
	}
	if _, err := adb.phoneKey(); err != nil { // the game made its folders, so they belong to it, not to adb
		return err
	}
	if _, err := adb.run("shell", "am", "force-stop", gamePackage); err != nil {
		return err
	}
	game, waiting := map[string]int64{}, map[string]int64{}
	dst := phoneFiles + "/barcarolle/cache"
	list := func() (err error) {
		if game, err = bundlesOn(adb, phoneFiles+"/UnityCache/Shared"); err == nil {
			waiting, err = bundlesOn(adb, dst)
		}
		return err
	}
	// Leftovers of a push that was cut off.
	staging := filepath.Join(l.dir, ".push")
	os.RemoveAll(staging)
	adb.run("shell", "rm -rf "+partDir)
	if !all {
		if err := retry(list); err != nil {
			return err
		}
	}
	missing, size := missingBundles(local, game, waiting)
	fmt.Printf("bundles: %d in %s, %d on the phone, %d to send (%s)\n", len(local), l.cache, len(local)-len(missing),
		len(missing), human(size))
	if len(missing) == 0 {
		fmt.Println("The phone has every bundle.")
		return nil
	}
	defer os.RemoveAll(staging)
	fmt.Println("sending (all of the game data takes a few minutes, up to 15 with a slow cable)...")
	if out, _ := adb.run("shell", "command -v tar"); strings.Contains(string(out), "tar") {
		err = sendParts(adb, l.cache, staging, dst, missing, partSize)
	} else {
		err = pushFolder(l, adb, staging, dst, missing)
	}
	if err != nil {
		return err
	}
	if err := retry(list); err != nil {
		return err
	}
	if left, _ := missingBundles(local, game, waiting); len(left) > 0 {
		return fmt.Errorf("%d bundles didn't arrive on the phone: run this again", len(left))
	}
	fmt.Println("Done. Start the game: its server moves the bundles into the game's cache (about a minute for all of them).")
	return nil
}

type cachedBundle struct {
	rel  string // <name>/<hash128>, slash-separated
	size int64
}

// listBundles lists the <name>/<hash128> folders of a Unity cache that hold a __data.
func listBundles(dir string) ([]cachedBundle, error) {
	var out []cachedBundle
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() && d.Name() == "__data" {
			rel, _ := filepath.Rel(dir, filepath.Dir(p))
			fi, _ := d.Info()
			var n int64
			if fi != nil {
				n = fi.Size()
			}
			out = append(out, cachedBundle{filepath.ToSlash(rel), n})
		}
		return nil
	})
	return out, err
}

// linkBundles hard-links the files of the bundles from src into dst (same layout).
func linkBundles(src, dst string, bundles []cachedBundle) error {
	for _, b := range bundles {
		rel := b.rel
		from, to := filepath.Join(src, filepath.FromSlash(rel)), filepath.Join(dst, filepath.FromSlash(rel))
		if err := os.MkdirAll(to, 0o755); err != nil {
			return err
		}
		entries, err := os.ReadDir(from)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := os.Link(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
