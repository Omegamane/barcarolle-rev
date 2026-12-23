package main

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The bundles go to the phone in tar files of about partSize, unpacked there one by one. `adb push` of the folder
// itself is slow for so many small files, and an adb.exe called from WSL sends nothing for minutes.
const partSize = 500 << 20

// phoneTmp is the folder on the phone that adb can always write to.
const phoneTmp = "/data/local/tmp"

// partDir holds the part being unpacked. Only adb may enter it (mode 700): adb gives the file itself to everyone.
const partDir = phoneTmp + "/barcarolle-push"

// pushTries and pushWait: how often and how far apart a part is tried again (a loose cable, WSL's link to Windows).
const pushTries = 5

var pushWait = 5 * time.Second

// errPhone is a failure on the phone itself (a full disk, say): trying again wouldn't help.
var errPhone = errors.New("the phone couldn't unpack it")

// bundlesOn lists the bundles (<name>/<hash128>) in a folder of the phone, with the size of their __data.
func bundlesOn(adb *adbTool, dir string) (map[string]int64, error) {
	out, err := adb.run("shell", "if cd "+dir+" 2>/dev/null; then find . -name __data -exec stat -c '%s %n' {} +; fi; echo end")
	if err != nil {
		return nil, err
	}
	list, ok := parseBundles(string(out))
	if !ok {
		return nil, fmt.Errorf("adb didn't list %s completely", dir)
	}
	return list, nil
}

// parseBundles reads bundlesOn's lines "<size> ./<name>/<hash128>/__data"; ok is false if the last line is missing.
func parseBundles(out string) (list map[string]int64, ok bool) {
	list = map[string]int64{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "end" {
			return list, true
		}
		size, name, _ := strings.Cut(line, " ")
		n, err := strconv.ParseInt(size, 10, 64)
		if rel, isData := strings.CutSuffix(strings.TrimPrefix(name, "./"), "/__data"); err == nil && isData {
			list[rel] = n
		}
	}
	return list, false
}

// missingBundles returns the bundles of local that are neither in the game's cache nor, complete, in the
// server's import folder (a push that was cut off can leave a short file there).
func missingBundles(local []cachedBundle, game, waiting map[string]int64) (missing []cachedBundle, size int64) {
	for _, b := range local {
		if _, ok := game[b.rel]; ok {
			continue
		}
		if n, ok := waiting[b.rel]; ok && n == b.size {
			continue
		}
		missing = append(missing, b)
		size += b.size
	}
	return missing, size
}

// splitParts groups the bundles into parts of at most limit bytes (a larger bundle gets a part of its own).
func splitParts(bundles []cachedBundle, limit int64) [][]cachedBundle {
	var parts [][]cachedBundle
	var size int64
	for _, b := range bundles {
		if len(parts) == 0 || size+b.size > limit {
			parts, size = append(parts, nil), 0
		}
		parts[len(parts)-1] = append(parts[len(parts)-1], b)
		size += b.size
	}
	return parts
}

// writePart packs the bundles' files into a tar file. Group write access lets the game's server move them.
func writePart(file, cache string, bundles []cachedBundle) (err error) {
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	w := tar.NewWriter(f)
	for _, b := range bundles {
		dir := filepath.Join(cache, filepath.FromSlash(b.rel))
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: b.rel + "/", Mode: 0o770, Format: tar.FormatGNU}); err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !e.Type().IsRegular() { // a link could lead to any file on this PC
				continue
			}
			if err := addFile(w, filepath.Join(dir, e.Name()), path.Join(b.rel, e.Name())); err != nil {
				return err
			}
		}
	}
	return w.Close()
}

func addFile(w *tar.Writer, file, name string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: st.Size(), Mode: 0o660,
		ModTime: st.ModTime().Truncate(time.Second), Format: tar.FormatGNU}); err != nil {
		return err
	}
	_, err = io.Copy(w, f)
	return err
}

// sendParts copies the bundles into the phone's folder dst, part by part; staging is a folder on this PC for
// the part being sent.
func sendParts(adb *adbTool, cache, staging, dst string, bundles []cachedBundle, limit int64) error {
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return err
	}
	makeDir := func() error {
		out, err := adb.run("shell", "rm -rf "+partDir+"; mkdir -m 700 "+partDir+" && echo made")
		if err == nil && !strings.Contains(string(out), "made") {
			err = fmt.Errorf("can't make the folder %s on the phone", partDir)
		}
		return err
	}
	if err := retry(makeDir); err != nil {
		return err
	}
	var total, sent int64
	for _, b := range bundles {
		total += b.size
	}
	file, remote := filepath.Join(staging, "part.tar"), partDir+"/part.tar"
	defer os.Remove(file)
	defer adb.run("shell", "rm -rf "+partDir)
	parts := splitParts(bundles, limit)
	for i, part := range parts {
		fmt.Printf("part %d of %d...\n", i+1, len(parts))
		var size int64
		for _, b := range part {
			size += b.size
		}
		if free := freeBytes(staging); free >= 0 && size+size/8+64<<20 > free+fileSize(file) {
			return fmt.Errorf("not enough free space in %s for a part of %s (%s free)", staging, human(size), human(free))
		}
		if err := writePart(file, cache, part); err != nil {
			return err
		}
		if err := retry(func() error { return sendPart(adb, file, remote, dst) }); err != nil {
			return fmt.Errorf("part %d of %d: %w (run this again: it goes on where it stopped)", i+1, len(parts), err)
		}
		sent += size
		fmt.Printf("  %s of %s copied\n", human(sent), human(total))
	}
	return nil
}

func sendPart(adb *adbTool, file, remote, dst string) error {
	cmd := exec.Command(adb.path, adb.args([]string{"push", file, remote})...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr // adb shows its progress
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("adb push: %w", err)
	}
	// The last word tells whether it worked: an error from adb itself is then a lost connection. For the umask, see
	// shareWithAdb.
	out, err := adb.run("shell", "umask 007; mkdir -p "+dst+" && tar -xf "+remote+" -C "+dst+" 2>&1 && echo unpacked || echo failed")
	if err != nil {
		return err
	}
	switch text := strings.TrimSpace(string(out)); {
	case strings.HasSuffix(text, "unpacked"):
		return nil
	case strings.HasSuffix(text, "failed"):
		return fmt.Errorf("%w: %s", errPhone, strings.TrimSpace(strings.TrimSuffix(text, "failed")))
	default:
		return fmt.Errorf("adb shell stopped early: %q", text)
	}
}

// retry runs f until it works, pushTries times at most; it gives up at once on errPhone.
func retry(f func() error) (err error) {
	for i := 1; ; i++ {
		if err = f(); err == nil || i == pushTries || errors.Is(err, errPhone) {
			return err
		}
		fmt.Printf("  the connection failed, trying again (%v)\n", err)
		time.Sleep(pushWait)
	}
}

func fileSize(p string) int64 {
	if st, err := os.Stat(p); err == nil {
		return st.Size()
	}
	return 0
}

// pushFolder is the way for phones without tar: adb copies the files one by one.
func pushFolder(l layout, adb *adbTool, staging, dst string, bundles []cachedBundle) error {
	// Hard links of the missing bundles only (no extra disk space); if the disk can't link, send everything.
	src := staging
	if err := linkBundles(l.cache, staging, bundles); err != nil {
		fmt.Printf("  (can't link the files here: %v; sending the whole cache instead)\n", err)
		src = l.cache
	}
	if _, err := adb.run("shell", "mkdir", "-p", dst); err != nil {
		return err
	}
	cmd := exec.Command(adb.path, adb.args([]string{"push", src + string(filepath.Separator) + ".", dst + "/"})...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("adb push: %w", err)
	}
	return nil
}
