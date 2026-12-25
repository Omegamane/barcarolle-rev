package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"barcarolle-rev/internal/msgpack"
)

func TestAdmin(t *testing.T) {
	ts, dir := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	srv.cfg.Now = func() time.Time { return time.Unix(1796612400, 0) } // 2026-12-07 12:00 JST
	srv.cfg.CalendarPath = filepath.Join(dir, "calendar.json")
	srv.master.Rotate(srv.cfg.Now().Unix())
	c := login(t, ts)
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))

	admin := httptest.NewServer(srv.AdminHandler())
	defer admin.Close()
	call := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		var rd *strings.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = strings.NewReader(string(b))
		} else {
			rd = strings.NewReader("")
		}
		req, _ := http.NewRequest(method, admin.URL+path, rd)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var v any
		json.NewDecoder(resp.Body).Decode(&v)
		if resp.StatusCode != want {
			t.Fatalf("%s %s %v: status %d (%v), want %d", method, path, body, resp.StatusCode, v, want)
		}
		m, _ := v.(map[string]any)
		if m == nil {
			m = map[string]any{"value": v}
		}
		return m
	}

	// Guard: loopback Host only, POSTs must be JSON.
	req, _ := http.NewRequest("GET", admin.URL+"/admin/api/players", nil)
	req.Host = "rebind.example:8081"
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("foreign Host: %v %v", resp.StatusCode, err)
	}
	if resp, err := http.Post(admin.URL+"/admin/api/grant", "text/plain", strings.NewReader("{}")); err != nil ||
		resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("form POST: %v %v", resp.StatusCode, err)
	}
	if resp, err := http.Get(admin.URL + "/admin/"); err != nil || resp.StatusCode != 200 {
		t.Errorf("page: %v %v", resp, err)
	}

	players := call("GET", "/admin/api/players", nil, 200)["value"].([]any)
	if len(players) != 1 || int(players[0].(map[string]any)["owner"].(float64)) != oid {
		t.Fatalf("players %v", players)
	}
	if kinds := call("GET", "/admin/api/catalog", nil, 200)["value"].([]any); len(kinds) < 10 {
		t.Errorf("catalog has %d kinds", len(kinds))
	}

	stones := n(c.fetchData("OwnerInfoFetch", "freePaymentStoneCount"))
	call("POST", "/admin/api/grant", map[string]any{"owner": oid, "kind": rewardFreePaymentStone, "amount": 1000}, 200)
	if got := n(c.fetchData("OwnerInfoFetch", "freePaymentStoneCount")); got != stones+1000 {
		t.Errorf("stones %d -> %d", stones, got)
	}
	call("POST", "/admin/api/grant", map[string]any{"owner": oid, "kind": 99, "id": 1, "amount": 1}, 400)
	call("POST", "/admin/api/grant", map[string]any{"owner": 1, "kind": rewardFreePaymentStone, "amount": 1}, 400)

	call("POST", "/admin/api/unlock", map[string]any{"owner": oid, "what": "story"}, 200)
	if got, want := len(c.fetchRows("MainQuestProgressFetch", "episode")), len(srv.rows("MainQuestEpisode")); got != want {
		t.Errorf("story unlock: %d episodes, want %d", got, want)
	}
	call("POST", "/admin/api/unlock", map[string]any{"owner": oid, "what": "units"}, 200)
	if got := len(c.fetchRows("UnitListFetch", "")); got < len(srv.rows("Unit")) {
		t.Errorf("units unlock: %d units", got)
	}
	call("POST", "/admin/api/unlock", map[string]any{"owner": oid, "what": "everything"}, 400)

	// Calendar: open the Christmas raid (raid event 9) now, then go back.
	openRaid := func(id int) bool {
		ev := call("GET", "/admin/api/events", nil, 200)["events"].([]any)
		for _, e := range ev {
			m := e.(map[string]any)
			if m["kind"] == "raid" && int(m["id"].(float64)) == id {
				return m["open"].(bool)
			}
		}
		t.Fatalf("raid %d not listed", id)
		return false
	}
	if openRaid(9) {
		t.Fatal("raid 9 open before the calendar moved")
	}
	call("POST", "/admin/api/calendar", map[string]any{"kind": "raid", "id": 9}, 200)
	if !openRaid(9) {
		t.Error("raid 9 not open after opening it")
	}
	if b, err := os.ReadFile(srv.cfg.CalendarPath); err != nil || !strings.Contains(string(b), "Raid 9") {
		t.Errorf("calendar file: %s %v", b, err)
	}
	if cal, _ := LoadCalendar(srv.cfg.CalendarPath); cal.Revision != 1 || cal.Shift == 0 {
		t.Errorf("saved calendar %+v", cal)
	}
	call("POST", "/admin/api/calendar", map[string]any{"kind": "rotation"}, 200)
	if openRaid(9) {
		t.Error("raid 9 still open after going back to the rotation")
	}
	call("POST", "/admin/api/calendar", map[string]any{"kind": "raid", "id": 77}, 400)

	// Transfer code from the admin page.
	call("POST", "/admin/api/transfercode", map[string]any{"owner": oid, "password": "x"}, 400)
	tc := call("POST", "/admin/api/transfercode", map[string]any{"owner": oid, "password": "pass1234"}, 200)["code"].(string)
	if got := c.fetchData("TransferInfoFetch", "transferCode"); got != tc {
		t.Errorf("transfer code %v, want %s", got, tc)
	}

	// Export, then import into a second account: its login and display id stay, the data comes over.
	resp, err := http.Get(admin.URL + "/admin/api/export?owner=" + fmt.Sprint(oid))
	if err != nil || resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("export: %v %v", resp, err)
	}
	var exp map[string]any
	json.NewDecoder(resp.Body).Decode(&exp)
	resp.Body.Close()
	if _, has := exp["cipherToken"]; has || exp["format"] != accountExportFormat {
		t.Fatalf("export file: %v", exp["format"])
	}
	c2 := login(t, ts)
	oid2 := int(n(c2.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	sid2 := n(c2.fetchData("OwnerInfoFetch", "userSearchId"))
	units := len(c.fetchRows("UnitListFetch", ""))
	call("POST", "/admin/api/import", map[string]any{"owner": oid2, "data": map[string]any{"format": "x"}}, 400)
	call("POST", "/admin/api/import", map[string]any{"owner": oid2, "data": exp}, 200)
	if got := len(c2.fetchRows("UnitListFetch", "")); got != units {
		t.Errorf("after import: %d units, want %d", got, units)
	}
	if got := n(c2.fetchData("OwnerInfoFetch", "freePaymentStoneCount")); got != stones+1000 {
		t.Errorf("after import: %d stones", got)
	}
	if got := int(n(c2.fetchData("OwnerInfoFetch", "ownerUniqueId"))); got != oid2 {
		t.Errorf("after import: owner %d, want %d", got, oid2)
	}
	if got := n(c2.fetchData("OwnerInfoFetch", "userSearchId")); got != sid2 {
		t.Errorf("after import: display id %d, want %d", got, sid2)
	}
	for _, row := range c2.fetchRows("UnitListFetch", "") {
		if int(n(row["ownerUniqueId"])) != oid2 {
			t.Fatalf("imported unit still owned by %v", row["ownerUniqueId"])
		}
	}

	// Reset keeps the login; delete removes the account.
	call("POST", "/admin/api/reset", map[string]any{"owner": oid}, 200)
	if got := len(c.fetchRows("UnitListFetch", "")); got != 2 {
		t.Errorf("after reset: %d units, want the 2 starters", got)
	}
	if got := n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")); int(got) != oid {
		t.Errorf("after reset: owner %d", got)
	}
	call("POST", "/admin/api/delete", map[string]any{"owner": oid}, 200)
	if srv.store.ByOwner(oid) != nil {
		t.Error("account still there after delete")
	}
	if _, code := c.call("POST", "OwnerStartup", msgpack.Map{{Key: "type", Value: 3}}); code != "19000" { // new guest, see api.go
		t.Errorf("OwnerStartup of a deleted account: code %s, want 19000", code)
	}
	call("POST", "/admin/api/delete", map[string]any{"owner": oid}, 400)
}
