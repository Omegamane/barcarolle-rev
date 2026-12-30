// Command translate makes a translation of the game out of text files (internal/translation) and the player's own
// game files. Run it from the repository.
//
//	translate extract story 1000101 1000102   the original texts of adventures, for whoever translates them
//	translate extract master Unit name crownName
//	translate extract ui adventure/common
//	translate stamp                            add the missing hashes of the originals to the text files
//	translate build                            make the folder for `server -translation`
//	translate edit                             the translators' editor, a page in the browser (internal/transedit)
//
// What extract prints is the game's text, and what build makes holds the game's files: never publish either.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"barcarolle-rev/internal/app"
	"barcarolle-rev/internal/drafts"
	"barcarolle-rev/internal/gamedata"
	"barcarolle-rev/internal/master"
	"barcarolle-rev/internal/prepare"
	"barcarolle-rev/internal/transedit"
	"barcarolle-rev/internal/translation"
)

type tool struct {
	o         app.Options
	dir, out  string
	addr      string
	drafts    bool
	all, todo bool
	src       *prepare.Source
	ms        *master.Set
	w         *bufio.Writer
}

func main() {
	log.SetFlags(0)
	t := &tool{o: app.Defaults(), w: bufio.NewWriter(os.Stdout)}
	flag.StringVar(&t.dir, "texts", "translation/en", "folder of the translation's text files")
	flag.StringVar(&t.out, "out", "build/translated/en", "build: folder it makes")
	flag.BoolVar(&t.all, "all", false, "extract story: unit episodes whole, not only up to the first picture (explicit scenes)")
	flag.BoolVar(&t.todo, "todo", false, "extract: only what the text files lack")
	flag.StringVar(&t.addr, "addr", "127.0.0.1:8090", "edit: where the page is; only this computer can open it")
	flag.BoolVar(&t.drafts, "drafts", false, "edit: offer the unchecked English draft where the folder has no text (internal/drafts)")
	flag.Parse()
	err := t.run(flag.Args())
	t.w.Flush()
	if err != nil {
		log.Fatal(err)
	}
}

func (t *tool) run(args []string) (err error) {
	if len(args) == 0 {
		return fmt.Errorf("want extract, stamp, build or edit")
	}
	if t.src, err = prepare.OpenSource(t.o.BundleDeps, t.o.RebuiltDir, t.o.CacheDir, os.Stderr); err != nil {
		return err
	}
	switch args[0] {
	case "extract":
		if len(args) < 3 {
			return fmt.Errorf("want extract story ID..., extract master TABLE [FIELD...] or extract ui BUNDLE...")
		}
		return t.extract(args[1], args[2:])
	case "stamp":
		return t.stamp()
	case "build":
		return t.build()
	case "edit":
		return t.edit()
	}
	return fmt.Errorf("no command %q", args[0])
}

// tables are the master tables as the server starts from.
func (t *tool) tables() (*master.Set, error) {
	if t.ms == nil {
		types, err := master.LoadTypes(gamedata.MasterTypes)
		if err != nil {
			return nil, err
		}
		ms, err := master.Load(t.o.MasterDir, types)
		if err != nil {
			return nil, err
		}
		if _, err := ms.ApplyOverrides(); err != nil {
			return nil, err
		}
		t.ms = ms
	}
	return t.ms, nil
}

func (t *tool) rows(table string) ([]map[string]any, error) {
	ms, err := t.tables()
	if err != nil {
		return nil, err
	}
	tb := ms.Get(table)
	if tb == nil {
		return nil, fmt.Errorf("no master table %s", table)
	}
	return tb.RowMaps()
}

// extract prints key, hash, speaker or object (with a screen's text box, width x height/font size), original,
// translation, with tabs between them.
func (t *tool) extract(kind string, names []string) error {
	have, err := translation.Load(t.dir)
	if os.IsNotExist(err) {
		have, err = &translation.Texts{}, nil
	}
	if err != nil {
		return err
	}
	line := func(key, who, text, done string) {
		if t.todo && done != "" {
			return
		}
		shown := strings.NewReplacer("\n", `\n`, "$n", `\n`, "\t", " ").Replace(text)
		fmt.Fprintf(t.w, "%s\t%s\t%s\t%s\t%s\n", key, translation.Hash(text), who, shown, strings.ReplaceAll(done, "\n", `\n`))
	}
	switch kind {
	case "story":
		harem, err := t.rows("Harem")
		if err != nil {
			return err
		}
		unit := map[int]bool{}
		for _, r := range harem {
			id, err := strconv.Atoi(fmt.Sprint(r["adventureId"]))
			if err != nil {
				return err
			}
			unit[id] = true
		}
		for _, a := range names {
			id, err := strconv.Atoi(a)
			if err != nil {
				return err
			}
			texts, err := t.src.Story(id)
			if err != nil {
				return err
			}
			fmt.Fprintf(t.w, "# story %d\n", id)
			left := 0
			for _, x := range texts {
				if unit[id] && x.Pictured && !t.all {
					left++
					continue
				}
				line(x.Key, x.Speaker, x.Text, have.Story[id][x.Key].Text)
			}
			if left > 0 {
				fmt.Fprintf(t.w, "# %d messages after the first picture left out (-all shows them)\n", left)
			}
		}
	case "master":
		rows, err := t.rows(names[0])
		if err != nil {
			return err
		}
		fields := names[1:]
		if len(fields) == 0 && len(rows) > 0 {
			for f, v := range rows[0] {
				if _, ok := v.(string); ok {
					fields = append(fields, f)
				}
			}
			slices.Sort(fields)
		}
		for _, f := range fields {
			seen := map[string]bool{}
			for _, r := range rows {
				if s, _ := r[f].(string); s != "" && !seen[s] {
					seen[s] = true
					line(f, "", s, have.Master[names[0]][f][translation.Hash(s)])
				}
			}
		}
	case "ui":
		for _, n := range names {
			n = strings.TrimSuffix(n, ".assetbundle") + ".assetbundle"
			texts, err := t.src.UI(n)
			if err != nil {
				return err
			}
			fmt.Fprintf(t.w, "# ui %s\n", n)
			for _, x := range texts {
				b := x.Box
				line(strconv.FormatInt(x.ID, 10), fmt.Sprintf("%s %dx%d/%d", x.Object, b.Width, b.Height, b.Size), x.Text, have.UI[n][x.ID].Text)
			}
		}
	default:
		return fmt.Errorf("no kind %q", kind)
	}
	return nil
}

// stamp gives the lines without a hash the one of the original in that place. Master texts have no place, so
// those must be written with their hash.
func (t *tool) stamp() error {
	return translation.Files(t.dir, func(kind, name, path string) error {
		lines, err := translation.Read(path)
		if err != nil || kind == "speakers" {
			return err
		}
		if !slices.ContainsFunc(lines, func(l translation.Line) bool { return l.Key != "" && l.Hash == "" }) {
			return nil
		}
		orig := map[string]string{}
		switch kind {
		case "story":
			id, err := strconv.Atoi(name)
			if err != nil {
				return fmt.Errorf("%s: not an adventure id", path)
			}
			texts, err := t.src.Story(id)
			if err != nil {
				return err
			}
			for _, x := range texts {
				orig[x.Key] = x.Text
			}
		case "ui":
			texts, err := t.src.UI(name)
			if err != nil {
				return err
			}
			for _, x := range texts {
				orig[strconv.FormatInt(x.ID, 10)] = x.Text
			}
		default:
			return fmt.Errorf("%s: a line without a hash", path)
		}
		n := 0
		for i, l := range lines {
			if l.Key == "" || l.Hash != "" {
				continue
			}
			s, ok := orig[l.Key]
			if !ok {
				return fmt.Errorf("%s: the original has no text %s", path, l.Key)
			}
			lines[i].Hash = translation.Hash(s)
			n++
		}
		log.Printf("%s: %d lines stamped", path, n)
		return translation.Write(path, lines)
	})
}

func (t *tool) build() error {
	texts, err := translation.Load(t.dir)
	if err != nil {
		return err
	}
	if texts.Unhashed > 0 {
		return fmt.Errorf("%d lines without a hash: run translate stamp first", texts.Unhashed)
	}
	problems, err := prepare.Translate(prepare.TranslateOptions{Deps: t.o.BundleDeps, Rebuilt: t.o.RebuiltDir,
		Cache: t.o.CacheDir, Out: t.out, Texts: texts, Log: os.Stderr})
	if err != nil {
		return err
	}
	more, err := t.unused(texts.Master)
	if err != nil {
		return err
	}
	for _, p := range append(problems, more...) {
		fmt.Fprintln(t.w, p)
	}
	fmt.Fprintf(t.w, "%s: %d adventures, %d tables, %d screens; %d problems\n", filepath.Clean(t.out), len(texts.Story),
		len(texts.Master), len(texts.UI), len(problems)+len(more))
	return nil
}

// unused lists the master texts whose original isn't in the table (any more).
func (t *tool) unused(texts translation.Master) (out []string, err error) {
	for table, fields := range texts {
		rows, err := t.rows(table)
		if err != nil {
			return nil, err
		}
		for f, byHash := range fields {
			seen := map[string]bool{}
			for _, r := range rows {
				if s, ok := r[f].(string); ok {
					seen[translation.Hash(s)] = true
				}
			}
			for h := range byHash {
				if !seen[h] {
					out = append(out, fmt.Sprintf("%s.%s %s: no such original", table, f, h))
				}
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// edit serves the editor until it is stopped.
func (t *tool) edit() error {
	var d *translation.Texts
	if t.drafts {
		var err error
		if d, err = drafts.English(); err != nil {
			return err
		}
	}
	e, err := transedit.Open(transedit.Paths{Deps: t.o.BundleDeps, Rebuilt: t.o.RebuiltDir, Cache: t.o.CacheDir, Master: t.o.MasterDir,
		Texts: t.dir, Out: t.out}, d)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return e.Run(ctx, t.addr, func(url string) {
		log.Printf("The editor is at %s (texts in %s). Ctrl+C stops it; everything is saved as you type.", url, t.dir)
	})
}
