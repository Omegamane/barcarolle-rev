// Command server is the Grisaia Barcarolle X replacement server (Phase 4).
//
//	go run ./cmd/server [-addr :8080]
//
// It serves the app API (/api/<Endpoint>), the asset CDN (/AssetBundles/DmmAndroid/...) from
// raw/UnityCache/Shared plus the generated manifest (tools/make_manifest.py), and logs every
// request to logs/server-<date>.jsonl. Paths default to the repo layout; run it from the repo root.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"barcarolle-rev/internal/apicodec"
	"barcarolle-rev/internal/gamedata"
	"barcarolle-rev/internal/master"
	"barcarolle-rev/internal/server"
	"barcarolle-rev/internal/store"
)

func main() {
	// IPv4 on purpose: the emulator reaches WSL as 10.0.2.2 through WSL's localhost forwarding, which
	// worked for tools/logserver.py on 0.0.0.0 but refused connections while Go listened on [::]:8080.
	addr := flag.String("addr", "0.0.0.0:8080", "listen address (IPv4; use [::]:port for IPv6)")
	masterDir := flag.String("master", "raw/w.dgs.rel.mas", "master data cache files (m!N)")
	cacheDir := flag.String("cache", "raw/UnityCache/Shared", "Unity bundle cache")
	deps := flag.String("bundles", "notes/bundle_deps.json", "bundle list (tools/bundle_deps.py)")
	manifest := flag.String("manifest", "build/assetbundles/DmmAndroid", "manifest bundle (tools/make_manifest.py)")
	db := flag.String("db", "state/users.json", "player data file")
	logDir := flag.String("log-dir", "logs", "JSONL request log directory")
	unknownCode := flag.Int("error-code", server.ErrDbConnectFailed, "X-Error-Code for unknown endpoints")
	strict := flag.Bool("strict", false, "no generic replies: endpoints without a handler get -error-code")
	devGrant := flag.Int("dev-grant", 0, "dev only: give this ownerUniqueId a test pack of items at startup (restart the app after)")
	flag.Parse()

	types, err := master.LoadTypes(gamedata.MasterTypes)
	if err != nil {
		log.Fatal(err)
	}
	ms, err := master.Load(*masterDir, types)
	if err != nil {
		log.Fatalf("master data: %v", err)
	}
	log.Printf("master: %d tables from %s (%d newer-build tables skipped)", len(ms.Tables), *masterDir, len(ms.Skipped))
	notes, err := ms.ApplyOverrides()
	if err != nil {
		log.Fatalf("master overrides: %v", err)
	}
	for _, n := range notes {
		log.Printf("master override: %s", n)
	}
	if moved, err := ms.Rotate(time.Now().Unix()); err != nil {
		log.Fatalf("event rotation: %v", err)
	} else {
		log.Printf("event rotation (50-week timeline from 2022-04-07, replayed): %s", strings.Join(moved, ", "))
	}

	tables, err := server.LoadTables(gamedata.UserData, gamedata.Responses, gamedata.Endpoints)
	if err != nil {
		log.Fatal(err)
	}

	bundles := map[string]server.Bundle{}
	if b, err := os.ReadFile(*deps); err != nil {
		log.Printf("bundles: %v (asset CDN disabled)", err)
	} else {
		var list map[string]server.Bundle
		if err := json.Unmarshal(b, &list); err != nil {
			log.Fatalf("%s: %v", *deps, err)
		}
		for name, v := range list {
			bundles[apicodec.AssetBundleFilePath(name)] = server.Bundle{Name: name, Hash128: v.Hash128}
		}
		log.Printf("bundles: %d from %s", len(bundles), *cacheDir)
	}
	if _, err := os.Stat(*manifest); err != nil {
		log.Printf("manifest: %v (run tools/make_manifest.py)", err)
	}

	st, err := store.Open(*db)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(*logDir, 0o755); err != nil {
		log.Fatal(err)
	}

	srv := server.New(server.Config{
		LogDir:           *logDir,
		ManifestPath:     *manifest,
		CacheDir:         *cacheDir,
		Bundles:          bundles,
		UnknownErrorCode: *unknownCode,
		Strict:           *strict,
	}, ms, st, tables)
	if *devGrant != 0 {
		msg, err := srv.DevGrant(*devGrant)
		if err != nil {
			log.Fatalf("dev-grant: %v", err)
		}
		log.Printf("dev-grant: %s", msg)
	}
	abs, _ := filepath.Abs(*logDir)
	network := "tcp4"
	if strings.HasPrefix(*addr, "[") {
		network = "tcp"
	}
	ln, err := net.Listen(network, *addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("listening on %s (%s), logging to %s", ln.Addr(), network, abs)
	log.Fatal(http.Serve(ln, srv))
}
