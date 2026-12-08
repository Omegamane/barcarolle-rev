// Command replay plays the recorded client traffic (logs/server-*.jsonl) back against the current
// server code and compares the answers with a saved run (see internal/replay).
//
//	go run ./cmd/replay -update   # save the current answers as the golden run
//	go run ./cmd/replay           # after a change: what answers changed? (exit 1 if any)
//
// Run it from the repo root. The golden file holds tokens and player data from the logs: it stays
// in build/ (gitignored).
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"barcarolle-rev/internal/app"
	"barcarolle-rev/internal/replay"
)

func main() {
	d := app.Defaults()
	var (
		logs    = flag.String("logs", "logs/server-*.jsonl", "recorded logs (glob; comma-separated for several)")
		golden  = flag.String("golden", "build/replay/golden.jsonl.gz", "saved run to compare with")
		update  = flag.Bool("update", false, "save this run as the golden run instead of comparing")
		out     = flag.String("out", "", "also save this run here (to compare two runs later with -golden)")
		seed    = flag.Uint64("seed", 1, "random source seed (keep it the same between runs)")
		assets  = flag.Bool("assets", false, "also replay CDN requests (bundles, manifest, help pages) and hash the answers")
		show    = flag.Int("show", 15, "changed records to print in full")
		summary = flag.Bool("summary", false, "print the replay summary (skips, error codes unlike the log's)")
	)
	flag.StringVar(&d.MasterDir, "master", d.MasterDir, "master data cache files (m!N)")
	flag.StringVar(&d.CacheDir, "cache", d.CacheDir, "Unity bundle cache")
	flag.StringVar(&d.BundleDeps, "bundles", d.BundleDeps, "bundle list (tools/bundle_deps.py)")
	flag.StringVar(&d.RebuiltDir, "rebuilt", d.RebuiltDir, "rebuilt bundles (tools/rebuild_ui.py)")
	flag.StringVar(&d.Manifest, "manifest", d.Manifest, "generated DmmAndroid manifest bundle")
	flag.StringVar(&d.PublicURL, "public-url", d.PublicURL, "the server address help pages are linked under (as when recorded)")
	flag.BoolVar(&d.SkipTutorial, "skip-tutorial", false, "new guests start with the tutorial done (as the server's -skip-tutorial)")
	flag.Parse()

	var files []string
	for _, g := range strings.Split(*logs, ",") {
		m, err := filepath.Glob(strings.TrimSpace(g))
		if err != nil {
			fail(err)
		}
		sort.Strings(m)
		files = append(files, m...)
	}
	if len(files) == 0 {
		fail(fmt.Errorf("no logs match %q", *logs))
	}

	t0 := time.Now()
	log.SetOutput(io.Discard) // the server's own per-request lines
	e, err := replay.New(d, *seed)
	if err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "replaying %d log file(s): %s\n", len(files), strings.Join(files, ", "))
	rs, err := e.Run(replay.Options{Files: files, Seed: *seed, Assets: *assets, Progress: func(n int) {
		fmt.Fprintf(os.Stderr, "\r%d records", n)
	}})
	fmt.Fprintln(os.Stderr)
	if err != nil {
		fail(err)
	}
	fmt.Printf("replayed in %s\n", time.Since(t0).Round(time.Second))
	if *summary {
		fmt.Print(replay.Summary(rs))
	}
	var names []string
	for _, f := range files {
		names = append(names, filepath.Base(f))
	}
	h := replay.Header{Seed: *seed, Assets: *assets, Files: names}
	if *out != "" {
		if err := replay.Save(*out, h, rs); err != nil {
			fail(err)
		}
		fmt.Printf("saved this run: %s\n", *out)
	}
	if *update {
		if err := replay.Save(*golden, h, rs); err != nil {
			fail(err)
		}
		fmt.Printf("golden run saved: %s (%d records)\n", *golden, len(rs))
		return
	}

	gh, grs, err := replay.Load(*golden)
	if os.IsNotExist(err) {
		fail(fmt.Errorf("%s not found: run once with -update first", *golden))
	} else if err != nil {
		fail(err)
	}
	if gh.Seed != *seed || gh.Assets != *assets || strings.Join(gh.Files, ",") != strings.Join(names, ",") {
		fmt.Printf("note: the golden run used seed %d, assets %v, logs %s\n", gh.Seed, gh.Assets, strings.Join(gh.Files, ", "))
	}
	diffs := replay.Compare(grs, rs)
	if len(diffs) == 0 {
		fmt.Printf("no changes: all %d answers match %s\n", len(rs), *golden)
		return
	}
	byEP := map[string]int{}
	for _, df := range diffs {
		byEP[df.EP]++
	}
	fmt.Printf("%d of %d answers changed (first at %s %s; later ones may follow from it)\n",
		len(diffs), len(rs), diffs[0].Src, diffs[0].EP)
	eps := make([]string, 0, len(byEP))
	for k := range byEP {
		eps = append(eps, k)
	}
	sort.Slice(eps, func(i, j int) bool {
		if byEP[eps[i]] != byEP[eps[j]] {
			return byEP[eps[i]] > byEP[eps[j]]
		}
		return eps[i] < eps[j]
	})
	for _, k := range eps {
		fmt.Printf("  %5d  %s\n", byEP[k], k)
	}
	for i, df := range diffs {
		if i == *show {
			fmt.Printf("... %d more (-show)\n", len(diffs)-i)
			break
		}
		fmt.Printf("#%d %s %s\n", df.N, df.Src, df.EP)
		for _, c := range df.Changes {
			fmt.Printf("    %s\n", c)
		}
	}
	os.Exit(1)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "replay:", err)
	os.Exit(2)
}
