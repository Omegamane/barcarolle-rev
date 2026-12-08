package server

// The help screen (menu -> ヘルプ, HelpListScene) lists the Help master table and opens a topic's bodyUrl
// in a WebView. Those pages were on the official site, which closed; master.HelpPages points bodyUrl
// at /help/<the same path> here. A file at Config.HelpDir/<path> is served as is (pages written later
// go there, with their images); otherwise a topic page says the original is no longer available.

import (
	"html/template"
	"net/http"
	"os"
	"path"
	"strings"
)

var helpPage = template.Must(template.New("help").Parse(`<!DOCTYPE html>
<html lang="ja"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>
body { margin: 0; padding: 20px 24px; font-family: sans-serif; background: #f4f8ff; color: #4c4c4c; line-height: 1.7; }
h1 { font-size: 22px; color: #3f5aa8; border-bottom: 2px solid #b8c8f0; padding-bottom: 6px; margin: 0 0 16px; }
.cat { font-size: 14px; color: #8090b8; margin-bottom: 4px; }
p { font-size: 16px; margin: 0 0 12px; }
.note { font-size: 13px; color: #8a8a8a; }
</style></head><body>
{{if .Category}}<div class="cat">{{.Category}}</div>{{end}}
<h1>{{.Title}}</h1>
<p>この項目の説明ページは公式サイトで公開されていましたが、サイトの終了とともに見られなくなりました。</p>
<p class="note">The original help page was hosted on the official site, which has closed. This page is a placeholder.</p>
</body></html>
`))

// helpFile opens rel inside Config.HelpDir, or returns nil. The server listens on the LAN, so rel must not
// reach outside the folder: os.Root refuses ".." and symlinks that leave it, and backslashes and colons
// (path separators and drive letters on Windows, which path.Clean doesn't know) are refused outright.
func (s *Server) helpFile(rel string) (*os.File, os.FileInfo) {
	if s.cfg.HelpDir == "" || rel == "" || strings.ContainsAny(rel, `\:`) {
		return nil, nil
	}
	root, err := os.OpenRoot(s.cfg.HelpDir)
	if err != nil {
		return nil, nil
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		return nil, nil
	}
	if st, err := f.Stat(); err == nil && st.Mode().IsRegular() {
		return f, st
	}
	f.Close()
	return nil, nil
}

// serveHelp answers /help/<path>: a file from Config.HelpDir, or the placeholder page of the Help
// topic whose bodyUrl is this path.
func (s *Server) serveHelp(w http.ResponseWriter, r *http.Request, rec *logRecord) {
	rel := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(r.URL.Path, "/help/")), "/")
	if f, st := s.helpFile(rel); f != nil {
		defer f.Close()
		rec.Note = "help file " + rel
		http.ServeContent(w, r, st.Name(), st.ModTime(), f)
		rec.Response = responseLog{Status: http.StatusOK, Size: int(st.Size())}
		return
	}
	topic, category := s.helpTopic(rel)
	if topic == nil {
		rec.Note = "no help topic"
		s.writePlain(w, rec, http.StatusNotFound, "not found\n")
		return
	}
	data := struct{ Title, Category string }{str(topic["title"]), ""}
	if category != nil {
		data.Category = str(category["caption"])
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	rec.Note = "help placeholder " + data.Title
	rec.Response = responseLog{Status: http.StatusOK, Headers: map[string]string{"Content-Type": "text/html"}}
	if err := helpPage.Execute(w, data); err != nil {
		rec.Note += ": " + err.Error()
	}
}

// helpTopic finds the Help row whose bodyUrl ends in /help/<rel>, and its parent (category) row.
func (s *Server) helpTopic(rel string) (topic, category row) {
	if rel == "" {
		return nil, nil
	}
	for _, h := range s.rows("Help") {
		if strings.HasSuffix(str(h["bodyUrl"]), "/help/"+rel) {
			return h, s.byID("Help", num(h["parentHelpId"]))
		}
	}
	return nil, nil
}
