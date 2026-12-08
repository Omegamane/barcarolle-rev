package main

import (
	"archive/zip"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"barcarolle-rev/internal/apkpatch"
	"barcarolle-rev/internal/app"
)

// androidServe is the server inside the APK (patch -standalone), started by the game's Application
// class (internal/apkpatch/dexgen.go) as <nativeLibraryDir>/libbarcarolle.so android -apk ... -files ...
// Nobody reads its stdout or stderr, so everything goes to <files>/barcarolle/server.log. It listens on
// 127.0.0.1 only and exits when the game's process is gone.
func androidServe(args []string) error {
	fs := flag.NewFlagSet("android", flag.ExitOnError)
	apk := fs.String("apk", "", "the installed APK (its "+apkpatch.AssetsDir+" holds the server's data)")
	lib := fs.String("lib", "", "the app's native library folder")
	files := fs.String("files", "", "the app's private files folder")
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

	if sdk := androidSDK(); sdk > 0 && sdk < 30 {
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

	if err := unpackAssets(*apk, dir); err != nil {
		return fmt.Errorf("unpacking the server's data from %s: %w", *apk, err)
	}
	l := packageLayout(dir)
	unity := ""
	if ext := externalFiles(*files); ext != "" {
		unity = filepath.Join(ext, "UnityCache", "Shared")
		go func() {
			importCache(l.cache, unity)
			checkUnityCache(unity, time.Now())
		}()
	}
	pruneLogs(l.logs, 30*24*time.Hour)
	o := app.Defaults()
	o.Addr, o.AdminAddr, o.PublicURL = "127.0.0.1:8080", "127.0.0.1:8081", "http://127.0.0.1:8080"
	o.MasterDir, o.CacheDir, o.BundleDeps, o.RebuiltDir, o.Manifest = l.master, l.cache, l.deps, l.rebuilt, l.manifest
	o.DB, o.CalendarPath, o.LogDir, o.HelpDir = l.db, l.calendar, l.logs, l.help
	o.CacheFallback = unity // bundles not moved yet are in l.cache, the rest in the game's cache
	if o.AdminKey, err = adminKey(filepath.Join(dir, adminKeyFile)); err != nil {
		return err
	}
	err = app.Run(o, func(adminURL string) {
		log.Printf("ready: game server %s, admin page %s (needs the key in %s: open it from a PC with `barcarolle admin`)",
			o.Addr, adminURL, adminKeyFile)
	})
	if errors.Is(err, syscall.EADDRINUSE) {
		log.Printf("%v: a server is already running", err)
		return nil
	}
	return err
}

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
	for _, sub := range []string{"master", "rebuilt", "manifest", "help"} {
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
		to := filepath.Join(dst, rel)
		if _, err := os.Stat(filepath.Join(to, "__data")); err == nil {
			had++
			os.RemoveAll(d)
			continue
		}
		touchInfo(filepath.Join(d, "__info"), time.Now()) // before the game can see it (see checkUnityCache)
		if err := os.MkdirAll(filepath.Dir(to), 0o770); err != nil {
			log.Printf("importing bundles: %v (stopped; the rest are served from %s)", err, src)
			return
		}
		if err := os.Rename(d, to); err != nil {
			log.Printf("importing bundles: %v (stopped; the rest are served from %s)", err, src)
			return
		}
		moved++
	}
	log.Printf("imported %d bundles (%d were already in the game's cache)", moved, had)
	os.RemoveAll(src) // only empty folders and the root __info are left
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
func checkUnityCache(dir string, now time.Time) {
	n, touched := 0, 0
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "__info" || filepath.Dir(p) == dir {
			return nil
		}
		n++
		if t, ok := infoTime(p); ok && now.Sub(t) > 30*24*time.Hour && touchInfo(p, now) == nil {
			touched++
		}
		return nil
	})
	if touched > 0 {
		log.Printf("Unity cache: %d bundles marked as used now (Unity deletes those unused for 150 days)", touched)
	}
	if n < cacheBundles {
		log.Printf("WARNING: the game's Unity cache (%s) holds only %d bundles of about 17,700: screens whose "+
			"bundles are missing won't open. Copy the cache onto the phone (README, \"Server inside the APK\").", dir, n)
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

// phoneAdmin opens the admin page of the server inside the APK in this PC's browser: adb forwards a local port
// to the phone's admin port and reads the key (which only the game and adb can read).
func phoneAdmin(args []string) error {
	fs := flag.NewFlagSet("admin", flag.ExitOnError)
	adb := fs.String("adb", "", "the adb program (default: adb on the PATH)")
	serial := fs.String("s", "", "the phone's serial, when adb sees more than one device (adb devices)")
	port := fs.Int("port", 8091, "the port on this PC (8081 is the desktop server's own admin page)")
	fs.Parse(args)
	if *adb == "" {
		p, err := exec.LookPath("adb")
		if err != nil {
			return errors.New("adb not found: install the Android SDK platform tools, or pass -adb PATH")
		}
		*adb = p
	}
	run := func(a ...string) ([]byte, error) {
		if *serial != "" {
			a = append([]string{"-s", *serial}, a...)
		}
		out, err := exec.Command(*adb, a...).Output()
		if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
			err = fmt.Errorf("adb %s: %v: %s", strings.Join(a, " "), err, strings.TrimSpace(string(ee.Stderr)))
		}
		return out, err
	}
	keyPath := "/sdcard/Android/data/" + gamePackage + "/files/barcarolle/" + adminKeyFile
	out, err := run("exec-out", "cat", keyPath)
	key := strings.TrimSpace(string(out))
	if err != nil || len(key) != 32 || strings.Trim(key, "0123456789abcdef") != "" {
		if err == nil {
			err = errors.New(strings.TrimSpace(string(out)))
		}
		return fmt.Errorf("no admin key on the phone (%s): start the game once with the standalone APK (%v)", keyPath, err)
	}
	if _, err := run("forward", fmt.Sprintf("tcp:%d", *port), "tcp:8081"); err != nil {
		return err
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/admin/", *port)
	fmt.Printf("The phone's admin page is at %s (forwarded by adb while the phone stays connected).\n", url)
	fmt.Println("Opening it in the browser with the phone's key; the browser then keeps it in a cookie.")
	openBrowser(url + "?key=" + key)
	return nil
}

// androidSDK is the phone's API level (getprop ro.build.version.sdk), 0 if unknown.
func androidSDK() int {
	out, err := exec.Command("getprop", "ro.build.version.sdk").Output()
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return n
}
