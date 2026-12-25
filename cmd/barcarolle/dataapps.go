package main

// Data apps: the game's bundles in a few code-free APKs (internal/apkpatch, dataapk.go), for a phone
// with no network and no cable. The player copies them to the phone any way they like, installs them
// with the game, opens the game once, and uninstalls them: the server inside the game copies their
// bundles into its Unity cache (importDataApps), and fetches the ones the game asks for first.

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"barcarolle-rev/internal/apkpatch"
)

const dataAppsDir = "data-apps"

// dataAppName is the file name of data app i (from 1) of n.
func dataAppName(i, n int) string { return fmt.Sprintf("barcarolle-data-%d-of-%d.apk", i, n) }

func dataAppsCmd(args []string) error {
	fs := flag.NewFlagSet("data-apps", flag.ExitOnError)
	data := fs.String("data", "", "data folder")
	fs.Parse(args)
	l := resolve(*data)
	_, err := makeDataApps(l, false)
	return err
}

// makeDataApps writes the data apps into build/data-apps/ (next to the patched APK) and returns their paths.
func makeDataApps(l layout, quiet bool) ([]string, error) {
	b, err := os.ReadFile(l.deps)
	if err != nil {
		return nil, err
	}
	var deps map[string]struct {
		Hash128 string `json:"hash128"`
	}
	if err := json.Unmarshal(b, &deps); err != nil {
		return nil, fmt.Errorf("%s: %w", l.deps, err)
	}
	var files []apkpatch.DataFile
	var total int64
	for name, d := range deps {
		key := name + "/" + d.Hash128
		p := filepath.Join(l.cache, filepath.FromSlash(key), "__data")
		st, err := os.Stat(p)
		if err != nil {
			continue // not cached here: the game never downloaded it either
		}
		files = append(files, apkpatch.DataFile{Name: apkpatch.DataPrefix + key, Path: p, Size: st.Size()})
		total += st.Size()
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no bundles in %s: prepare the game files first", l.cache)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	var parts [][]apkpatch.DataFile
	var size int64
	for _, f := range files {
		if len(parts) == 0 || size+f.Size > apkpatch.MaxDataPart {
			parts, size = append(parts, nil), 0
		}
		parts[len(parts)-1] = append(parts[len(parts)-1], f)
		size += f.Size
	}
	if len(parts) > len(apkpatch.DataPackages) {
		return nil, fmt.Errorf("the game data needs %d data apps, more than the %d the game looks for", len(parts), len(apkpatch.DataPackages))
	}
	dir := filepath.Join(filepath.Dir(l.out), dataAppsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var old int64 // what earlier data apps in the folder take, replaced below
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			if info, err := e.Info(); err == nil && strings.HasSuffix(e.Name(), ".apk") {
				old += info.Size()
			}
		}
	}
	if free := freeBytes(dir); free >= 0 && total+256<<20 > free+old {
		return nil, fmt.Errorf("not enough space in %s: the data apps need %s, %s free", dir, human(total), human(free+old))
	}
	key, _, err := apkpatch.LoadOrCreateKey(l.key)
	if err != nil {
		return nil, err
	}
	if ents, err := os.ReadDir(dir); err == nil { // a different split leaves no stale part behind
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".apk") {
				os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	// A rising version, so a newer set installs over an older one.
	version := int(time.Now().Unix() / 60)
	var out []string
	for i, part := range parts {
		var sz int64
		for _, f := range part {
			sz += f.Size
		}
		p := filepath.Join(dir, dataAppName(i+1, len(parts)))
		fmt.Printf("  data app %d of %d: %d bundles, %s...\n", i+1, len(parts), len(part), human(sz))
		app := apkpatch.DataApp{Package: apkpatch.DataPackages[i], VersionCode: version, Files: part,
			Label: fmt.Sprintf("Barcarolle data %d of %d", i+1, len(parts))}
		if err := apkpatch.BuildDataApp(p, app, key); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if !quiet {
		fmt.Printf("wrote %d data apps (%s) in %s\n", len(out), human(total), dir)
	}
	return out, nil
}

// ---------------------------------------------------------------------------- on the phone

// dataApps reads the data apps the game found installed (their APK paths, from its start-up code).
type dataApps struct {
	unity, tmp string
	files      map[string]*zip.File // bundle key -> its entry
	readers    []*zip.ReadCloser
	mu         sync.Mutex
	seq        int
	open       sync.RWMutex // held for reading while a copy reads a data app; close takes it
	closed     bool
	slots      chan struct{} // held by each running copy
	free       func() int64  // the free space on the cache's filesystem, -1 when unknown
}

// spareBytes stay free on the phone whatever is copied.
const spareBytes = 256 << 20

// maxCopies run at once. Each looks at the free space before it writes, so without a limit many requests for a
// missing bundle (any app on the phone can send them) could fill the spare space. The largest bundle is 18 MB.
const maxCopies = 8

// freeSpace is freeBytes for a folder that may not exist yet (the Unity cache on the first start after an
// install): the space where it will be made.
func freeSpace(path string) int64 {
	for !exists(path) && filepath.Dir(path) != path {
		path = filepath.Dir(path)
	}
	return freeBytes(path)
}

var errNoSpace = errors.New("not enough space on the phone")

func (d *dataApps) fits(size int64) bool {
	free := d.free()
	return size >= 0 && (free < 0 || size <= free-spareBytes) // a size over 2^63 in a broken data app is negative here
}

// openDataApps opens the data apps at paths (empty ones are those not installed); nil when there are none.
func openDataApps(paths []string, unity string) *dataApps {
	if unity == "" {
		return nil
	}
	d := &dataApps{unity: unity, tmp: cacheTemp(unity, ".data"), files: map[string]*zip.File{},
		slots: make(chan struct{}, maxCopies), free: func() int64 { return freeSpace(unity) }}
	os.RemoveAll(d.tmp)
	for _, p := range paths {
		if p == "" {
			continue
		}
		r, err := zip.OpenReader(p)
		if err != nil {
			log.Printf("data app %s: %v", p, err)
			continue
		}
		d.readers = append(d.readers, r)
		n := 0
		for _, f := range r.File {
			key, ok := strings.CutPrefix(f.Name, apkpatch.DataPrefix)
			if !ok || !validKey(key) {
				continue
			}
			d.files[key] = f
			n++
		}
		log.Printf("data app %s: %d bundles", p, n)
	}
	if len(d.files) == 0 {
		d.close()
		return nil
	}
	return d
}

// validKey reports whether key is "<bundle name>/<hash128>", a path that stays inside the Unity cache.
func validKey(key string) bool {
	return strings.Count(key, "/") >= 1 && filepath.IsLocal(filepath.FromSlash(key)) && !strings.Contains(key, `\`)
}

// close lets the data apps go once every bundle is copied, so uninstalling them frees the space at once.
func (d *dataApps) close() {
	d.open.Lock()
	defer d.open.Unlock()
	d.closed = true
	for _, r := range d.readers {
		r.Close()
	}
}

func (d *dataApps) path(key string) string {
	return filepath.Join(d.unity, filepath.FromSlash(key), "__data")
}

// copy puts one bundle into the Unity cache, unless it is there already.
func (d *dataApps) copy(key string) error {
	if exists(d.path(key)) {
		return nil
	}
	f := d.files[key]
	if f == nil {
		return errors.New("not in the data apps")
	}
	d.slots <- struct{}{}
	defer func() { <-d.slots }()
	if exists(d.path(key)) { // perhaps since a moment ago: another request brought it
		return nil
	}
	d.open.RLock()
	defer d.open.RUnlock()
	if d.closed {
		return errors.New("the data apps are closed")
	}
	if size := int64(f.UncompressedSize64); !d.fits(size) {
		return fmt.Errorf("%w for %s", errNoSpace, human(size))
	}
	if err := os.MkdirAll(d.tmp, 0o770); err != nil {
		return err
	}
	d.mu.Lock()
	d.seq++
	tmp := filepath.Join(d.tmp, fmt.Sprintf("%d.part", d.seq))
	d.mu.Unlock()
	in, err := f.Open() // checks the CRC at the end
	if err != nil {
		return err
	}
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o660)
	if err != nil {
		in.Close()
		return err
	}
	_, err = io.Copy(out, in)
	in.Close()
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return placeBundle(tmp, d.path(key))
}

// fetchBundle is the server's BundleFetch: a bundle the game asks for before the copy reached it.
func (d *dataApps) fetchBundle(name, hash string) (string, error) {
	key := name + "/" + hash
	if err := d.copy(key); err != nil {
		return "", err
	}
	return d.path(key), nil
}

// run copies every bundle the Unity cache lacks, then says the data apps can go. left: how many bundles are
// still only in the data apps (no space for them all, or a copy failed). They stay open then, and fetchBundle
// copies the ones the game asks for.
func (d *dataApps) run() (left int) {
	defer func() {
		if left == 0 {
			d.close()
		}
	}()
	var keys []string
	var size int64
	for k, f := range d.files {
		if !exists(d.path(k)) {
			keys = append(keys, k)
			size += int64(f.UncompressedSize64)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		log.Printf("data apps: the game's cache has all their bundles: uninstall the data apps (Barcarolle data 1, 2...) to free the space")
		return 0
	}
	if !d.fits(size) {
		log.Printf("data apps: not enough space to copy everything: %s needed and 256 MB spare, %s free. Only what the game asks for "+
			"is copied: keep the data apps installed. To copy it all, free some space and open the game again", human(size), human(d.free()))
		return len(keys)
	}
	log.Printf("data apps: copying %d bundles (%s) into the game's cache", len(keys), human(size))
	start := time.Now()
	jobs := make(chan string)
	var wg sync.WaitGroup
	var mu sync.Mutex
	failed, done, noSpace := 0, 0, false
	last := time.Now()
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range jobs {
				mu.Lock()
				full := noSpace
				mu.Unlock()
				err := errNoSpace // once there is no space, the rest isn't tried
				if !full {
					err = d.copy(k)
				}
				mu.Lock()
				if err != nil {
					failed++
					if !noSpace {
						log.Printf("data apps: %s: %v", k, err)
					}
					noSpace = noSpace || errors.Is(err, errNoSpace)
				} else if done++; time.Since(last) > 10*time.Second {
					last = time.Now()
					log.Printf("data apps: %d of %d bundles", done, len(keys))
				}
				mu.Unlock()
			}
		}()
	}
	for _, k := range keys {
		jobs <- k
	}
	close(jobs)
	wg.Wait()
	os.RemoveAll(d.tmp)
	log.Printf("data apps: %d bundles copied, %d failed, in %s", done, failed, time.Since(start).Round(time.Second))
	if failed == 0 {
		log.Printf("data apps: done: uninstall the installed data apps (Barcarolle data 1, 2...) to free the space")
	} else {
		log.Printf("data apps: keep them installed; the game tries the rest again at its next start")
	}
	return failed
}
