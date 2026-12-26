package transedit

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"barcarolle-rev/internal/gamedata"
	"barcarolle-rev/internal/master"
	"barcarolle-rev/internal/prepare"
	"barcarolle-rev/internal/translation"
)

// Paths says where the player's prepared game files are, and where the translation goes.
type Paths struct {
	Deps, Rebuilt, Cache, Master string // bundle list, rebuilt screens, bundle cache, master data
	Texts                        string // the translation's text files
	Out                          string // what Build makes: the folder for the server
}

// Open reads the game's texts for the editor.
func Open(p Paths, drafts *translation.Texts) (*Editor, error) {
	src, err := prepare.OpenSource(p.Deps, p.Rebuilt, p.Cache, os.Stderr)
	if err != nil {
		return nil, err
	}
	types, err := master.LoadTypes(gamedata.MasterTypes)
	if err != nil {
		return nil, err
	}
	ms, err := master.Load(p.Master, types)
	if err != nil {
		return nil, err
	}
	if _, err := ms.ApplyOverrides(); err != nil {
		return nil, err
	}
	rows := func(table string) ([]map[string]any, error) {
		t := ms.Get(table)
		if t == nil {
			return nil, fmt.Errorf("no master table %s", table)
		}
		return t.RowMaps()
	}
	return New(src, rows, p.Texts, drafts, func(t *translation.Texts) (string, error) {
		var log strings.Builder
		problems, err := prepare.Translate(prepare.TranslateOptions{Deps: p.Deps, Rebuilt: p.Rebuilt, Cache: p.Cache, Out: p.Out, Texts: t, Log: &log})
		if err != nil {
			return "", err
		}
		return strings.Join(append(problems, fmt.Sprintf("%d stories, %d tables of game terms and %d screens; %d problems. Written to %s",
			len(t.Story), len(t.Master), len(t.UI), len(problems), filepath.Clean(p.Out))), "\n"), nil
	})
}

// Run serves the editor at a loopback address until ctx ends, then lets running requests finish. ready gets the
// page's address.
func (e *Editor) Run(ctx context.Context, addr string, ready func(url string)) error {
	host, _, err := net.SplitHostPort(addr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("address %q: want a loopback address such as 127.0.0.1:8090", addr)
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	go e.ReadScreens()
	srv := &http.Server{Handler: e.Handler(), ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(l) }()
	ready("http://" + l.Addr().String() + "/")
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	end, cancel := context.WithTimeout(context.Background(), 30*time.Second) // a build takes seconds
	defer cancel()
	return srv.Shutdown(end)
}
