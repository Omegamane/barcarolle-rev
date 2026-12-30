// Command server is the Grisaia Barcarolle X replacement server, run from the repository (repo layout).
//
//	go run ./cmd/server [-addr :8080]
//
// It serves the app API (/api/<Endpoint>), the asset CDN (/AssetBundles/DmmAndroid/...) from
// raw/UnityCache/Shared plus the generated manifest (barcarolle prepare), and logs every
// request to logs/server-<date>.jsonl. Paths default to the repo layout; run it from the repo root.
// cmd/barcarolle is the same server as a desktop program with one data folder.
package main

import (
	"flag"
	"log"
	"path/filepath"
	"time"

	"barcarolle-rev/internal/app"
)

func main() {
	o := app.Defaults()
	// IPv4 on purpose: the emulator reaches WSL as 10.0.2.2 through WSL's localhost forwarding, which
	// worked for tools/logserver.py on 0.0.0.0 but refused connections while Go listened on [::]:8080.
	flag.StringVar(&o.Addr, "addr", o.Addr, "listen address (IPv4; use [::]:port for IPv6)")
	flag.StringVar(&o.MasterDir, "master", o.MasterDir, "master data cache files (m!N)")
	flag.StringVar(&o.CacheDir, "cache", o.CacheDir, "Unity bundle cache")
	flag.StringVar(&o.BundleDeps, "bundles", o.BundleDeps, "bundle list (barcarolle prepare)")
	flag.StringVar(&o.RebuiltDir, "rebuilt", o.RebuiltDir, "rebuilt UI bundles and their bundles.json (barcarolle prepare)")
	flag.StringVar(&o.Manifest, "manifest", o.Manifest, "manifest bundle (barcarolle prepare)")
	flag.StringVar(&o.DB, "db", o.DB, "player data file")
	flag.StringVar(&o.LogDir, "log-dir", o.LogDir, "JSONL request log directory")
	flag.IntVar(&o.UnknownCode, "error-code", o.UnknownCode, "X-Error-Code for unknown endpoints")
	flag.BoolVar(&o.Strict, "strict", false, "no generic replies: endpoints without a handler get -error-code")
	flag.IntVar(&o.DevGrant, "dev-grant", 0, "dev only: give this ownerUniqueId a test pack of items at startup (restart the app after; the admin page's Test pack does the same)")
	flag.StringVar(&o.AdminAddr, "admin", o.AdminAddr, "admin page and API listen address (loopback only; empty = off)")
	flag.StringVar(&o.CalendarPath, "calendar", o.CalendarPath, "event calendar chosen in the admin page")
	flag.StringVar(&o.PublicURL, "public-url", o.PublicURL, "address the device reaches this server at (the APK's patched root); the help screen's pages are linked under it")
	flag.StringVar(&o.HelpDir, "help-dir", o.HelpDir, "help pages that replace the official site's (missing ones get a placeholder)")
	flag.BoolVar(&o.SkipTutorial, "skip-tutorial", false, "create new guests with the tutorial done (no prologue); the default needs the current patched APK")
	flag.StringVar(&o.Translation, "translation", "", "folder with a translation made by cmd/translate (default: the original Japanese)")
	clock := flag.String("clock", "", `dev only: run at another time, for time-based checks: "+50w", "+1d12h" or a time in Japan, "2027-01-04 04:58" (needs its own -db, -calendar and -log-dir)`)
	flag.Parse()
	o.TranslationState = filepath.Join(filepath.Dir(o.DB), "translation.json")
	if *clock != "" {
		off, err := setClock(&o, *clock)
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("CLOCK MOVED %v ahead: it is %s in Japan for this server and the game", off.Round(time.Minute), o.Now().In(jst).Format("2006-01-02 (Mon) 15:04"))
	}
	log.Fatal(app.Run(o, nil))
}
