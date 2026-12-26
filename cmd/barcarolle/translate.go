package main

// The translators' editor (internal/transedit) for players: it reads the texts from their prepared game files, starts
// from the draft inside this program, and makes the translated files that "serve -translated" uses.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"

	"barcarolle-rev/internal/drafts"
	"barcarolle-rev/internal/transedit"
)

const editorAddr = "127.0.0.1:8090"

func translateCmd(args []string) error {
	fs := flag.NewFlagSet("translate", flag.ExitOnError)
	data := fs.String("data", "", "data folder")
	addr := fs.String("addr", editorAddr, "where the editor's page is; only this computer can open it")
	open := fs.Bool("open", true, "open the page in the browser")
	fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return runEditor(ctx, resolve(*data), *addr, func(url string) {
		fmt.Printf("\n  The editor is at %s\n  Stop:  press Ctrl+C. Everything is saved as you type.\n", url)
		if *open {
			openBrowser(url)
		}
	})
}

// runEditor serves the editor until ctx ends.
func runEditor(ctx context.Context, l layout, addr string, ready func(url string)) error {
	if miss := l.missing(); len(miss) > 0 {
		return errors.New("prepare the game files first (choose 1 in the menu, or: barcarolle prepare)")
	}
	d, err := drafts.English()
	if err != nil {
		return err
	}
	fmt.Println("Reading the game's texts...")
	e, err := transedit.Open(transedit.Paths{Deps: l.deps, Rebuilt: l.rebuilt, Cache: l.cache, Master: l.master,
		Texts: l.texts, Out: l.translated}, d)
	if err != nil {
		return err
	}
	return e.Run(ctx, addr, ready)
}

// hasTranslation reports whether the editor has made the translated files.
func (l layout) hasTranslation() bool { return exists(filepath.Join(l.translated, "bundles.json")) }

func (m *menu) translate() error {
	if err := m.needPrepared(); err != nil {
		return err
	}
	addr := editorAddr
	if c, err := net.Dial("tcp", addr); err == nil {
		c.Close()
		return fmt.Errorf("something already runs at %s: is the editor open in another barcarolle window?", addr)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- runEditor(ctx, m.l, addr, func(url string) {
			fmt.Printf(`
  The editor is at %s (it opens in your browser).
  It shows the game's Japanese beside the English; what you write is saved as you type, in
       %s
  "Build for the game" there makes the files; then choose 6 here to play with them on the emulator.
  Press Enter to stop the editor.
`, url, m.l.texts)
			openBrowser(url)
			close(ready)
		})
	}()
	select {
	case err := <-done:
		return err
	case <-ready:
	}
	m.in.ReadString('\n')
	stop()
	return <-done
}
