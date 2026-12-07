package server

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"barcarolle-rev/internal/apicodec"
	"barcarolle-rev/internal/gamedata"
	"barcarolle-rev/internal/master"
	"barcarolle-rev/internal/msgpack"
)

const testPublicURL = "http://10.0.2.2:8080/"

func TestHelpPages(t *testing.T) {
	ts, dir := newTestServer(t)
	defer ts.Close()
	c := &client{t: t, base: ts.URL, token: apicodec.DefaultToken}

	// The Help table the client downloads links its topics here.
	r, code := c.call("POST", "MasterDataDownload", msgpack.Map{{Key: "masterDataType", Value: helpTableID(t)}})
	recs, _ := get(r, "records").([]any)
	if code != "0" || len(recs) < 60 {
		t.Fatalf("Help download: %v, %d records", code, len(recs))
	}
	var linked, offsite int
	for _, rec := range recs[1:] {
		for _, v := range rec.([]any) {
			if u, ok := v.(string); ok && strings.HasPrefix(u, "http") {
				if strings.HasPrefix(u, "http://10.0.2.2:8080/help/") {
					linked++
				} else {
					offsite++
				}
			}
		}
	}
	if linked != 49 || offsite != 0 {
		t.Fatalf("Help bodyUrl: %d linked here, %d elsewhere", linked, offsite)
	}

	fetch := func(p string) (int, string) {
		resp, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	// Placeholder: the topic's title and its category.
	st, body := fetch("/help/gamegaiyou/sekaikan/sekaikan.html")
	if st != 200 || !strings.Contains(body, "<h1>あらすじ</h1>") || !strings.Contains(body, "ゲーム概要") {
		t.Fatalf("placeholder: %d %s", st, body)
	}
	for _, p := range []string{"/help/nothing.html", "/help/", "/help/../../users.json"} {
		if st, _ := fetch(p); st != 404 {
			t.Fatalf("%s: %d, want 404", p, st)
		}
	}
	// A written page replaces the placeholder.
	file := filepath.Join(dir, "help", "gamegaiyou", "sekaikan", "sekaikan.html")
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte("<p>written</p>"), 0o644)
	if st, body := fetch("/help/gamegaiyou/sekaikan/sekaikan.html"); st != 200 || body != "<p>written</p>" {
		t.Fatalf("help file: %d %q", st, body)
	}
}

// helpTableID is the Help table's masterDataType.
func helpTableID(t *testing.T) int {
	t.Helper()
	types, err := master.LoadTypes(gamedata.MasterTypes)
	if err != nil {
		t.Fatal(err)
	}
	for id, name := range types {
		if name == "Help" {
			return id
		}
	}
	t.Fatal("no Help table type")
	return 0
}
