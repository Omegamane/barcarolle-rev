// Package app starts the whole server (game API, asset CDN, admin page) from a set of paths. It is
// shared by cmd/server (repo layout, flags) and cmd/barcarolle (the desktop program, one data folder).
package app

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"barcarolle-rev/internal/apicodec"
	"barcarolle-rev/internal/gamedata"
	"barcarolle-rev/internal/master"
	"barcarolle-rev/internal/server"
	"barcarolle-rev/internal/store"
	"barcarolle-rev/internal/translation"
)

// Options are the server's paths and switches (cmd/server's flags).
type Options struct {
	Addr          string // game API + CDN listen address (IPv4 unless it starts with "[")
	MasterDir     string // master data cache files (m!N)
	CacheDir      string // Unity bundle cache (<name>/<hash128>/__data)
	CacheFallback string // a second one, tried when CacheDir lacks a bundle
	// BundleFetch fetches a bundle found in neither (server.Config.BundleFetch).
	BundleFetch func(name, hash128 string) (string, error)
	BundleDeps  string // bundle list (barcarolle prepare)
	RebuiltDir  string // rebuilt bundles and their bundles.json (barcarolle prepare)
	// KeepDir holds copies (<name>/<hash128>/__data) served in place of CacheDir's: for the phone, where
	// CacheDir is the game's own cache and the game deletes the NestedBundles from it.
	KeepDir      string
	Manifest     string // generated DmmAndroid manifest bundle (barcarolle prepare)
	DB           string // player data file
	LogDir       string // JSONL request logs
	UnknownCode  int    // X-Error-Code for unknown endpoints
	Strict       bool   // no generic replies
	DevGrant     int    // give this owner a test pack at startup
	AdminAddr    string // admin page (loopback only; empty = off)
	AdminKey     string // required by the admin page when set (server.Config.AdminKey)
	AdminLink    string // hash of the private link's code (server.Config.AdminLinkHash)
	CalendarPath string // event calendar chosen in the admin page
	PublicURL    string // address the device reaches this server at (help pages are linked under it)
	HelpDir      string // help pages that replace the official site's
	SkipTutorial bool   // new guests start with the tutorial done

	// Translation is a folder made by cmd/translate: translated bundles, their manifest, master.json ("" = the original
	// only). The player can switch it off and on in the help screen; language.json beside TranslationState keeps that.
	Translation      string
	TranslationState string // versions of the translated master tables ("" = no translation, ever)

	// For replays (internal/replay): a nil Now/Rand means the real clock and crypto/rand; an empty DB
	// keeps players in memory only; an empty LogDir or CalendarPath writes no log or calendar file.
	Now  func() time.Time
	Rand io.Reader
}

// Defaults are cmd/server's defaults (the repo layout).
func Defaults() Options {
	return Options{
		Addr:         "0.0.0.0:8080",
		MasterDir:    "raw/w.dgs.rel.mas",
		CacheDir:     "raw/UnityCache/Shared",
		BundleDeps:   "notes/bundle_deps.json",
		RebuiltDir:   "build/rebuilt",
		Manifest:     "build/assetbundles/DmmAndroid",
		DB:           "state/users.json",
		LogDir:       "logs",
		UnknownCode:  server.ErrDbConnectFailed,
		AdminAddr:    "127.0.0.1:8081",
		CalendarPath: "state/calendar.json",
		PublicURL:    "http://10.0.2.2:8080",
		HelpDir:      "help",
	}
}

// Run loads everything, listens, and serves until a listener fails. ready (may be nil) is called once
// both listeners are up, with the admin page URL ("" when the admin page is off).
func Run(o Options, ready func(adminURL string)) error {
	srv, err := Build(o)
	if err != nil {
		return err
	}
	abs, _ := filepath.Abs(o.LogDir)
	network := "tcp4"
	if strings.HasPrefix(o.Addr, "[") {
		network = "tcp"
	}
	ln, err := net.Listen(network, o.Addr)
	if err != nil {
		return err
	}
	errc := make(chan error, 2)
	adminURL := ""
	if o.AdminAddr != "" {
		if h, _, err := net.SplitHostPort(o.AdminAddr); err != nil || !(h == "localhost" || net.ParseIP(h).IsLoopback()) {
			return fmt.Errorf("admin address %q: must be a loopback address such as 127.0.0.1:8081", o.AdminAddr)
		}
		aln, err := net.Listen("tcp", o.AdminAddr)
		if err != nil {
			return fmt.Errorf("admin: %w", err)
		}
		adminURL = fmt.Sprintf("http://%s/admin/", aln.Addr())
		log.Printf("admin page: %s", adminURL)
		go func() { errc <- serveHTTP(aln, srv.AdminHandler()) }()
	}
	log.Printf("listening on %s (%s), logging to %s", ln.Addr(), network, abs)
	go func() { errc <- serveHTTP(ln, srv) }()
	if ready != nil {
		ready(adminURL)
	}
	return <-errc
}

// Build loads master data, bundles and players and returns the server, without listening.
func Build(o Options) (*server.Server, error) {
	now := o.Now
	if now == nil {
		now = time.Now
	}
	types, err := master.LoadTypes(gamedata.MasterTypes)
	if err != nil {
		return nil, err
	}
	ms, err := master.Load(o.MasterDir, types)
	if err != nil {
		return nil, fmt.Errorf("master data: %w", err)
	}
	log.Printf("master: %d tables from %s (%d newer-build tables skipped)", len(ms.Tables), o.MasterDir, len(ms.Skipped))
	notes, err := ms.ApplyOverrides()
	if err != nil {
		return nil, fmt.Errorf("master overrides: %w", err)
	}
	for _, n := range notes {
		log.Printf("master override: %s", n)
	}
	if n, err := ms.HelpPages(o.PublicURL, now()); err != nil {
		return nil, fmt.Errorf("master override Help: %w", err)
	} else {
		log.Printf("master override: Help: %d topic pages linked to %s/help/", n, strings.TrimRight(o.PublicURL, "/"))
	}
	tr, err := translate(ms, o, now)
	if err != nil {
		return nil, fmt.Errorf("translation: %w", err)
	}
	var cal master.Calendar
	if o.CalendarPath != "" {
		if err := os.MkdirAll(filepath.Dir(o.CalendarPath), 0o755); err != nil {
			return nil, err
		}
		cal, err = server.LoadCalendar(o.CalendarPath)
	}
	if err != nil {
		return nil, fmt.Errorf("calendar: %w", err)
	}
	ms.SetCalendar(cal)
	if cal.Label != "" {
		log.Printf("event calendar moved %d weeks: %s (admin page: back to the normal rotation)", cal.Shift/(7*86400), cal.Label)
	}
	if moved, err := ms.Rotate(now().Unix()); err != nil {
		return nil, fmt.Errorf("event rotation: %w", err)
	} else {
		log.Printf("event rotation (50-week timeline from 2022-04-07, replayed): %s", strings.Join(moved, ", "))
	}

	tables, err := server.LoadTables(gamedata.UserData, gamedata.Responses, gamedata.Endpoints)
	if err != nil {
		return nil, err
	}

	bundles := map[string]server.Bundle{}
	if b, err := os.ReadFile(o.BundleDeps); err != nil {
		log.Printf("bundles: %v (asset CDN disabled)", err)
	} else {
		var list map[string]server.Bundle
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, fmt.Errorf("%s: %w", o.BundleDeps, err)
		}
		for name, v := range list {
			bundles[apicodec.AssetBundleFilePath(name)] = server.Bundle{Name: name, Hash128: v.Hash128}
		}
		log.Printf("bundles: %d from %s", len(bundles), o.CacheDir)
	}
	if o.KeepDir != "" {
		for k, b := range bundles {
			if _, err := os.Stat(filepath.Join(o.KeepDir, filepath.FromSlash(b.Name), b.Hash128, "__data")); err == nil {
				b.Dir, b.Kept = o.KeepDir, true
				bundles[k] = b
			}
		}
	}
	if _, err := addBundles(bundles, o.RebuiltDir, "rebuilt"); err != nil {
		return nil, err
	}
	if tr != nil {
		n, err := addBundles(tr.Bundles, o.Translation, "translated")
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, fmt.Errorf("translation: no bundles in %s (make them with translate build)", o.Translation)
		}
	}
	if _, err := os.Stat(o.Manifest); err != nil {
		log.Printf("manifest: %v (run barcarolle prepare)", err)
	}

	st := store.OpenMemory()
	if o.DB != "" {
		if err := os.MkdirAll(filepath.Dir(o.DB), 0o755); err != nil {
			return nil, err
		}
		if st, err = store.Open(o.DB); err != nil {
			return nil, err
		}
	}
	if o.Rand != nil {
		st.SetRand(o.Rand)
	}
	if o.LogDir != "" {
		if err := os.MkdirAll(o.LogDir, 0o755); err != nil {
			return nil, err
		}
	}

	srv := server.New(server.Config{
		LogDir:           o.LogDir,
		ManifestPath:     o.Manifest,
		CacheDir:         o.CacheDir,
		CacheFallback:    o.CacheFallback,
		BundleFetch:      o.BundleFetch,
		AdminKey:         o.AdminKey,
		AdminLinkHash:    o.AdminLink,
		Bundles:          bundles,
		UnknownErrorCode: o.UnknownCode,
		Strict:           o.Strict,
		CalendarPath:     o.CalendarPath,
		HelpDir:          o.HelpDir,
		Translation:      tr,
		SkipTutorial:     o.SkipTutorial,
		Now:              o.Now,
		Rand:             o.Rand,
	}, ms, st, tables)
	if n, err := srv.UpgradeAccounts(); err != nil {
		return nil, fmt.Errorf("upgrading accounts: %w", err)
	} else if n > 0 {
		log.Printf("accounts: %d given an 8-digit profile ID", n)
	}
	if o.DevGrant != 0 {
		msg, err := srv.DevGrant(o.DevGrant)
		srv.LogAdmin("/admin/api/testpack", fmt.Appendf(nil, `{"owner":%d}`, o.DevGrant), msg, err)
		if err != nil {
			return nil, fmt.Errorf("dev-grant: %w", err)
		}
		log.Printf("dev-grant: %s", msg)
	}
	return srv, nil
}

// addBundles puts a folder's own bundles (its bundles.json, if there is one) in place of the cached ones.
func addBundles(bundles map[string]server.Bundle, dir, what string) (int, error) {
	b, err := os.ReadFile(filepath.Join(dir, "bundles.json"))
	if err != nil {
		return 0, nil
	}
	var list map[string]server.Bundle
	if err := json.Unmarshal(b, &list); err != nil {
		return 0, fmt.Errorf("%s: %w", dir, err)
	}
	for name, v := range list {
		bundles[apicodec.AssetBundleFilePath(name)] = server.Bundle{Name: name, Hash128: v.Hash128, Dir: dir}
	}
	log.Printf("bundles: %d %s from %s", len(list), what, dir)
	return len(list), nil
}

// translate puts the translation's texts into the master tables if the player chose it (or never chose), or takes them
// out again, and returns what the server needs to switch between the two. Without a translation it returns nil.
func translate(ms *master.Set, o Options, now func() time.Time) (*server.Translation, error) {
	if o.TranslationState == "" {
		return nil, nil
	}
	if o.Translation == "" {
		_, _, err := ms.Translate(nil, o.TranslationState, now())
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(o.Translation, "master.json"))
	if err != nil {
		return nil, err
	}
	var texts translation.Master
	if err := json.Unmarshal(b, &texts); err != nil {
		return nil, err
	}
	dir := filepath.Dir(o.TranslationState)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if err := ms.AddLanguageTopic(o.PublicURL); err != nil {
		return nil, err
	}
	choice := filepath.Join(dir, "language.json")
	tr := &server.Translation{
		ManifestPath: filepath.Join(o.Translation, "DmmAndroid"),
		Bundles:      map[string]server.Bundle{},
		On:           server.LoadLanguage(choice),
		ChoicePath:   choice,
		PresentNames: map[string]string{},
		Master: func(on bool) ([]string, error) {
			t := texts
			if !on {
				t = nil
			}
			changed, n, err := ms.Translate(t, o.TranslationState, now())
			if err == nil && on {
				log.Printf("translation: %d texts in the master tables from %s", n, o.Translation)
			}
			return changed, err
		},
	}
	if !tr.On {
		log.Printf("translation: off, Japanese was chosen in the game (help screen, %q)", "言語 / Language")
	}
	for _, table := range []string{"LoginBonus", "BossQuestChallenge"} {
		names, err := ms.OriginalTexts(table, "name")
		if err != nil {
			return nil, err
		}
		for _, n := range names {
			if en, ok := texts[table]["name"][translation.Hash(n)]; ok {
				tr.PresentNames[n] = en
			}
		}
	}
	_, err = tr.Master(tr.On)
	return tr, err
}

// serveHTTP serves h with timeouts on reading requests, so connections that send nothing (or a byte a minute) are
// closed instead of piling up: the game server listens on the LAN. Writes have no limit (bundles are large).
func serveHTTP(ln net.Listener, h http.Handler) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 20 * time.Second, ReadTimeout: 2 * time.Minute,
		IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	return srv.Serve(ln)
}

// NestedBundles returns the bundles stored inside another bundle's cache folder once its
// ".assetbundle" is dropped (battle/screen_effect/burst_cutin/1.assetbundle under
// battle/screen_effect/burst_cutin.assetbundle). The client calls Caching.ClearOtherCachedVersions
// after downloading a bundle (FileManager.loadAssetBundleFile), and Unity then takes such a folder
// for an old version and deletes it: the game asks for the bundle again at every use (21 times on
// 12-06..08), so the server needs a copy outside the game's cache. Seen on the emulator 2026-12-16.
func NestedBundles(names []string) []string {
	bases := map[string]bool{}
	for _, n := range names {
		if b, ok := strings.CutSuffix(n, ".assetbundle"); ok {
			bases[b] = true
		}
	}
	var out []string
	for _, n := range names {
		for p := path.Dir(n); p != "." && p != "/"; p = path.Dir(p) {
			if bases[p] {
				out = append(out, n)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}
