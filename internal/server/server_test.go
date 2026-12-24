package server

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"barcarolle-rev/internal/apicodec"
	"barcarolle-rev/internal/gamedata"
	"barcarolle-rev/internal/master"
	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const repo = "../.."

type client struct {
	t     *testing.T
	base  string
	token []byte
	sig   string
	sess  string
}

// call seals req like AppApiClient does and returns the opened reply and X-Error-Code.
func (c *client) call(method, ep string, req msgpack.Map) (msgpack.Map, string) {
	c.t.Helper()
	req = append(req, msgpack.KV{Key: "platformType", Value: 3}, msgpack.KV{Key: "ipAddress", Value: "127.0.0.1"},
		msgpack.KV{Key: "fetchPolicy", Value: 1}, msgpack.KV{Key: "supportDataFormat", Value: 1})
	if c.sess != "" {
		req = append(req, msgpack.KV{Key: "loginSessionToken", Value: c.sess})
	}
	d, h, err := apicodec.SealValue(req, c.token)
	if err != nil {
		c.t.Fatal(err)
	}
	var r *http.Request
	if method == http.MethodGet {
		r, _ = http.NewRequest(method, c.base+"/api/"+ep+"?c=1.1&"+apicodec.EncodeForm(d, h), nil)
	} else {
		r, _ = http.NewRequest(method, c.base+"/api/"+ep, strings.NewReader(apicodec.EncodeForm(d, h)))
	}
	auth := "None"
	if c.sig != "" {
		auth = "Guest"
		r.Header.Set("X-User-Signature-Id", c.sig)
	}
	r.Header.Set("X-Authentication-Type", auth)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	code := resp.Header.Get("X-Error-Code")
	if resp.Header.Get("Content-Type") != "text/plain" || resp.Header.Get("X-Server-Time") == "" {
		c.t.Errorf("%s: headers %v", ep, resp.Header)
	}
	if code != "0" {
		return nil, code
	}
	q, _ := url.ParseQuery(string(body))
	v, err := apicodec.OpenValue(q.Get("d"), q.Get("h"), c.token)
	if err != nil {
		c.t.Fatalf("%s: open reply: %v", ep, err)
	}
	return v.(msgpack.Map), code
}

func get(m msgpack.Map, k string) any { v, _ := m.Get(k); return v }

func newTestServer(t *testing.T) (*httptest.Server, string) {
	return newTestServerWith(t, func(c *Config) { c.SkipTutorial = true }) // most tests start past the tutorial
}

func newTestServerWith(t *testing.T, opt func(*Config)) (*httptest.Server, string) {
	if _, err := os.Stat(filepath.Join(repo, "raw", "w.dgs.rel.mas")); err != nil {
		t.Skip("raw/w.dgs.rel.mas not present")
	}
	types, _ := master.LoadTypes(gamedata.MasterTypes)
	ms, err := master.Load(filepath.Join(repo, "raw", "w.dgs.rel.mas"), types)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ms.ApplyOverrides(); err != nil {
		t.Fatal(err)
	}
	if _, err := ms.HelpPages(testPublicURL, time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	tables, err := LoadTables(gamedata.UserData, gamedata.Responses, gamedata.Endpoints)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	bundles := map[string]Bundle{}
	if b, err := os.ReadFile(filepath.Join(repo, "notes", "bundle_deps.json")); err == nil {
		var list map[string]Bundle
		json.Unmarshal(b, &list)
		for n, v := range list {
			bundles[apicodec.AssetBundleFilePath(n)] = Bundle{Name: n, Hash128: v.Hash128}
		}
	}
	cfg := Config{
		LogDir:       dir,
		ManifestPath: filepath.Join(repo, "build", "assetbundles", "DmmAndroid"),
		CacheDir:     filepath.Join(repo, "raw", "UnityCache", "Shared"),
		Bundles:      bundles,
		HelpDir:      filepath.Join(dir, "help"),
	}
	if opt != nil {
		opt(&cfg)
	}
	srv := New(cfg, ms, st, tables)
	return httptest.NewServer(srv), dir
}

func TestBootSequence(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	c := &client{t: t, base: ts.URL, token: apicodec.DefaultToken}

	r, code := c.call("POST", "GameStartup", msgpack.Map{{Key: "token", Value: "echo-me"}})
	if code != "0" || get(r, "token") != "echo-me" || get(r, "ipAddress") == nil {
		t.Fatalf("GameStartup: %v %v", code, r)
	}

	r, code = c.call("POST", "MasterDataDownload", msgpack.Map{{Key: "masterDataType", Value: 114}})
	recs, _ := get(r, "records").([]any)
	if code != "0" || len(recs) != 1 || len(recs[0].([]any)) != 5 {
		t.Fatalf("GameRedirect: %v %v", code, r)
	}

	r, code = c.call("POST", "MasterDataVersionCheck", msgpack.Map{})
	datas, _ := get(r, "datas").([]any)
	if code != "0" || len(datas) < 150 || len(get(r, "header").([]any)) != 4 {
		t.Fatalf("MasterDataVersionCheck: %v, %d rows", code, len(datas))
	}

	r, code = c.call("GET", "MasterDataDownload", msgpack.Map{{Key: "masterDataType", Value: 1}})
	recs, _ = get(r, "records").([]any)
	if code != "0" || len(recs) < 100 {
		t.Fatalf("Unit download: %v, %d records", code, len(recs))
	}
	// GamePublishing (126) is overridden: no row may force an update of the v1.0.5 client.
	r, code = c.call("GET", "MasterDataDownload", msgpack.Map{{Key: "masterDataType", Value: 126}})
	recs, _ = get(r, "records").([]any)
	if code != "0" || len(recs) < 2 {
		t.Fatalf("GamePublishing download: %v %v", code, r)
	}
	for _, row := range recs[1:] {
		if v, _ := msgpack.Int(row.([]any)[2]); v != 0 || row.([]any)[3] != false {
			t.Errorf("GamePublishing row still forces an update: %v", row)
		}
	}
	for _, row := range datas {
		if id, _ := msgpack.Int(row.([]any)[0]); id == 126 {
			if vc, _ := msgpack.Int(row.([]any)[1]); vc < 2 {
				t.Errorf("GamePublishing versionCode not bumped: %d", vc)
			}
		}
	}
	// Gacha (42) holds GachaTable rows in the device cache: replaced by the rebuilt table.
	r, code = c.call("GET", "MasterDataDownload", msgpack.Map{{Key: "masterDataType", Value: 42}})
	recs, _ = get(r, "records").([]any)
	if code != "0" || len(recs) < 50 || recs[0].([]any)[0] != "gachaId" {
		t.Errorf("Gacha should be the rebuilt table: %v, %d records", code, len(recs))
	}
	// Mission (40): the authored replacement. PremiumTarget (212) is still served header-only.
	r, code = c.call("GET", "MasterDataDownload", msgpack.Map{{Key: "masterDataType", Value: 40}})
	if recs, _ = get(r, "records").([]any); code != "0" || len(recs) < 50 || recs[0].([]any)[0] != "missionId" {
		t.Errorf("Mission should be the authored table: %v, %d records", code, len(recs))
	}
	r, code = c.call("GET", "MasterDataDownload", msgpack.Map{{Key: "masterDataType", Value: 212}})
	if recs, _ = get(r, "records").([]any); code != "0" || len(recs) != 1 {
		t.Errorf("PremiumTarget should be header-only: %v, %d records", code, len(recs))
	}
	if _, code = c.call("POST", "MasterDataDownload", msgpack.Map{{Key: "masterDataType", Value: 9999}}); code != "18000" {
		t.Errorf("unknown master type: code %s", code)
	}

	// Fresh guest: OwnerStartup sealed with the built-in token.
	r, code = c.call("POST", "OwnerStartup", msgpack.Map{{Key: "type", Value: 3}, {Key: "id", Value: "app"},
		{Key: "data", Value: "x"}, {Key: "stamp", Value: 1700000000}})
	data, _ := get(r, "data").(msgpack.Map)
	if code != "0" || data == nil {
		t.Fatalf("OwnerStartup: %v %v", code, r)
	}
	tokHex, _ := get(data, "cipherToken").(string)
	tok, err := hex.DecodeString(tokHex)
	if err != nil || len(tok) != 48 {
		t.Fatalf("cipherToken %q", tokHex)
	}
	c.token, c.sig, c.sess = tok, get(data, "userSignatureId").(string), get(data, "loginSessionToken").(string)
	owner, _ := msgpack.Int(get(data, "ownerUniqueId"))

	r, code = c.call("POST", "OwnerInfoFetch", msgpack.Map{})
	od, _ := get(r, "data").(msgpack.Map)
	if code != "0" || get(od, "userName") != starterName || get(od, "ownerUniqueId") != owner {
		t.Fatalf("OwnerInfoFetch: %v %v", code, r)
	}
	if _, ok := get(od, "lastApRecoveryTime").(float64); !ok {
		t.Errorf("UnixTime field must be a float64, got %T", get(od, "lastApRecoveryTime"))
	}

	r, code = c.call("POST", "UnitListFetch", msgpack.Map{})
	units, _ := get(r, "datas").([]any)
	if code != "0" || len(units) != 2 || len(get(r, "header").([]any)) != 10 { // v1.23.0 added levelBreakCount
		t.Fatalf("UnitListFetch: %v %v", code, r)
	}
	r, code = c.call("POST", "PartyListFetch", msgpack.Map{})
	if parties, _ := get(r, "datas").([]any); code != "0" || len(parties) != partyCategoryCount*partiesPerCategory {
		t.Fatalf("PartyListFetch: %v %v", code, r)
	}
	r, code = c.call("POST", "OwnerRecordInfoFetch", msgpack.Map{})
	if step := get(get(r, "data").(msgpack.Map), "tutorialStep"); code != "0" || step != int64(tutorialCompleted) {
		t.Fatalf("OwnerRecordInfoFetch: %v %v", code, r)
	}
	// Generic replies: shape from the extractor's keys.
	r, code = c.call("POST", "EquipmentListFetch", msgpack.Map{})
	for _, k := range []string{"header", "enchantHeader", "weaponDatas", "armorDatas", "enchantDatas"} {
		if _, ok := r.Get(k); !ok || code != "0" {
			t.Errorf("EquipmentListFetch: missing %s (%v)", k, code)
		}
	}
	r, code = c.call("POST", "BattleSessionFetch", msgpack.Map{})
	if get(r, "started") != false || code != "0" {
		t.Errorf("BattleSessionFetch: %v %v", code, r)
	}
	if _, code = c.call("POST", "NoSuchEndpoint", msgpack.Map{}); code != "13000" {
		t.Errorf("unknown endpoint: code %s", code)
	}

	// Next launch: OwnerStartup sealed with the saved cipherToken logs the same guest in.
	r, code = c.call("POST", "OwnerStartup", msgpack.Map{{Key: "type", Value: 3}})
	data, _ = get(r, "data").(msgpack.Map)
	if o, _ := msgpack.Int(get(data, "ownerUniqueId")); code != "0" || o != owner {
		t.Fatalf("re-login: %v %v", code, r)
	}

	// Wrong token for a known signature: authentication failure, not a new account.
	c.token = make([]byte, 48)
	if _, code = c.call("POST", "OwnerInfoFetch", msgpack.Map{}); code != "19000" {
		t.Errorf("bad token: code %s", code)
	}
}

func TestAssets(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	if _, err := os.Stat(filepath.Join(repo, "build", "assetbundles", "DmmAndroid")); err == nil {
		resp, err := http.Get(ts.URL + "/AssetBundles/DmmAndroid/DmmAndroid?param=639321408000000000")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.HasPrefix(string(b), "UnityFS") {
			t.Errorf("manifest: %d", resp.StatusCode)
		}
	}
	// One of the bundles the client asked for on the first run (logs/requests-2026-12-06.jsonl).
	path := "/AssetBundles/DmmAndroid/ui/98f80b2258b7577bef50f183f4177d4769adb800b46e71c7b93d5309aaf8e680.assetbundle"
	resp, err := http.Get(ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(string(b), "UnityFS") {
		t.Errorf("bundle: %d", resp.StatusCode)
	}
	resp, _ = http.Get(ts.URL + "/AssetBundles/DmmAndroid/ui/nope.assetbundle")
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("missing bundle: %d", resp.StatusCode)
	}
}

// login creates a fresh guest on ts and returns a client sealed with its cipherToken.
func login(t *testing.T, ts *httptest.Server) *client {
	t.Helper()
	c := &client{t: t, base: ts.URL, token: apicodec.DefaultToken}
	r, code := c.call("POST", "OwnerStartup", msgpack.Map{{Key: "type", Value: 3}})
	data, _ := get(r, "data").(msgpack.Map)
	if code != "0" || data == nil {
		t.Fatalf("OwnerStartup: %v %v", code, r)
	}
	tok, _ := hex.DecodeString(get(data, "cipherToken").(string))
	c.token, c.sig, c.sess = tok, get(data, "userSignatureId").(string), get(data, "loginSessionToken").(string)
	return c
}

// fetchData returns field k of an endpoint's "data" record.
func (c *client) fetchData(ep, k string) any {
	c.t.Helper()
	r, code := c.call("POST", ep, msgpack.Map{})
	if code != "0" {
		c.t.Fatalf("%s: code %s", ep, code)
	}
	return get(get(r, "data").(msgpack.Map), k)
}

// fetchRows returns an endpoint's list as field maps (header/datas or a prefix like "episode").
func (c *client) fetchRows(ep, prefix string) []map[string]any {
	c.t.Helper()
	r, code := c.call("POST", ep, msgpack.Map{})
	if code != "0" {
		c.t.Fatalf("%s: code %s", ep, code)
	}
	hk, dk := "header", "datas"
	if prefix != "" {
		hk, dk = prefix+"Header", prefix+"Datas"
	}
	h, _ := get(r, hk).([]any)
	var out []map[string]any
	rows, _ := get(r, dk).([]any)
	for _, row := range rows {
		m := map[string]any{}
		for i, v := range row.([]any) {
			m[h[i].(string)] = v
		}
		out = append(out, m)
	}
	return out
}

func n(v any) int64 { x, _ := msgpack.Int(v); return x }

func TestStoryAndBattleLoop(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	c := login(t, ts)

	// Story episode 101 (AdventureOnly): read, then the scenario record.
	if _, code := c.call("POST", "MainQuestRead", msgpack.Map{{Key: "mainQuestEpisodeId", Value: 101}}); code != "0" {
		t.Fatalf("MainQuestRead: %s", code)
	}
	if _, code := c.call("POST", "PlayedMainQuestUpdate", msgpack.Map{{Key: "mainQuestEpisodeId", Value: 101}}); code != "0" {
		t.Fatalf("PlayedMainQuestUpdate: %s", code)
	}
	if v := c.fetchData("OwnerRecordInfoFetch", "lastPlayedMainQuestEpisodeId"); n(v) != 101 {
		t.Errorf("lastPlayedMainQuestEpisodeId = %v", v)
	}
	if _, code := c.call("POST", "ScenarioRead", msgpack.Map{{Key: "adventureId", Value: 1000101},
		{Key: "skipped", Value: true}, {Key: "playNumber", Value: 1}}); code != "0" {
		t.Fatalf("ScenarioRead: %s", code)
	}
	recs := c.fetchRows("ScenarioReadRecordFetch", "")
	if len(recs) != 1 || n(recs[0]["playCount"]) < 1 || n(recs[0]["skipCount"]) != 1 {
		t.Errorf("ScenarioReadRecordFetch: %v", recs)
	}

	// Battle episode 104 (MainQuest 101: wave 1001, 20 AP, 20 user exp, 200 unit exp).
	parties := c.fetchRows("PartyListFetch", "")
	party := parties[0]["partyUniqueId"]
	if _, code := c.call("POST", "UsedPartyUpdate", msgpack.Map{{Key: "partyUniqueId", Value: party}}); code != "0" {
		t.Fatalf("UsedPartyUpdate: %s", code)
	}
	if _, code := c.call("POST", "MainQuestStart", msgpack.Map{{Key: "mainQuestEpisodeId", Value: 101},
		{Key: "partyUniqueId", Value: party}}); code != "30000" {
		t.Errorf("MainQuestStart on a story episode: code %s", code)
	}
	if _, code := c.call("POST", "MainQuestStart", msgpack.Map{{Key: "mainQuestEpisodeId", Value: 104},
		{Key: "partyUniqueId", Value: party}}); code != "0" {
		t.Fatalf("MainQuestStart: %s", code)
	}
	r, _ := c.call("POST", "BattleSessionFetch", msgpack.Map{})
	sess, _ := get(r, "data").(msgpack.Map)
	if get(r, "started") != true || n(get(sess, "mainQuestEpisodeId")) != 104 || n(get(sess, "partyUniqueId")) != n(party) ||
		get(sess, "battleSessionToken") == "" || n(get(sess, "waveId")) != 1001 {
		t.Fatalf("BattleSessionFetch after start: %v", r)
	}
	var drops map[string][][4]int
	if err := json.Unmarshal([]byte(get(sess, "dropResultJson").(string)), &drops); err != nil {
		t.Errorf("dropResultJson: %v", err)
	}
	prog := c.fetchRows("MainQuestProgressFetch", "episode")
	if len(prog) != 2 {
		t.Errorf("progress after start: %v", prog)
	}
	ap0 := n(c.fetchData("OwnerInfoFetch", "ap"))
	money0 := n(c.fetchData("OwnerInfoFetch", "gameMoneyCount"))

	if _, code := c.call("POST", "MainQuestSucceed", msgpack.Map{{Key: "battleSessionToken", Value: "wrong"},
		{Key: "dropBonusBinary", Value: []byte{}}}); code != "21004" {
		t.Errorf("MainQuestSucceed with a wrong token: %s", code)
	}
	// Bonus: Base64 of msgpack [[150], [], [0, 0, 0]].
	bonus, _ := msgpack.Marshal([]any{[]any{150}, []any{}, []any{0, 0, 0}})
	if _, code := c.call("POST", "MainQuestSucceed", msgpack.Map{{Key: "battleSessionToken", Value: get(sess, "battleSessionToken")},
		{Key: "dropBonusBinary", Value: []byte(apicodec.B64Encode(bonus))}}); code != "0" {
		t.Fatalf("MainQuestSucceed: %s", code)
	}
	if r, _ := c.call("POST", "BattleSessionFetch", msgpack.Map{}); get(r, "started") != false {
		t.Errorf("session still open: %v", r)
	}
	// -20 AP, and the level up (1 -> 2) adds UserLevel 2's maxAp (70).
	if ap := n(c.fetchData("OwnerInfoFetch", "ap")); ap != ap0-20+70 {
		t.Errorf("AP %d -> %d, want -20 +70", ap0, ap)
	}
	// 7 wave enemies × 300 + 150 bonus.
	if m := n(c.fetchData("OwnerInfoFetch", "gameMoneyCount")); m != money0+7*300+150 {
		t.Errorf("money %d -> %d", money0, m)
	}
	if e := n(c.fetchData("OwnerInfoFetch", "userExperience")); e != 20 {
		t.Errorf("user exp %d", e)
	}
	if lv := n(c.fetchData("OwnerInfoFetch", "userLevelId")); lv != 2 {
		t.Errorf("user level %d, want 2 (UserLevel 2 needs 20)", lv)
	}
	for _, u := range c.fetchRows("UnitListFetch", "") {
		if n(u["experience"]) != 200 || n(u["unitLevelId"]) < 2 {
			t.Errorf("unit after battle: %v", u)
		}
	}
	cleared := 0
	for _, p := range c.fetchRows("MainQuestProgressFetch", "episode") {
		if n(p["mainQuestProgressStatus"]) == 2 {
			cleared++
		}
	}
	if cleared != 2 {
		t.Errorf("cleared episodes %d, want 2", cleared)
	}

	// A lost battle costs nothing.
	c.call("POST", "MainQuestStart", msgpack.Map{{Key: "mainQuestEpisodeId", Value: 106}, {Key: "partyUniqueId", Value: party}})
	ap1 := n(c.fetchData("OwnerInfoFetch", "ap"))
	r, _ = c.call("POST", "BattleSessionFetch", msgpack.Map{})
	if _, code := c.call("POST", "MainQuestFail", msgpack.Map{{Key: "battleSessionToken",
		Value: get(get(r, "data").(msgpack.Map), "battleSessionToken")}}); code != "0" {
		t.Fatalf("MainQuestFail: %s", code)
	}
	if ap := n(c.fetchData("OwnerInfoFetch", "ap")); ap != ap1 {
		t.Errorf("AP after a loss %d -> %d", ap1, ap)
	}

	// UI state blobs persist.
	if _, code := c.call("POST", "MenuSituationSaveInfoUpdate", msgpack.Map{{Key: "encodedBinary", Value: []byte("abc")}}); code != "0" {
		t.Fatalf("MenuSituationSaveInfoUpdate: %s", code)
	}
	if b, _ := c.fetchData("MenuSituationSaveInfoFetch", "encodedBinary").([]byte); string(b) != "abc" {
		t.Errorf("MenuSituationSaveInfoFetch: %q", b)
	}
}

func TestPartyAndTutorial(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	c := login(t, ts)
	parties := c.fetchRows("PartyListFetch", "")
	pid := parties[1]["partyUniqueId"]
	units := c.fetchRows("UnitListFetch", "")
	u2 := units[1]["unitUniqueId"]
	if _, code := c.call("POST", "PartyOrganize", msgpack.Map{{Key: "partyUniqueId", Value: pid},
		{Key: "unitUniqueIds", Value: []any{u2, 0, 0, 0, 0, 0}}, {Key: "weaponEquipmentUniqueIds", Value: []any{0, 0, 0, 0, 0, 0}},
		{Key: "armorEquipmentUniqueIds", Value: []any{0, 0, 0, 0, 0, 0}}, {Key: "onmyoSkillUniqueIds", Value: []any{0, 0, 0}}}); code != "0" {
		t.Fatalf("PartyOrganize: %s", code)
	}
	if _, code := c.call("POST", "PartyOrganize", msgpack.Map{{Key: "partyUniqueId", Value: pid},
		{Key: "unitUniqueIds", Value: []any{999}}}); code != "21001" {
		t.Errorf("PartyOrganize with an unknown unit: %s", code)
	}
	c.call("POST", "PartyNameChange", msgpack.Map{{Key: "partyUniqueId", Value: pid}, {Key: "name", Value: "B"}})
	for _, p := range c.fetchRows("PartyListFetch", "") {
		if n(p["partyUniqueId"]) == n(pid) && (n(p["unitUniqueId1"]) != n(u2) || n(p["unitUniqueId2"]) != 0 || p["name"] != "B") {
			t.Errorf("party after organize: %v", p)
		}
	}
	c.call("POST", "SettingsChange", msgpack.Map{{Key: "battleSpeed", Value: 3}, {Key: "autoBattleEnabled", Value: true}})
	if v := c.fetchData("SettingsFetch", "battleSpeed"); n(v) != 3 {
		t.Errorf("battleSpeed = %v", v)
	}
	if v := c.fetchData("SettingsFetch", "bgmVolume"); v != float32(1) {
		t.Errorf("bgmVolume changed to %v (%T)", v, v)
	}
	c.call("POST", "SubTutorialRead", msgpack.Map{{Key: "subTutorialIds", Value: []any{22}}})
	c.call("POST", "SubTutorialRead", msgpack.Map{{Key: "subTutorialIds", Value: []any{3, 22}}})
	if v := c.fetchData("OwnerRecordInfoFetch", "readSubTutorialIdCsv"); v != "3,22" {
		t.Errorf("readSubTutorialIdCsv = %v", v)
	}
}

func TestUnitsAndEquipment(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	c := login(t, ts)
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	// One owned weapon first, so the dev pack adds four copies of it.
	owner := srv.store.ByOwner(oid)
	srv.store.Update(func() error { srv.addEquipment(owner, 9, 0); return nil })
	if _, err := srv.DevGrant(oid); err != nil {
		t.Fatal(err)
	}
	money := func() int64 { return n(c.fetchData("OwnerInfoFetch", "gameMoneyCount")) }
	units := c.fetchRows("UnitListFetch", "")
	uid := units[0]["unitUniqueId"] // unit 37, fire (mana 1)

	// Enhance: 2 × item 13 (1000 exp each) + 1 × item 63 (all kinds, 1000).
	if _, code := c.call("POST", "UnitBuildUp", msgpack.Map{{Key: "unitUniqueId", Value: uid},
		{Key: "boostItemIds", Value: []any{13, 63}}, {Key: "useAmounts", Value: []any{2, 1}}}); code != "0" {
		t.Fatalf("UnitBuildUp: %s", code)
	}
	for _, u := range c.fetchRows("UnitListFetch", "") {
		if n(u["unitUniqueId"]) == n(uid) && n(u["experience"]) != 3000 {
			t.Errorf("unit after build up: %v", u)
		}
	}
	for _, b := range c.fetchRows("BoostItemListFetch", "") {
		if id := n(b["boostItemId"]); (id == 13 && n(b["havingCount"]) != 97) || (id == 63 && n(b["havingCount"]) != 98) {
			t.Errorf("boost item after use: %v", b)
		}
	}
	if _, code := c.call("POST", "UnitBuildUp", msgpack.Map{{Key: "unitUniqueId", Value: uid},
		{Key: "boostItemIds", Value: []any{13}}, {Key: "useAmounts", Value: []any{1000}}}); code != "21011" {
		t.Errorf("UnitBuildUp beyond stock: %s", code)
	}

	// Potential: unit 37 is potential group 59; open its first costed node.
	var node int
	for _, p := range srv.where("PotentialPower", "potentialGroupId", 59) {
		node = num(p["potentialNodeId"])
		break
	}
	m0 := money()
	if _, code := c.call("POST", "PotentialOpen", msgpack.Map{{Key: "unitUniqueId", Value: uid},
		{Key: "potentialNodeIds", Value: []any{node}}}); code != "0" {
		t.Fatalf("PotentialOpen: %s", code)
	}
	if money() >= m0 {
		t.Errorf("PotentialOpen cost nothing")
	}
	// The client sends this fetch with the built-in token and no session (seen on the emulator).
	anon := &client{t: t, base: ts.URL, token: apicodec.DefaultToken}
	r, _ := anon.call("POST", "PotentialOpenListFetch", msgpack.Map{{Key: "unitUniqueIds", Value: []any{uid}}})
	if d, _ := get(r, "datas").([]any); len(d) != 1 {
		t.Errorf("PotentialOpenListFetch without a session: %v", r)
	}

	// Core level 1 -> 3 needs 3 + 3 personal cores (material group 31).
	if _, code := c.call("POST", "UnitCoreLevelGrow", msgpack.Map{{Key: "unitUniqueId", Value: uid},
		{Key: "newCoreLevelId", Value: 3}, {Key: "generalCoreUsable", Value: false}}); code != "0" {
		t.Fatalf("UnitCoreLevelGrow: %s", code)
	}
	for _, p := range c.fetchRows("UnitPersonalCoreListFetch", "") {
		if n(p["unitId"]) == 37 && n(p["havingCount"]) != 94 {
			t.Errorf("personal cores after core level 3: %v", p)
		}
	}
	r, code := c.call("POST", "UnitCoreLevelRewardReceive", msgpack.Map{{Key: "unitId", Value: 37}, {Key: "coreLevelIds", Value: []any{2, 3}}})
	if code != "0" || len(get(r, "coreLevelIds").([]any)) != 2 {
		t.Errorf("UnitCoreLevelRewardReceive: %v %v", code, r)
	}
	// The level 5 reward (stones) goes to the present box, once: the client refetches PresentList, not OwnerInfo.
	stones := func() int64 { return n(c.fetchData("OwnerInfoFetch", "freePaymentStoneCount")) }
	s0, p0 := stones(), len(c.fetchRows("PresentListFetch", ""))
	for range 2 {
		if _, code := c.call("POST", "UnitCoreLevelRewardReceive", msgpack.Map{{Key: "unitId", Value: 37}, {Key: "coreLevelIds", Value: []any{5}}}); code != "0" {
			t.Errorf("UnitCoreLevelRewardReceive 5: %s", code)
		}
	}
	got := c.fetchRows("PresentListFetch", "")
	if len(got) != p0+1 || stones() != s0 {
		t.Fatalf("core level 5 reward: %d -> %d presents, %d -> %d stones", p0, len(got), s0, stones())
	}
	if p := got[len(got)-1]; n(p["rewardKind"]) != rewardFreePaymentStone || n(p["rewardAmount"]) <= 0 {
		t.Errorf("core level 5 present: %v", p)
	}

	// Equipment: weapons 9 ×5; composite two low-rarity pieces into one 9, limit break with another 9, sell one.
	r, _ = c.call("POST", "EquipmentListFetch", msgpack.Map{})
	h := get(r, "header").([]any)
	var nines, others []int64
	for _, kind := range []string{"weaponDatas", "armorDatas"} {
		k := int64(1)
		if kind == "armorDatas" {
			k = 2
		}
		for _, row := range get(r, kind).([]any) {
			m := map[string]any{}
			for i, v := range row.([]any) {
				m[h[i].(string)] = v
			}
			pid := k<<32 | n(m["equipmentUniqueId"])
			if n(m["equipmentId"]) == 9 {
				nines = append(nines, pid)
			} else {
				others = append(others, pid)
			}
		}
	}
	if len(nines) != 5 || len(others) < 2 {
		t.Fatalf("equipment after dev grant: %d of id 9, %d others", len(nines), len(others))
	}
	r, code = c.call("POST", "EquipmentComposite", msgpack.Map{{Key: "basePersonalEquipmentId", Value: nines[0]},
		{Key: "materialPersonalEquipmentIds", Value: []any{others[0], others[1]}}})
	if code != "0" || n(get(r, "result")) != 1 {
		t.Fatalf("EquipmentComposite: %v %v", code, r)
	}
	r, code = c.call("POST", "EquipmentLimitBreak", msgpack.Map{{Key: "basePersonalEquipmentId", Value: nines[0]},
		{Key: "materialPersonalEquipmentIds", Value: []any{nines[1]}}})
	if code != "0" {
		t.Fatalf("EquipmentLimitBreak: %v", code)
	}
	if _, code = c.call("POST", "EquipmentLimitBreak", msgpack.Map{{Key: "basePersonalEquipmentId", Value: nines[0]},
		{Key: "materialPersonalEquipmentIds", Value: []any{others[2]}}}); code != "23100" {
		t.Errorf("limit break with a different equipment: %s", code)
	}
	c.call("POST", "EquipmentLockChange", msgpack.Map{{Key: "personalEquipmentId", Value: nines[2]}, {Key: "locking", Value: true}})
	if _, code = c.call("POST", "EquipmentSell", msgpack.Map{{Key: "personalEquipmentIds", Value: []any{nines[2]}}}); code != "24000" {
		t.Errorf("selling a locked equipment: %s", code)
	}
	m0 = money()
	if _, code = c.call("POST", "EquipmentSell", msgpack.Map{{Key: "personalEquipmentIds", Value: []any{nines[3]}}}); code != "0" || money() <= m0 {
		t.Errorf("EquipmentSell: %s, money %d -> %d", code, m0, money())
	}
	for _, e := range c.fetchRowsKey("EquipmentListFetch", "weaponDatas") {
		if n(e["equipmentUniqueId"]) == nines[0]&0xFFFFFFFF && (n(e["limitBreakCount"]) != 1 || n(e["experience"]) == 0) {
			t.Errorf("base after composite + limit break: %v", e)
		}
	}

	// AP potion 1 (+20) can go over the maximum.
	ap0 := n(c.fetchData("OwnerInfoFetch", "ap"))
	if _, code = c.call("POST", "ApPotionUse", msgpack.Map{{Key: "apPotionId", Value: 1}, {Key: "useCount", Value: 2}}); code != "0" {
		t.Fatalf("ApPotionUse: %s", code)
	}
	if ap := n(c.fetchData("OwnerInfoFetch", "ap")); ap != ap0+40 {
		t.Errorf("AP %d -> %d", ap0, ap)
	}
}

// fetchRowsKey is fetchRows for a list with its own datas key and the shared "header".
func (c *client) fetchRowsKey(ep, key string) []map[string]any {
	c.t.Helper()
	r, _ := c.call("POST", ep, msgpack.Map{})
	h, _ := get(r, "header").([]any)
	var out []map[string]any
	rows, _ := get(r, key).([]any)
	for _, row := range rows {
		m := map[string]any{}
		for i, v := range row.([]any) {
			m[h[i].(string)] = v
		}
		out = append(out, m)
	}
	return out
}

func TestGacha(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	c := login(t, ts)
	if n := len(srv.rows("Gacha")); n < 50 {
		t.Fatalf("rebuilt Gacha table has %d rows", n)
	}
	stones := func() int64 { return n(c.fetchData("OwnerInfoFetch", "freePaymentStoneCount")) }
	buy := func(id int) ([]any, string) {
		r, code := c.call("POST", "GachaBuy", msgpack.Map{{Key: "gachaId", Value: id}})
		d, _ := get(r, "datas").([]any)
		return d, code
	}
	s0 := stones() // 6,000 for a new guest
	// 感謝ガチャ (group 1611): 16111 single, 16112 ten.
	if d, code := buy(16111); code != "0" || len(d) != 1 || stones() != s0-300 {
		t.Fatalf("single: %s %v, stones %d", code, d, stones())
	}
	d, code := buy(16112)
	if code != "0" || len(d) != 10 || stones() != s0-3300 {
		t.Fatalf("ten: %s %d results, stones %d", code, len(d), stones())
	}
	last := d[9].(msgpack.Map)
	if ur := srv.byID("Unit", int(n(get(last, "rewardId")))); n(get(last, "rewardKind")) != 1 || num(ur["unitRarityId"]) < 4 {
		t.Errorf("10th pull is not a ★4+ unit: %v", last)
	}
	buy(16112)
	if _, code := buy(16112); code != "20003" {
		t.Errorf("ten without enough stones: %s", code)
	}
	if _, code := buy(21); code != "20003" {
		t.Errorf("ticket gacha without a ticket: %s", code)
	}
	if _, code := buy(99999); code != "20000" {
		t.Errorf("unknown gacha: %s", code)
	}
	// PAC gacha: once a day.
	if _, code := buy(11); code != "0" {
		t.Errorf("PAC gacha: %s", code)
	}
	if _, code := buy(11); code != "20001" {
		t.Errorf("PAC gacha twice in a day: %s", code)
	}
	// Duplicates become personal cores; one UnitUserData per unit.
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	owner := srv.store.ByOwner(oid)
	srv.store.Update(func() error { _, err := srv.grant(owner, rewardFreePaymentStone, 0, 60000, 0); return err })
	dups := 0
	for range 20 {
		d, code := buy(16112)
		if code != "0" {
			t.Fatalf("ten: %s", code)
		}
		for _, x := range d {
			if m := x.(msgpack.Map); n(get(m, "rewardKind")) == rewardUnit && n(get(m, "rewardStatus")) == 0 {
				dups++
			}
		}
	}
	seen := map[int64]bool{}
	for _, u := range c.fetchRows("UnitListFetch", "") {
		if seen[n(u["unitId"])] {
			t.Errorf("unit %d stored twice", n(u["unitId"]))
		}
		seen[n(u["unitId"])] = true
	}
	cores := 0
	for _, p := range c.fetchRows("UnitPersonalCoreListFetch", "") {
		cores += int(n(p["havingCount"]))
	}
	if dups == 0 || cores == 0 {
		t.Errorf("200 pulls: %d duplicates, %d personal cores", dups, cores)
	}
	r, _ := c.call("POST", "GachaBuyRecordFetch", msgpack.Map{})
	if rows, _ := get(r, "datas").([]any); len(rows) < 3 {
		t.Errorf("GachaBuyRecordFetch: %v", r)
	}
}

// A duplicate unit gives its own cores (status 0), or master cores (status 4) once the unit is at the
// maximum core level; the extra of a bonus 10-pull goes to the present box only.
func TestGachaDuplicatesAndBonus(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, jst)
	srv.cfg.Now = func() time.Time { return clock }
	c := login(t, ts)
	owner := srv.store.ByOwner(int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId"))))
	per := num(srv.byID("Unit", 37)["personalCoreObtainedCount"])
	maxLv, master := srv.coreSettings()
	if per == 0 {
		t.Fatal("unit 37 gives no cores")
	}
	give := func(wantStatus, wantOwn, wantMaster int) {
		t.Helper()
		own, mc := having(owner, "UnitPersonalCoreUserData", "unitId", 37), having(owner, "ExchangeItemUserData", "exchangeItemId", master)
		var status int
		srv.store.Update(func() error { status = srv.giveGachaReward(owner, rewardUnit, 37, 1, 0); return nil })
		own = having(owner, "UnitPersonalCoreUserData", "unitId", 37) - own
		mc = having(owner, "ExchangeItemUserData", "exchangeItemId", master) - mc
		if status != wantStatus || own != wantOwn || mc != wantMaster {
			t.Errorf("duplicate: status %d, own +%d, master +%d; want %d, %d, %d", status, own, mc, wantStatus, wantOwn, wantMaster)
		}
	}
	unit := find(owner, "UnitUserData", "unitId", 37)
	srv.store.Update(func() error { unit["coreLevelId"] = maxLv - 1; return nil })
	give(0, per, 0)
	srv.store.Update(func() error { unit["coreLevelId"] = maxLv; return nil })
	give(rewardStatusLimitOver, 0, per)

	// The once-a-day bonus gacha (101): its 10 master cores come with every day's pull.
	bonus := srv.where("GachaBonus", "gachaBonusGroupId", num(srv.byID("Gacha", 101)["tenTimesGachaBonusGroupId"]))[0]
	srv.store.Update(func() error { _, err := srv.grant(owner, rewardFreePaymentStone, 0, 10000, 0); return err })
	for day := range 2 {
		p0 := len(c.fetchRows("PresentListFetch", ""))
		r, code := c.call("POST", "GachaBuy", msgpack.Map{{Key: "gachaId", Value: 101}})
		if bs, _ := get(r, "bonuses").([]any); code != "0" || len(bs) != 1 {
			t.Fatalf("day %d: GachaBuy %s, bonuses %v", day+1, code, get(r, "bonuses"))
		}
		got := c.fetchRows("PresentListFetch", "")
		if len(got) != p0+1 {
			t.Fatalf("day %d: %d -> %d presents", day+1, p0, len(got))
		}
		if p := got[len(got)-1]; n(p["rewardKind"]) != int64(num(bonus["rewardKind"])) || n(p["rewardId"]) != int64(num(bonus["rewardId"])) ||
			n(p["rewardAmount"]) != int64(num(bonus["rewardAmount"])) {
			t.Errorf("day %d: present %v, want %v", day+1, p, bonus)
		}
		if _, code := c.call("POST", "GachaBuy", msgpack.Map{{Key: "gachaId", Value: 101}}); code != "20001" {
			t.Errorf("day %d: a second pull: %s", day+1, code)
		}
		clock = clock.Add(24 * time.Hour)
	}
}

func TestPresentsLoginBonusMissions(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, jst)
	srv.cfg.Now = func() time.Time { return clock }
	c := login(t, ts)
	rec := func(k string) int64 { return n(c.fetchData("OwnerRecordInfoFetch", k)) }
	money := func() int64 { return n(c.fetchData("OwnerInfoFetch", "gameMoneyCount")) }
	stones := func() int64 { return n(c.fetchData("OwnerInfoFetch", "freePaymentStoneCount")) }
	presents := func() ([]any, []any) {
		r, _ := c.call("POST", "PresentListFetch", msgpack.Map{{Key: "presentBoxKind", Value: 1}})
		d, _ := get(r, "datas").([]any)
		h, _ := get(r, "historyDatas").([]any)
		return d, h
	}

	if _, code := c.call("POST", "DailyCheck", msgpack.Map{}); code != "0" || rec("totalLoginDays") != 1 {
		t.Fatalf("DailyCheck: %s, login days %d", code, rec("totalLoginDays"))
	}
	r, code := c.call("POST", "LoginBonusCheck", msgpack.Map{})
	if ids, _ := get(r, "loginBonusIds").([]any); code != "0" || len(ids) != 2 {
		t.Fatalf("LoginBonusCheck: %s %v", code, r)
	}
	if r, _ := c.call("POST", "LoginBonusCheck", msgpack.Map{}); len(get(r, "loginBonusIds").([]any)) != 0 {
		t.Errorf("second LoginBonusCheck on the same day: %v", r)
	}
	d, _ := presents()
	if len(d) != 2 {
		t.Fatalf("presents after day 1: %v", d)
	}
	var pids []any
	for _, p := range c.fetchRows("PresentListFetch", "") {
		pids = append(pids, p["presentUniqueId"])
	}
	m0 := money()
	r, code = c.call("POST", "PresentReceive", msgpack.Map{{Key: "presentBoxKind", Value: 1}, {Key: "presentUniqueIds", Value: pids}})
	if h, _ := get(r, "presentHistoryUniqueIds").([]any); code != "0" || len(h) != 2 {
		t.Fatalf("PresentReceive: %s %v", code, r)
	}
	if money() < m0+2000 { // 通常ログインボーナス day 1: 2,000 money
		t.Errorf("money %d -> %d", m0, money())
	}
	if d, h := presents(); len(d) != 0 || len(h) != 2 {
		t.Errorf("after receiving: %d presents, %d history", len(d), len(h))
	}

	// Next day: day 2 of both bonuses, 2 login days in a row.
	clock = clock.Add(24 * time.Hour)
	c.call("POST", "DailyCheck", msgpack.Map{})
	if rec("totalLoginDays") != 2 || rec("continuousLoginDays") != 2 {
		t.Errorf("login days: total %d, continuous %d", rec("totalLoginDays"), rec("continuousLoginDays"))
	}
	c.call("POST", "LoginBonusCheck", msgpack.Map{})
	for _, p := range c.fetchRows("LoginBonusProgressListFetch", "") {
		if n(p["days"]) != 2 {
			t.Errorf("login bonus progress: %v", p)
		}
	}

	// Daily mission 101 (gacha once): counter, reward, no second reward, reset the next day.
	c.call("POST", "GachaBuy", msgpack.Map{{Key: "gachaId", Value: 16111}})
	if g := n(c.fetchData("DailyInfoFetch", "gachaBoughtCount")); g != 1 {
		t.Errorf("daily gachaBoughtCount %d", g)
	}
	s0 := stones()
	c.call("POST", "MissionProgressUpdate", msgpack.Map{{Key: "missionIds", Value: []any{101, 6001}},
		{Key: "progressRates", Value: []any{float32(1), float32(0.5)}}})
	if r, code := c.call("POST", "MissionRewardReceive", msgpack.Map{{Key: "missionIds", Value: []any{101}}}); code != "0" ||
		len(get(r, "missionIds").([]any)) != 1 || stones() != s0+50 {
		t.Fatalf("MissionRewardReceive 101: %s %v, stones %d -> %d", code, r, s0, stones())
	}
	if _, code := c.call("POST", "MissionRewardReceive", msgpack.Map{{Key: "missionIds", Value: []any{101}}}); code != "41001" {
		t.Errorf("mission 101 twice: %s", code)
	}
	if _, code := c.call("POST", "MissionRewardReceive", msgpack.Map{{Key: "missionIds", Value: []any{6001}}}); code != "41002" {
		t.Errorf("incomplete mission: %s", code)
	}
	if _, code := c.call("POST", "MissionRewardReceive", msgpack.Map{{Key: "missionIds", Value: []any{6002}}}); code != "41004" {
		t.Errorf("mission before its predecessor: %s", code)
	}
	clock = clock.Add(24 * time.Hour)
	c.call("POST", "DailyCheck", msgpack.Map{})
	for _, m := range c.fetchRows("MissionProgressListFetch", "") {
		if n(m["missionId"]) == 101 && (m["rewardReceived"] != false || n(m["progressRate"]) != 0) {
			t.Errorf("daily mission not reset: %v", m)
		}
	}
	if g := n(c.fetchData("DailyInfoFetch", "gachaBoughtCount")); g != 0 {
		t.Errorf("daily gachaBoughtCount not reset: %d", g)
	}
}

func TestCookingEntry(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, jst)
	srv.cfg.Now = func() time.Time { return clock }
	c := login(t, ts)

	if cp, plays, st := n(c.fetchData("CookingPersonalInfoFetch", "cp")), n(c.fetchData("CookingPersonalInfoFetch", "playableCount")),
		n(c.fetchData("CookingPersonalInfoFetch", "playState")); cp != 300 || plays != 5 || st != cookingPlayWaiting {
		t.Fatalf("CookingPersonalInfoFetch: cp %d, playableCount %d, playState %d", cp, plays, st)
	}
	ids := []any{1, 2, 3, 4, 5, 6}
	if _, code := c.call("POST", "CookingCharacterEntry", msgpack.Map{{Key: "characterIds", Value: ids}}); code != "0" {
		t.Fatalf("CookingCharacterEntry: %s", code)
	}
	c.call("POST", "CookingCharacterEntry", msgpack.Map{{Key: "characterIds", Value: ids}}) // no duplicates
	r, _ := c.call("POST", "CookingCharacterListFetch", msgpack.Map{})
	if d, _ := get(r, "datas").([]any); len(d) != 6 {
		t.Fatalf("CookingCharacterListFetch: %v", r)
	}
	if _, code := c.call("POST", "CookingCharacterSelect", msgpack.Map{{Key: "characterId", Value: 2}}); code != "0" ||
		n(c.fetchData("CookingPersonalInfoFetch", "playCharacterId")) != 2 {
		t.Fatalf("CookingCharacterSelect: %s", code)
	}
	if _, code := c.call("POST", "CookingCharacterSelect", msgpack.Map{{Key: "characterId", Value: 99}}); code != "50110" {
		t.Errorf("select unknown character: code %s", code)
	}
	if _, code := c.call("POST", "CookingCharacterEntry", msgpack.Map{{Key: "characterIds", Value: []any{99}}}); code != "50010" {
		t.Errorf("unknown character: code %s", code)
	}
}

func TestCookingPlay(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, jst)
	srv.cfg.Now = func() time.Time { return clock }
	c := login(t, ts)
	personal := func() msgpack.Map {
		r, code := c.call("POST", "CookingPersonalInfoFetch", msgpack.Map{})
		if code != "0" {
			t.Fatalf("CookingPersonalInfoFetch: %s", code)
		}
		return get(r, "data").(msgpack.Map)
	}
	pi := func(k string) int64 { return n(get(personal(), k)) }
	step := func(ep string, args msgpack.Map, want string) {
		t.Helper()
		if _, code := c.call("POST", ep, args); code != want {
			t.Fatalf("%s: code %s, want %s", ep, code, want)
		}
	}
	step("CookingCharacterEntry", msgpack.Map{{Key: "characterIds", Value: []any{1, 2, 3, 4, 5, 6}}}, "0")
	step("CookingMenuDecide", msgpack.Map{{Key: "mainMaterialSlot", Value: 1}, {Key: "subMaterialSlot", Value: 2},
		{Key: "flavorMaterialSlot", Value: 3}}, "50030") // nothing collected yet

	collect := msgpack.Map{{Key: "characterId", Value: 1}, {Key: "placeId", Value: 1}}
	step("CookingMaterialCollect", collect, "0")
	p := personal()
	if n(get(p, "playState")) != cookingMaterialSelecting || n(get(p, "playableCount")) != 4 || n(get(p, "playCharacterId")) != 1 {
		t.Fatalf("after collect: %v", p)
	}
	for i := 1; i <= 4; i++ {
		if id := n(get(p, fmt.Sprintf("pickedMaterialId%d", i))); id == 0 || n(get(p, fmt.Sprintf("pickedMaterialLevel%d", i))) < 1 {
			t.Fatalf("picked %d empty: %v", i, p)
		}
	}
	for i := 1; i <= 6; i++ {
		if n(get(p, fmt.Sprintf("marketMaterialId%d", i))) == 0 {
			t.Fatalf("market %d empty: %v", i, p)
		}
		// The client leaves a slot out without a seller, and needs the seller's profile and title.
		seller := n(get(p, fmt.Sprintf("marketOwnerUniqueId%d", i)))
		r, _ := c.call("POST", "OtherOwnerInfoFetch", msgpack.Map{{Key: "ownerUniqueIds", Value: []any{seller}}})
		d, _ := get(r, "datas").([]any)
		if seller == 0 || len(d) != 1 {
			t.Fatalf("market %d: seller %d, profile %v", i, seller, r)
		}
		o := map[string]any{}
		for j, h := range get(r, "header").([]any) {
			o[h.(string)] = d[0].([]any)[j]
		}
		if n(o["ownerUniqueId"]) != seller || o["userName"] == "" || srv.byID("Alias", int(n(o["selectedAliasId"]))) == nil ||
			srv.byID("Unit", int(n(o["userIconId"]))) == nil {
			t.Errorf("market %d: seller profile %v", i, o)
		}
	}
	step("CookingMaterialCollect", collect, "50020") // already selecting

	// Slots 1-3 hold main, sub, flavor; slot 4 is sold to the market.
	step("CookingMenuDecide", msgpack.Map{{Key: "mainMaterialSlot", Value: 2}, {Key: "subMaterialSlot", Value: 1},
		{Key: "flavorMaterialSlot", Value: 3}}, "50030") // wrong genres
	lv4, hq4 := n(get(p, "pickedMaterialLevel4")), n(get(p, "pickedMaterialExtraFlag"))&8 != 0
	income := srv.cookingCost(cookingMat{level: int(lv4), hq: hq4}, true)
	step("CookingMenuDecide", msgpack.Map{{Key: "mainMaterialSlot", Value: 1}, {Key: "subMaterialSlot", Value: 2},
		{Key: "flavorMaterialSlot", Value: 3}}, "0")
	if cp := pi("cp"); cp != int64(300+income) {
		t.Errorf("cp %d, want 300 + income %d", cp, income)
	}
	r, _ := c.call("POST", "CookingMarketMaterialListFetch", msgpack.Map{})
	if d, _ := get(r, "datas").([]any); len(d) != 1 {
		t.Errorf("market listings after decide: %v", r)
	}

	step("CookingMenuComplete", msgpack.Map{}, "0")
	p = personal()
	if n(get(p, "playState")) != cookingResultShowing || n(get(p, "obtainedExperience")) < 200 ||
		n(get(p, "firstBonusExperience")) != 100 || get(p, "newMenuDiscovered") != true || n(get(p, "menuDiscoveryCount")) != 1 {
		t.Fatalf("after complete: %v", p)
	}
	r, _ = c.call("POST", "CookingCharacterListFetch", msgpack.Map{})
	var ch []any
	for _, row := range get(r, "datas").([]any) {
		if n(row.([]any)[2]) == 1 {
			ch = row.([]any)
		}
	}
	if ch == nil || n(ch[3]) < 2 || n(ch[4]) != n(get(p, "obtainedExperience")) || ch[5] == "" {
		t.Fatalf("character 1 after complete: %v", ch)
	}
	step("CookingLevelUpNotify", msgpack.Map{}, "0")
	step("CookingDiscoveryBonusNotify", msgpack.Map{}, "0")
	step("CookingLevelUpNotify", msgpack.Map{}, "50070")
	step("CookingPlayFinish", msgpack.Map{}, "0")
	if p = personal(); n(get(p, "playState")) != cookingPlayWaiting || n(get(p, "doneCount")) != 1 || n(get(p, "pickedMaterialId1")) != 0 {
		t.Fatalf("after finish: %v", p)
	}

	// Bonuses: discovery 1 (1 menu) and cooking level 2 (bonus 1002) go to the present box.
	step("CookingMenuDiscoveryBonusRewardReceive", msgpack.Map{{Key: "bonusIds", Value: []any{2}}}, "50060") // needs 5 menus
	step("CookingMenuDiscoveryBonusRewardReceive", msgpack.Map{{Key: "bonusIds", Value: []any{1}}}, "0")
	step("CookingMenuDiscoveryBonusRewardReceive", msgpack.Map{{Key: "bonusIds", Value: []any{1}}}, "50060")
	step("CookingLevelBonusRewardReceive", msgpack.Map{{Key: "characterId", Value: 1}, {Key: "bonusIds", Value: []any{1002}}}, "0")
	r, _ = c.call("POST", "PresentListFetch", msgpack.Map{{Key: "presentBoxKind", Value: 1}})
	if d, _ := get(r, "datas").([]any); len(d) != 2 {
		t.Errorf("presents: %v", r)
	}

	// Second round: a flavor bought from a generated seller costs its CP, and the unused picks are sold.
	step("CookingMaterialCollect", collect, "0")
	p = personal()
	slot := 0
	for i := 1; i <= 6 && slot == 0; i++ {
		if srv.cookingGenre(int(n(get(p, fmt.Sprintf("marketMaterialId%d", i))))) == 3 {
			slot = i
		}
	}
	if slot == 0 {
		t.Fatalf("no flavor on the market: %v", p)
	}
	hq := func(flag string, bit int) bool { return n(get(p, flag))>>(bit-1)&1 != 0 }
	want := n(get(p, "cp")) - int64(srv.cookingCost(cookingMat{level: int(n(get(p, fmt.Sprintf("marketMaterialLevel%d", slot)))),
		hq: hq("marketMaterialExtraFlag", slot)}, false))
	for _, i := range []int{3, 4} {
		want += int64(srv.cookingCost(cookingMat{level: int(n(get(p, fmt.Sprintf("pickedMaterialLevel%d", i)))),
			hq: hq("pickedMaterialExtraFlag", i)}, true))
	}
	step("CookingMenuDecide", msgpack.Map{{Key: "mainMaterialSlot", Value: 1}, {Key: "subMaterialSlot", Value: 2},
		{Key: "flavorMaterialSlot", Value: 100 + slot}}, "0")
	if cp := pi("cp"); cp != want {
		t.Errorf("cp %d after buying, want %d", cp, want)
	}
	step("CookingMenuComplete", msgpack.Map{}, "0")
}

func TestShop(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, jst)
	srv.cfg.Now = func() time.Time { return clock }
	c := login(t, ts)
	stones := func() int64 { return n(c.fetchData("OwnerInfoFetch", "freePaymentStoneCount")) }
	buy := func(id, count int, want string) msgpack.Map {
		t.Helper()
		r, code := c.call("POST", "ShopGoodsBuy", msgpack.Map{{Key: "shopGoodsId", Value: id}, {Key: "buyCount", Value: count}})
		if code != want {
			t.Fatalf("ShopGoodsBuy %d ×%d: code %s, want %s", id, count, code, want)
		}
		d, _ := get(r, "data").(msgpack.Map)
		return d
	}
	having := func(ep string, idKey string, id int64) int64 {
		for _, r := range c.fetchRows(ep, "") {
			if n(r[idKey]) == id {
				return n(r["havingCount"])
			}
		}
		return 0
	}
	s0 := stones()
	// スタミナ回復薬100 (AP potion 3) for 100 free stones, bought twice at once.
	d := buy(1013, 2, "0")
	if n(get(d, "rewardKind")) != rewardApPotion || n(get(d, "rewardAmount")) != 2 || stones() != s0-200 ||
		having("ApPotionListFetch", "apPotionId", 3) < 2 {
		t.Errorf("AP potions: %v, stones %d", d, stones())
	}
	// スタミナ回復薬セット was 490 paid stones; the override prices it in free stones.
	s490 := stones()
	if d := buy(1012, 1, "0"); n(get(d, "rewardId")) != 213 || stones() != s490-490 {
		t.Errorf("paid-stone goods for free stones: %v, stones %d -> %d", d, s490, stones())
	}
	buy(1000, 1, "20502")  // term ended 2022
	buy(99999, 1, "20500") // unknown goods
	// Exchange shop: unit 1 for one ★5 unit ticket (exchange item 1).
	buy(10001, 1, "20503")
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	owner := srv.store.ByOwner(oid)
	srv.store.Update(func() error { _, err := srv.grant(owner, rewardExchangeItem, 1, 1, 0); return err })
	if d := buy(10001, 1, "0"); n(get(d, "rewardStatus")) != rewardStatusNew || having("ExchangeItemListFetch", "exchangeItemId", 1) != 0 {
		t.Errorf("unit exchange: %v", d)
	}

	// ExShop: entry, lineup, daily limit, renewal, day reset.
	exShop := func() msgpack.Map {
		r, code := c.call("POST", "ExShopPersonalInfoFetch", msgpack.Map{})
		if code != "0" {
			t.Fatalf("ExShopPersonalInfoFetch: %s", code)
		}
		return get(r, "data").(msgpack.Map)
	}
	lineup := func() []int64 {
		var out []int64
		for i := 1; i <= 8; i++ {
			out = append(out, n(get(exShop(), fmt.Sprintf("lineupItemId%d", i))))
		}
		return out
	}
	if _, code := c.call("POST", "ExShopEntry", msgpack.Map{}); code != "0" || get(exShop(), "lineupDecided") != false {
		t.Fatalf("ExShopEntry: %s %v", code, exShop())
	}
	buy(100001, 1, "20500") // no lineup yet
	if _, code := c.call("POST", "ExShopLineupDecide", msgpack.Map{}); code != "0" {
		t.Fatalf("ExShopLineupDecide: %s", code)
	}
	if _, code := c.call("POST", "ExShopLineupDecide", msgpack.Map{}); code != "50200" {
		t.Errorf("second decide: %s", code)
	}
	first := lineup()
	seen := map[int64]bool{}
	for _, id := range first {
		if id == 0 || seen[id] {
			t.Fatalf("lineup %v", first)
		}
		seen[id] = true
	}
	goods := num(srv.byID("ExShopItem", int(first[0]))["shopGoodsId"])
	price := int64(num(srv.byID("ShopGoods", goods)["priceAmount"]))
	s1 := stones()
	buy(goods, 1, "0")
	buy(goods, 1, "20501") // once a day
	if stones() != s1-price {
		t.Errorf("ExShop price: %d → %d, want -%d", s1, stones(), price)
	}
	renew := func(run int) string {
		_, code := c.call("POST", "ExShopLineupRenew", msgpack.Map{{Key: "renewalRunNumber", Value: run}})
		return code
	}
	if code := renew(2); code != "50210" {
		t.Errorf("renew with the wrong run number: %s", code)
	}
	s2 := stones()
	if code := renew(1); code != "0" || stones() != s2-10 || n(get(exShop(), "dailyLineupRenewalCount")) != 1 {
		t.Fatalf("renew: %s, stones %d → %d", code, s2, stones())
	}
	for _, id := range lineup() {
		if seen[id] {
			t.Errorf("renewed lineup repeats item %d (%v, was %v)", id, lineup(), first)
		}
	}
	buy(goods, 1, "20500") // no longer in the lineup
	owner.Records["OwnerUserData"][0]["freePaymentStoneCount"] = 5
	if code := renew(2); code != "50211" {
		t.Errorf("renew without stones: %s", code)
	}
	clock = clock.Add(24 * time.Hour)
	if x := exShop(); get(x, "lineupDecided") != false || n(get(x, "dailyLineupRenewalCount")) != 0 {
		t.Errorf("next day: %v", x)
	}
	for _, r := range c.fetchRows("ShopBuyRecordFetch", "") {
		if n(r["shopGoodsId"]) == int64(goods) && (n(r["dailyBoughtCount"]) != 0 || n(r["boughtCount"]) != 1) {
			t.Errorf("next day buy record: %v", r)
		}
	}

	// Real-money endpoints fail with the codes their tasks show once (no retry loop).
	for ep, want := range map[string]string{"PaymentItemSettlementApply": "39001", "PaymentItemPaidDecide": "40100",
		"PaymentItemLiquidate": "40000", "PaymentItemSettlementStateRefer": "39101"} {
		if _, code := c.call("POST", ep, msgpack.Map{{Key: "paymentItemId", Value: 10}}); code != want {
			t.Errorf("%s: %s, want %s", ep, code, want)
		}
	}
}

func TestProfile(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	c := login(t, ts)
	step := func(ep string, args msgpack.Map, want string) {
		t.Helper()
		if _, code := c.call("POST", ep, args); code != want {
			t.Fatalf("%s %v: code %s, want %s", ep, args, code, want)
		}
	}
	ownerField := func(k string) any { return c.fetchData("OwnerInfoFetch", k) }
	step("UserNameChange", msgpack.Map{{Key: "userName", Value: "バルカローレ"}}, "0")
	if ownerField("userName") != "バルカローレ" {
		t.Errorf("userName %v", ownerField("userName"))
	}
	step("UserNameChange", msgpack.Map{{Key: "userName", Value: "１２３４５６７８９０１２３"}}, "26100") // 13 characters
	step("UserNameChange", msgpack.Map{{Key: "userName", Value: "  "}}, "26100")
	step("UserCommentChange", msgpack.Map{{Key: "comment", Value: "よろしく"}}, "0")
	step("UserCommentChange", msgpack.Map{{Key: "comment", Value: strings.Repeat("あ", 71)}}, "26200")
	if ownerField("comment") != "よろしく" {
		t.Errorf("comment %v", ownerField("comment"))
	}

	step("UserIconChange", msgpack.Map{{Key: "userIconKind", Value: 2}, {Key: "userIconId", Value: 48}}, "0")
	step("UserIconChange", msgpack.Map{{Key: "userIconKind", Value: 2}, {Key: "userIconId", Value: 1}}, "26000")  // not owned
	step("UserIconChange", msgpack.Map{{Key: "userIconKind", Value: 4}, {Key: "userIconId", Value: 48}}, "26000") // core level 1
	step("UserIconChange", msgpack.Map{{Key: "userIconKind", Value: 6}, {Key: "userIconId", Value: 1001}}, "26000")
	oid := int(n(ownerField("ownerUniqueId")))
	owner := srv.store.ByOwner(oid)
	srv.store.Update(func() error {
		srv.grant(owner, rewardEventUserIcon, 1001, 1, 0)
		_, err := srv.grant(owner, rewardAlias, 1, 1, 0)
		return err
	})
	step("UserIconChange", msgpack.Map{{Key: "userIconKind", Value: 6}, {Key: "userIconId", Value: 1001}}, "0")
	if n(ownerField("userIconKind")) != 6 || n(ownerField("userIconId")) != 1001 {
		t.Errorf("icon %v:%v", ownerField("userIconKind"), ownerField("userIconId"))
	}

	aliases := c.fetchRows("AliasListFetch", "")
	if len(aliases) != 1 {
		t.Fatalf("AliasListFetch: %v", aliases)
	}
	step("AliasChange", msgpack.Map{{Key: "aliasUniqueId", Value: n(aliases[0]["aliasUniqueId"])}}, "0")
	if n(ownerField("selectedAliasId")) != 1 {
		t.Errorf("selectedAliasId %v", ownerField("selectedAliasId"))
	}
	step("AliasChange", msgpack.Map{{Key: "aliasUniqueId", Value: 9999}}, "21014")
	step("AliasChange", msgpack.Map{{Key: "aliasUniqueId", Value: 0}}, "0")
	if n(ownerField("selectedAliasId")) != 0 {
		t.Errorf("alias not taken off: %v", ownerField("selectedAliasId"))
	}

	srv.store.Update(func() error { _, err := srv.grant(owner, rewardMyPageBackground, 2, 1, 0); return err })
	var bg int64
	for _, r := range c.fetchRows("MyPageBackgroundListFetch", "") {
		if n(r["myPageBackgroundId"]) == 2 {
			bg = n(r["myPageBackgroundUniqueId"])
		}
	}
	step("MyPageBackgroundChange", msgpack.Map{{Key: "myPageBackgroundUniqueId", Value: bg}}, "0")
	step("MyPageBackgroundChange", msgpack.Map{{Key: "myPageBackgroundUniqueId", Value: 9999}}, "21008")
	if n(ownerField("selectedMyPageBackgroundUniqueId")) != bg {
		t.Errorf("background %v, want %d", ownerField("selectedMyPageBackgroundUniqueId"), bg)
	}

	// Character rank: 0 for a fresh unit; unit level 35 (+1) and core level 8 (+5 for growth
	// group 3202) raise it after a recalculation, as UnitCharacterUtility computes it.
	rank := func(ch int64) int64 {
		for _, r := range c.fetchRows("UnitCharacterListFetch", "") {
			if n(r["characterId"]) == ch {
				return n(r["characterRank"])
			}
		}
		return -1
	}
	if r := rank(2); r != 0 {
		t.Errorf("fresh character rank %d, want 0", r)
	}
	srv.store.Update(func() error {
		unit := find(owner, "UnitUserData", "unitId", 37)
		unit["unitLevelId"], unit["coreLevelId"] = 35, 8
		return nil
	})
	step("UnitCharacterRankRecalculation", msgpack.Map{{Key: "characterIds", Value: []any{2}}}, "0")
	want := 1
	for _, g := range srv.where("CoreLevelGrowth", "growthGroupId", 3202) {
		if num(g["coreLevelId"]) <= 8 && num(g["statusKind"]) == 6 {
			want += num(g["statusValue1"])
		}
	}
	if r := rank(2); r != int64(want) || want < 2 {
		t.Errorf("rank after level 35 / core 8: %d, want %d", r, want)
	}
	// Raising the core or the unit level updates the rank at once, without a recalculation.
	srv.store.Update(func() error {
		_, err := srv.grant(owner, rewardUnitPersonalCore, 37, 5000, 0)
		return err
	})
	uid := num(find(owner, "UnitUserData", "unitId", 37)["unitUniqueId"])
	step("UnitCoreLevelGrow", msgpack.Map{{Key: "unitUniqueId", Value: uid}, {Key: "newCoreLevelId", Value: 20},
		{Key: "generalCoreUsable", Value: false}}, "0")
	if r := rank(2); r != int64(srv.characterRank(owner, 2)) || r <= int64(want) {
		t.Errorf("rank after core 20: %d, computed %d, before %d", r, srv.characterRank(owner, 2), want)
	}
	before := rank(2)
	srv.store.Update(func() error {
		srv.addUnitExp(owner, find(owner, "UnitUserData", "unitId", 37), 10_000_000)
		return nil
	})
	if r := rank(2); r != int64(srv.characterRank(owner, 2)) || r <= before {
		t.Errorf("rank after a lot of exp: %d, computed %d, before %d", r, srv.characterRank(owner, 2), before)
	}
}

func TestSpecialQuest(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, jst) // a Monday
	srv.cfg.Now = func() time.Time { return clock }
	c := login(t, ts)
	party := c.fetchRows("PartyListFetch", "")[0]["partyUniqueId"]
	start := func(id int, want string) {
		t.Helper()
		if _, code := c.call("POST", "SpecialQuestStart", msgpack.Map{{Key: "specialQuestId", Value: id},
			{Key: "partyUniqueId", Value: party}}); code != want {
			t.Fatalf("SpecialQuestStart %d: code %s, want %s", id, code, want)
		}
	}
	succeed := func() {
		t.Helper()
		r, _ := c.call("POST", "BattleSessionFetch", msgpack.Map{})
		tok := get(get(r, "data").(msgpack.Map), "battleSessionToken")
		if _, code := c.call("POST", "SpecialQuestSucceed", msgpack.Map{{Key: "battleSessionToken", Value: tok},
			{Key: "dropBonusBinary", Value: []byte{}}}); code != "0" {
			t.Fatalf("SpecialQuestSucceed: %s", code)
		}
	}
	progress := func(id int64) map[string]any {
		for _, r := range c.fetchRows("SpecialQuestProgressFetch", "") {
			if n(r["specialQuestId"]) == id {
				return r
			}
		}
		return nil
	}

	// アイテム収集(炎) ★1: wave 111, 20 AP.
	ap0, lv0 := n(c.fetchData("OwnerInfoFetch", "ap")), n(c.fetchData("OwnerInfoFetch", "userLevelId"))
	start(11, "0")
	r, _ := c.call("POST", "BattleSessionFetch", msgpack.Map{})
	if sess := get(r, "data").(msgpack.Map); n(get(sess, "specialQuestId")) != 11 || n(get(sess, "waveId")) != 111 {
		t.Fatalf("session: %v", sess)
	}
	succeed()
	if ap := n(c.fetchData("OwnerInfoFetch", "ap")); ap != ap0-20 && n(c.fetchData("OwnerInfoFetch", "userLevelId")) == lv0 {
		t.Errorf("AP %d → %d", ap0, ap)
	}
	if p := progress(11); n(p["clearCount"]) != 1 || n(p["dailyChallengeCount"]) != 1 {
		t.Errorf("progress: %v", p)
	}
	if v := c.fetchData("DailyInfoFetch", "specialQuestClearCount"); n(v) != 1 {
		t.Errorf("daily specialQuestClearCount = %v", v)
	}
	start(99, "31500")

	// Weekday and daily limit, on edited copies of the cached rows (all quests are open every day
	// without a limit or a recovery group).
	srv.byID("SpecialQuest", 12)["openDayOfWeekTargets"] = 4 // Tuesday only
	start(12, "31502")
	q := srv.byID("SpecialQuest", 13)
	q["dailyChallengeLimitCount"], q["challengeRecoveryGroupId"] = 1, 1
	start(13, "0")
	succeed()
	start(13, "31503")
	recover := func(run int, want string) {
		t.Helper()
		if _, code := c.call("POST", "SpecialQuestChallengeRecovery", msgpack.Map{{Key: "specialQuestId", Value: 13},
			{Key: "recoveryRunNumber", Value: run}}); code != want {
			t.Fatalf("recovery run %d: code %s, want %s", run, code, want)
		}
	}
	s0 := n(c.fetchData("OwnerInfoFetch", "freePaymentStoneCount"))
	recover(2, "31810")
	recover(1, "0")
	if s := n(c.fetchData("OwnerInfoFetch", "freePaymentStoneCount")); s != s0-50 {
		t.Errorf("stones %d → %d", s0, s)
	}
	if p := progress(13); n(p["dailyChallengeCount"]) != 0 || n(p["dailyChallengeRecoveryCount"]) != 1 {
		t.Errorf("after recovery: %v", p)
	}
	start(13, "0")
	if _, code := c.call("POST", "SpecialQuestFail", msgpack.Map{{Key: "battleSessionToken", Value: "x"}}); code != "0" {
		t.Errorf("SpecialQuestFail: %s", code)
	}

	// Next day (05:00): the daily counts reset.
	clock = clock.Add(24 * time.Hour)
	if _, code := c.call("POST", "DailyCheck", msgpack.Map{}); code != "0" {
		t.Fatalf("DailyCheck: %s", code)
	}
	if p := progress(11); n(p["clearCount"]) != 1 || n(p["dailyChallengeCount"]) != 0 {
		t.Errorf("next day: %v", p)
	}
	start(12, "0") // Tuesday
}

func TestHaremBrowse(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	c := login(t, ts)
	browse := func(id, num int, want string) {
		t.Helper()
		if _, code := c.call("POST", "HaremBrowse", msgpack.Map{{Key: "haremId", Value: id}, {Key: "browseNumber", Value: num}}); code != want {
			t.Fatalf("HaremBrowse %d: code %s, want %s", id, code, want)
		}
	}
	presents := func() int {
		r, _ := c.call("POST", "PresentListFetch", msgpack.Map{{Key: "presentBoxKind", Value: 1}})
		d, _ := get(r, "datas").([]any)
		return len(d)
	}
	p0 := presents()
	browse(2371, 1, "0") // unit 37 (starter) episode 1: always open
	browse(2371, 2, "0") // a second read: no second reward
	if p := presents(); p != p0+1 {
		t.Errorf("presents %d → %d", p0, p)
	}
	rows := c.fetchRows("HaremBrowseListFetch", "")
	if len(rows) != 1 || n(rows[0]["haremId"]) != 2371 || n(rows[0]["browseCount"]) != 2 {
		t.Errorf("HaremBrowseListFetch: %v", rows)
	}
	browse(2373, 1, "43000") // episode 3 needs level 30 for a ★3
	browse(2011, 1, "43000") // unit 1 not owned
	browse(1, 1, "43000")
}

func TestMemoriesEventScenarioOpen(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	c := login(t, ts)
	open := func(id int, want string) {
		t.Helper()
		if _, code := c.call("POST", "MemoriesEventScenarioOpen", msgpack.Map{{Key: "raidEventId", Value: id}}); code != want {
			t.Fatalf("MemoriesEventScenarioOpen %d: code %s, want %s", id, code, want)
		}
	}
	open(2, "49201") // no 思い出の鍵
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	owner := srv.store.ByOwner(oid)
	srv.store.Update(func() error { _, err := srv.grant(owner, rewardExchangeItem, 14, 3, 0); return err })
	open(1, "49201") // event 1 + reopen 1001 share 4 scenarios: 4 keys
	srv.store.Update(func() error { _, err := srv.grant(owner, rewardExchangeItem, 14, 1, 0); return err })
	open(1, "0")
	rows := c.fetchRows("RaidEventStoryProgressFetch", "")
	if len(rows) != 10 { // all 5 chapters of event 1 and of its reopen 1001
		t.Errorf("story progress: %d rows %v", len(rows), rows)
	}
	open(1001, "49200") // already opened with event 1
	open(99, "49200")
}

func TestUnitLevelBreak(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	c := login(t, ts)
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	owner := srv.store.ByOwner(oid)
	give := func(kind, id, amount int) {
		t.Helper()
		if err := srv.store.Update(func() error { _, err := srv.grant(owner, kind, id, amount, 0); return err }); err != nil {
			t.Fatal(err)
		}
	}
	uid := c.fetchRows("UnitListFetch", "")[0]["unitUniqueId"] // unit 37: ★3, price group 11
	brk := func(count int, want string) {
		t.Helper()
		if _, code := c.call("POST", "UnitLevelBreakGrow", msgpack.Map{{Key: "unitUniqueId", Value: uid},
			{Key: "newLevelBreakCount", Value: count}}); code != want {
			t.Fatalf("UnitLevelBreakGrow → %d: code %s, want %s", count, code, want)
		}
	}
	unit := func() map[string]any {
		for _, u := range c.fetchRows("UnitListFetch", "") {
			if n(u["unitUniqueId"]) == n(uid) {
				return u
			}
		}
		t.Fatal("unit gone")
		return nil
	}
	rune111 := func() int64 {
		for _, r := range c.fetchRows("RuneListFetch", "") {
			if n(r["runeId"]) == 111 {
				return n(r["havingCount"])
			}
		}
		return 0
	}
	brk(0, "45140")
	brk(6, "45140") // breakCountMax 5
	brk(1, "45141") // no リミットブレイカー
	give(rewardExchangeItem, 18, 2)
	give(rewardRune, 111, 20)
	give(rewardRune, 112, 10)
	give(rewardRune, 113, 2)
	brk(2, "45141") // 55,000 + 75,000 money > the starter 100,000
	if r := rune111(); r != 20 {
		t.Errorf("runes taken by a refused break: %d", r)
	}
	give(rewardGameMoney, 0, 1_000_000)
	money := n(c.fetchData("OwnerInfoFetch", "gameMoneyCount"))
	brk(2, "0") // two breaks in one call
	if u := unit(); n(u["levelBreakCount"]) != 2 {
		t.Errorf("unit after break: %v", u)
	}
	if m := n(c.fetchData("OwnerInfoFetch", "gameMoneyCount")); money-m != 130_000 {
		t.Errorf("money %d → %d", money, m)
	}
	if r := rune111(); r != 0 {
		t.Errorf("rune 111 left: %d", r)
	}
	brk(2, "45140")
	// The level cap is now 100 + 2 × 10.
	srv.store.Update(func() error {
		srv.addUnitExp(owner, find(owner, "UnitUserData", "unitUniqueId", int(n(uid))), 10_000_000)
		return nil
	})
	if u := unit(); n(u["unitLevelId"]) != 120 {
		t.Errorf("level after a lot of exp: %v", u["unitLevelId"])
	}
}

func TestOnmyoSkill(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	c := login(t, ts)
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	owner := srv.store.ByOwner(oid)
	give := func(kind, id, amount int) {
		t.Helper()
		if err := srv.store.Update(func() error { _, err := srv.grant(owner, kind, id, amount, 0); return err }); err != nil {
			t.Fatal(err)
		}
	}
	open := func(id int, want string) {
		t.Helper()
		if _, code := c.call("POST", "OnmyoSkillOpen", msgpack.Map{{Key: "onmyoSkillId", Value: id}}); code != want {
			t.Fatalf("OnmyoSkillOpen %d: code %s, want %s", id, code, want)
		}
	}
	grow := func(uid any, level int, want string) {
		t.Helper()
		if _, code := c.call("POST", "OnmyoSkillGrow", msgpack.Map{{Key: "onmyoSkillUniqueId", Value: uid},
			{Key: "newLevelId", Value: level}}); code != want {
			t.Fatalf("OnmyoSkillGrow → %d: code %s, want %s", level, code, want)
		}
	}
	money := func() int64 { return n(c.fetchData("OwnerInfoFetch", "gameMoneyCount")) }
	open(124, "47000") // rank 2 needs 5 open skills
	open(112, "47001") // no 月の証
	open(1, "47000")
	give(rewardExchangeItem, 4, 1)
	m0 := money()
	open(112, "0") // 1 月の証 + 5,000
	open(112, "47000")
	if m := money(); m0-m != 5000 {
		t.Errorf("open cost %d", m0-m)
	}
	rows := c.fetchRows("OnmyoSkillListFetch", "")
	if len(rows) != 1 || n(rows[0]["onmyoSkillId"]) != 112 || n(rows[0]["levelId"]) != 1 {
		t.Fatalf("OnmyoSkillListFetch: %v", rows)
	}
	uid := rows[0]["onmyoSkillUniqueId"]
	grow(uid, 3, "47101") // levels 2 and 3: 10 + 10 炎のスフィア, 30,000 + 32,000
	give(rewardExchangeItem, 5, 20)
	m0 = money()
	grow(uid, 3, "0")
	if m := money(); m0-m != 62_000 {
		t.Errorf("grow cost %d", m0-m)
	}
	if rows := c.fetchRows("OnmyoSkillListFetch", ""); n(rows[0]["levelId"]) != 3 {
		t.Errorf("after grow: %v", rows)
	}
	grow(uid, 3, "47100")
	grow(uid, 11, "47100") // rank 1 skills stop at 10
	grow(999, 4, "21013")
	// Four more rank 1 skills unlock rank 2.
	give(rewardExchangeItem, 4, 5)
	for _, id := range []int{212, 312, 412, 512} {
		open(id, "0")
	}
	open(124, "0")
}

func TestPartiesPerCategory(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	c := login(t, ts)
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	owner := srv.store.ByOwner(oid)
	// An account from before: one party per category, no names.
	srv.store.Update(func() error {
		var keep []store.Record
		seen := map[int]bool{}
		for _, p := range owner.Records["PartyUserData"] {
			if c := num(p["partyCategory"]); !seen[c] {
				seen[c] = true
				p["name"] = ""
				keep = append(keep, p)
			}
		}
		owner.Records["PartyUserData"] = keep
		return nil
	})
	rows := c.fetchRows("PartyListFetch", "")
	if len(rows) != 60 {
		t.Fatalf("PartyListFetch: %d parties", len(rows))
	}
	count := map[int64]int{}
	for _, p := range rows {
		count[n(p["partyCategory"])]++
		if p["name"] == "" || n(p["unitUniqueId1"]) == 0 {
			t.Errorf("party %v", p)
		}
	}
	for cat := int64(1); cat <= 6; cat++ {
		if count[cat] != 10 {
			t.Errorf("category %d: %d parties", cat, count[cat])
		}
	}
	if rows[0]["name"] != "パーティ1" {
		t.Errorf("first party name %v", rows[0]["name"])
	}
	if len(c.fetchRows("PartyListFetch", "")) != 60 {
		t.Error("parties added twice")
	}
}

func TestExpedition(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, jst)
	srv.cfg.Now = func() time.Time { return clock }
	c := login(t, ts)
	do := func(ep string, req msgpack.Map, want string) msgpack.Map {
		t.Helper()
		r, code := c.call("POST", ep, req)
		if code != want {
			t.Fatalf("%s: code %s, want %s", ep, code, want)
		}
		return r
	}
	personal := func(k string) int64 { return n(c.fetchData("ExpeditionPersonalInfoFetch", k)) }
	plans := func() []map[string]any { return c.fetchRows("ExpeditionPlanListFetch", "") }
	reserved := func() []map[string]any { return c.fetchRows("ExpeditionReservedListFetch", "") }
	if personal("personalUniqueId") != 0 {
		t.Fatal("personal record before ExpeditionEntry")
	}
	do("ExpeditionPlanSupply", msgpack.Map{}, "49000")
	do("ExpeditionEntry", msgpack.Map{}, "0")
	if personal("personalUniqueId") == 0 || personal("rankId") != 1 || personal("planRenewableCount") != 1 {
		t.Fatal("ExpeditionEntry did not create the personal record")
	}
	do("ExpeditionPlanSupply", msgpack.Map{}, "0")
	ps := plans()
	if len(ps) != 6 {
		t.Fatalf("supplied %d plans", len(ps))
	}
	var promo, normal map[string]any
	seen := map[int64]bool{}
	for _, p := range ps {
		if seen[n(p["expeditionId"])] || n(p["state"]) != 1 {
			t.Fatalf("plans: %v", ps)
		}
		seen[n(p["expeditionId"])] = true
		switch {
		case n(p["usingSlotNumber"]) == 1:
			promo = p
		case normal == nil:
			normal = p
		}
		if id := n(p["expeditionId"]); id >= 9000 {
			t.Errorf("expired expedition %d offered", id)
		}
	}
	if promo == nil || n(promo["expeditionId"]) != 1 || n(promo["promotedRankId"]) != 2 {
		t.Fatalf("slot 1 plan: %v", promo)
	}
	// Renew once (the only count), then it is gone until healed with 100 stones.
	do("ExpeditionPlanRenew", msgpack.Map{}, "0")
	do("ExpeditionPlanRenew", msgpack.Map{}, "49021")
	stones := func() int64 { return n(c.fetchData("OwnerInfoFetch", "freePaymentStoneCount")) }
	s0 := stones()
	do("ExpeditionPlanRenewableHeal", msgpack.Map{{Key: "execCount", Value: 2}}, "49031")
	do("ExpeditionPlanRenewableHeal", msgpack.Map{{Key: "execCount", Value: 1}}, "0")
	if s0-stones() != 100 || personal("planRenewableCount") != 1 {
		t.Fatalf("heal: %d stones, count %d", s0-stones(), personal("planRenewableCount"))
	}
	ps = plans()
	for _, p := range ps {
		if n(p["usingSlotNumber"]) == 1 {
			promo = p
		} else {
			normal = p
		}
	}
	units := c.fetchRows("UnitListFetch", "")
	u1, u2 := units[0]["unitUniqueId"], units[1]["unitUniqueId"]
	// The level-up test: 1 minute at any power, promotes to rank 2.
	do("ExpeditionPlanSelect", msgpack.Map{{Key: "planUniqueId", Value: promo["planUniqueId"]}}, "0")
	if personal("selectingPlanUniqueId") != n(promo["planUniqueId"]) {
		t.Fatal("ExpeditionPlanSelect not saved")
	}
	decide := func(plan any, power, bonus int, want string, units ...any) {
		t.Helper()
		do("ExpeditionReservedDecide", msgpack.Map{{Key: "planUniqueId", Value: plan}, {Key: "unitUniqueIds", Value: units},
			{Key: "totalBattlePower", Value: power}, {Key: "bonusUnitCount", Value: bonus}}, want)
	}
	decide(promo["planUniqueId"], 30000, 0, "0", u1)
	decide(normal["planUniqueId"], 30000, 0, "49050", u2) // rank 1 queues one
	rs := reserved()
	if len(rs) != 1 || n(rs[0]["state"]) != 2 || n(rs[0]["requiredSeconds"]) != 60 || n(rs[0]["promotedRankId"]) != 2 {
		t.Fatalf("reserved: %v", rs)
	}
	for _, p := range plans() {
		if n(p["planUniqueId"]) == n(promo["planUniqueId"]) && n(p["state"]) != 2 {
			t.Fatalf("promotion plan not progressing: %v", p)
		}
	}
	rid := rs[0]["reservedUniqueId"]
	do("ExpeditionReservedFinishCheck", msgpack.Map{}, "0")
	if n(reserved()[0]["state"]) != 2 {
		t.Fatal("finished early")
	}
	clock = clock.Add(61 * time.Second)
	do("ExpeditionReservedFinishCheck", msgpack.Map{}, "0")
	if rs := reserved(); n(rs[0]["state"]) != 3 || n(rs[0]["result"]) != 1 { // 0 bonus units: always Succeed
		t.Fatalf("after finish: %v", rs)
	}
	r := do("ExpeditionRewardReceive", msgpack.Map{{Key: "reservedUniqueIds", Value: []any{rid}}}, "0")
	if ids, _ := get(r, "reservedUniqueIds").([]any); len(ids) != 1 {
		t.Fatalf("RewardReceive reply: %v", r)
	}
	if personal("rankId") != 2 || len(reserved()) != 0 || len(plans()) != 5 {
		t.Fatalf("after receive: rank %d, %d reserved, %d plans", personal("rankId"), len(reserved()), len(plans()))
	}
	have := 0
	for _, x := range c.fetchRows("ExchangeItemListFetch", "") {
		if n(x["exchangeItemId"]) == 13 {
			have = int(n(x["havingCount"]))
		}
	}
	if have != 500 {
		t.Errorf("探索の証 %d, want 500", have)
	}
	// Rank 2: a two-long queue that runs one after the other; shortening the first costs 5 stones a minute.
	do("ExpeditionPlanSupply", msgpack.Map{}, "0")
	ps = plans()
	var a, b map[string]any
	for _, p := range ps {
		if n(p["usingSlotNumber"]) == 1 {
			if n(p["expeditionId"]) != 2 {
				t.Fatalf("rank 2 slot 1: %v", p)
			}
		} else if a == nil {
			a = p
		} else if b == nil {
			b = p
		}
	}
	decide(a["planUniqueId"], 0, 6, "0", u1)
	decide(b["planUniqueId"], 0, 0, "49050", u2, u2)
	decide(b["planUniqueId"], 0, 0, "0", u1, u2) // u1 may queue twice
	rs = reserved()
	if len(rs) != 2 || n(rs[0]["state"]) != 2 || n(rs[1]["state"]) != 1 {
		t.Fatalf("queue: %v", rs)
	}
	ea := srv.byID("Expedition", int(n(a["expeditionId"])))
	if n(rs[0]["requiredSeconds"]) != int64(num(ea["maxRequiredMinutes"])*60) {
		t.Errorf("power 0: %d s", n(rs[0]["requiredSeconds"]))
	}
	clock = clock.Add(30 * time.Second)
	left := (num(ea["maxRequiredMinutes"])*60 - 30 + 59) / 60
	s0 = stones()
	do("ExpeditionReservedShorten", msgpack.Map{{Key: "reservedUniqueId", Value: rs[0]["reservedUniqueId"]},
		{Key: "shortenedMinutes", Value: left}}, "0")
	if got := s0 - stones(); got != int64(5*left) {
		t.Errorf("shorten cost %d, want %d", got, 5*left)
	}
	rs = reserved()
	if n(rs[0]["state"]) != 3 || n(rs[1]["state"]) != 2 || int64(toFloat(rs[1]["departureTime"])) != clock.Unix() {
		t.Fatalf("after shorten: %v", rs)
	}
	if n(c.fetchData("DailyInfoFetch", "expeditionReservedCount")) != 3 {
		t.Error("daily expedition count")
	}
}

func TestForging(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	c := login(t, ts)
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	owner := srv.store.ByOwner(oid)
	do := func(ep string, req msgpack.Map, want string) msgpack.Map {
		t.Helper()
		r, code := c.call("POST", ep, req)
		if code != want {
			t.Fatalf("%s: code %s, want %s", ep, code, want)
		}
		return r
	}
	var weapon, armor store.Record
	if err := srv.store.Update(func() error {
		for _, id := range []int{1001, 1001, 1005} {
			if _, err := srv.grant(owner, rewardExchangeItem, id, 1, 0); err != nil {
				return err
			}
		}
		for _, id := range []int{9, 1, 2, 3, 4, 5, 6, 7, 8, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20} {
			eq := srv.addEquipment(owner, id, 0)
			switch num(srv.byID("Equipment", id)["equipmentKind"]) {
			case equipmentKindWeapon:
				weapon = eq
			case equipmentKindArmor:
				armor = eq
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if weapon == nil || armor == nil {
		t.Fatal("no weapon or armor to enchant")
	}
	if n(c.fetchData("ForgingPersonalInfoFetch", "personalUniqueId")) != 0 {
		t.Fatal("personal record before ForgingEntry")
	}
	do("ForgingSlateAnalyze", msgpack.Map{{Key: "slateIds", Value: []any{}}}, "49100")
	do("ForgingSlateAnalyze", msgpack.Map{{Key: "slateIds", Value: []any{9}}}, "49100") // creates the record anyway
	if n(c.fetchData("ForgingPersonalInfoFetch", "personalUniqueId")) == 0 {
		t.Fatal("an action without ForgingEntry did not create the personal record")
	}
	do("ForgingEntry", msgpack.Map{}, "0")
	do("ForgingSlateAnalyze", msgpack.Map{{Key: "slateIds", Value: []any{1, 1, 1}}}, "49102") // only two black chips
	r := do("ForgingSlateAnalyze", msgpack.Map{{Key: "slateIds", Value: []any{1, 1, 5}}}, "0")
	if ids, _ := get(r, "recipeUniqueIds").([]any); len(ids) != 3 {
		t.Fatalf("analyze reply: %v", r)
	}
	recipes := c.fetchRows("ForgingRecipeListFetch", "")
	if len(recipes) != 3 || n(c.fetchData("ForgingPersonalInfoFetch", "recipeObtainedCount")) != 3 {
		t.Fatalf("recipes: %v", recipes)
	}
	var rainbow map[string]any
	for _, rc := range recipes {
		skills := 0
		for i := 1; i <= 3; i++ {
			if n(rc["skillId"+strconv.Itoa(i)]) != 0 {
				skills++
			}
		}
		if rc["originSlateId"] == nil || n(rc["remainingUseableCount"]) != 1 || skills == 0 {
			t.Errorf("recipe: %v", rc)
		}
		if n(rc["originSlateId"]) == 5 {
			rainbow = rc
			if r := n(rc["rarityId"]); r < 4 || skills < 2 { // slate table 5: ★4/★5; their slot tables give 2-3 skills
				t.Errorf("rainbow chip recipe: %v", rc)
			}
		}
	}
	target := weapon
	pidKind := int64(1)
	if n(rainbow["enchantableTarget"]) == 2 {
		target, pidKind = armor, 2
	}
	pid := pidKind<<32 | int64(num(target["equipmentUniqueId"]))
	enchant := func(want string) {
		t.Helper()
		do("ForgingSkillEnchant", msgpack.Map{{Key: "personalEquipmentId", Value: pid},
			{Key: "recipeUniqueId", Value: rainbow["recipeUniqueId"]}}, want)
	}
	enchant("49110") // ★4+ needs 3+ limit breaks
	srv.store.Update(func() error { target["limitBreakCount"] = 4; return nil })
	do("ForgingRecipeLockChange", msgpack.Map{{Key: "recipeUniqueId", Value: rainbow["recipeUniqueId"]}, {Key: "locking", Value: true}}, "0")
	enchant("0")
	enchant("49110") // used up
	r, _ = c.call("POST", "EquipmentListFetch", msgpack.Map{})
	ench, _ := get(r, "enchantDatas").([]any)
	if len(ench) != 1 || num(target["forgingEnchantUniqueId"]) == 0 || len(c.fetchRows("ForgingRecipeListFetch", "")) != 2 {
		t.Fatalf("after enchant: %v, equipment %v", ench, target)
	}
	if n(c.fetchData("ForgingPersonalInfoFetch", "skillEnchantedCount")) != 1 {
		t.Error("skillEnchantedCount")
	}
	var ids []any
	for _, rc := range c.fetchRows("ForgingRecipeListFetch", "") {
		ids = append(ids, rc["recipeUniqueId"])
	}
	m0 := n(c.fetchData("OwnerInfoFetch", "gameMoneyCount"))
	do("ForgingRecipeSell", msgpack.Map{{Key: "recipeUniqueIds", Value: ids}}, "0")
	if got := n(c.fetchData("OwnerInfoFetch", "gameMoneyCount")) - m0; got < 200 || len(c.fetchRows("ForgingRecipeListFetch", "")) != 0 {
		t.Errorf("sold for %d", got)
	}
}

func TestTowerQuest(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, jst)
	srv.cfg.Now = func() time.Time { return clock }
	c := login(t, ts)
	do := func(ep string, req msgpack.Map, want string) msgpack.Map {
		t.Helper()
		r, code := c.call("POST", ep, req)
		if code != want {
			t.Fatalf("%s: code %s, want %s", ep, code, want)
		}
		return r
	}
	open := func() row {
		for _, r := range srv.rows("TowerQuestSchedule") {
			if towerOpen(r, clock.Unix()) {
				return r
			}
		}
		t.Fatalf("no tower open at %v", clock)
		return nil
	}
	sch := open()
	if toFloat(sch["openEndTime"])-toFloat(sch["openStartTime"]) != 7*24*3600-1 {
		t.Errorf("schedule %v is not a week", sch)
	}
	tower := num(sch["towerQuestId"])
	floor := func(fl int) int {
		for _, f := range srv.where("TowerQuestFloor", "towerQuestId", tower) {
			if num(f["floorNumber"]) == fl {
				return num(f["towerQuestFloorId"])
			}
		}
		t.Fatalf("tower %d has no floor %d", tower, fl)
		return 0
	}
	party := c.fetchRows("PartyListFetch", "")[0]["partyUniqueId"]
	start := func(fl int, want string) string {
		t.Helper()
		do("TowerQuestStart", msgpack.Map{{Key: "scheduleId", Value: sch["towerQuestScheduleId"]},
			{Key: "floorId", Value: floor(fl)}, {Key: "partyUniqueId", Value: party}}, want)
		if want != "0" {
			return ""
		}
		r, _ := c.call("POST", "BattleSessionFetch", msgpack.Map{})
		d := get(r, "data").(msgpack.Map)
		if n(get(d, "currentTowerQuestFloorId")) != int64(floor(fl)) || n(get(d, "towerQuestScheduleId")) == 0 || n(get(d, "waveId")) == 0 {
			t.Fatalf("session: %v", d)
		}
		return get(d, "battleSessionToken").(string)
	}
	start(1, "48200") // not entered
	do("TowerQuestEntry", msgpack.Map{{Key: "scheduleId", Value: num(sch["towerQuestScheduleId"]) - 1}}, "48101")
	do("TowerQuestEntry", msgpack.Map{{Key: "scheduleId", Value: sch["towerQuestScheduleId"]}}, "0")
	start(2, "48200") // floor 1 first
	tok := start(1, "0")
	medals := func() int64 {
		for _, x := range c.fetchRows("ExchangeItemListFetch", "") {
			if n(x["exchangeItemId"]) == 12 {
				return n(x["havingCount"])
			}
		}
		return 0
	}
	m0 := medals()
	move := func(from, to int, want string) {
		t.Helper()
		do("TowerQuestMove", msgpack.Map{{Key: "battleSessionToken", Value: tok}, {Key: "resultBinary", Value: []byte{}},
			{Key: "fromFloorId", Value: floor(from)}, {Key: "toFloorId", Value: floor(to)}}, want)
	}
	move(2, 3, "48300")
	move(1, 2, "0")
	move(2, 3, "0")
	if medals() <= m0 {
		t.Error("no tower medals for floors 1-2")
	}
	r := do("TowerQuestFinish", msgpack.Map{{Key: "battleSessionToken", Value: tok}}, "0")
	ids, _ := get(r, "clearFloorIds").([]any)
	if len(ids) != 2 || n(ids[0]) != int64(floor(1)) {
		t.Fatalf("Finish: %v", r)
	}
	prog := c.fetchRows("TowerQuestProgressFetch", "")
	if len(prog) != 1 || n(prog[0]["clearFloorNumber"]) != 2 {
		t.Fatalf("progress: %v", prog)
	}
	// Replaying floor 1 pays nothing; next week starts over and keeps the best.
	tok = start(1, "0")
	m1 := medals()
	move(1, 2, "0")
	if medals() != m1 {
		t.Error("floor 1 paid twice in a week")
	}
	clock = clock.Add(7 * 24 * time.Hour)
	sch = open()
	tower = num(sch["towerQuestId"])
	do("TowerQuestEntry", msgpack.Map{{Key: "scheduleId", Value: sch["towerQuestScheduleId"]}}, "0")
	if len(c.fetchRows("TowerQuestProgressFetch", "")) != 2 {
		t.Error("next week's tower should be another element")
	}
}

// The login that creates the account already shows the day's visuals: the next login that day must
// hide them, and the first one of the next day shows them again.
// The profile has room for 8 digits: new accounts get such an ID, and the 9-digit ones of older versions are
// replaced once, on disk too, without touching anything else.
func TestProfileID(t *testing.T) {
	ts, dir := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	c, c2 := login(t, ts), login(t, ts)
	id := func(c *client) int { return int(n(c.fetchData("OwnerInfoFetch", "userSearchId"))) }
	a, b := id(c), id(c2)
	for _, v := range []int{a, b} {
		if len(fmt.Sprintf("%08d", v)) != 8 {
			t.Errorf("profile ID %d doesn't have 8 digits", v)
		}
	}
	if a == b {
		t.Errorf("two accounts with the ID %d", a)
	}
	if n, err := srv.UpgradeAccounts(); n != 0 || err != nil {
		t.Errorf("new accounts upgraded: %d %v", n, err)
	}
	u := srv.store.ByOwner(int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId"))))
	before, _ := json.Marshal(u)
	srv.store.Update(func() error { u.First("OwnerUserData")["userSearchId"] = 100000000 + u.OwnerUniqueID; return nil })
	if n, err := srv.UpgradeAccounts(); n != 1 || err != nil {
		t.Fatalf("old account: upgraded %d, %v", n, err)
	}
	if n, _ := srv.UpgradeAccounts(); n != 0 {
		t.Errorf("upgraded again: %d", n)
	}
	if got := id(c); got != a {
		t.Errorf("old account's ID is now %d, want %d", got, a)
	}
	st, err := store.Open(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	var x, y any
	after, _ := json.Marshal(st.ByOwner(u.OwnerUniqueID))
	json.Unmarshal(before, &x)
	json.Unmarshal(after, &y)
	if !reflect.DeepEqual(x, y) {
		t.Error("the upgrade changed more than the ID, or didn't save it")
	}
}

func TestInformationVisualsNewGuest(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	clock := time.Date(2026, 12, 24, 20, 0, 0, 0, jst)
	srv.cfg.Now = func() time.Time { return clock }
	c := login(t, ts)
	hidden := func() string {
		s, _ := c.fetchData("OwnerRecordInfoFetch", "todaySkipInformationVisualIdCsv").(string)
		return s
	}
	relogin := func() {
		t.Helper()
		r, code := c.call("POST", "OwnerStartup", msgpack.Map{{Key: "type", Value: 3}})
		data, _ := get(r, "data").(msgpack.Map)
		if code != "0" || data == nil {
			t.Fatalf("OwnerStartup: %v %v", code, r)
		}
		c.sess = get(data, "loginSessionToken").(string)
	}
	if s := hidden(); s != "" {
		t.Fatalf("a new guest's first login hides %q", s)
	}
	clock = clock.Add(20 * time.Minute)
	relogin()
	if s := hidden(); strings.Count(s, ",")+1 != len(srv.rows("InformationVisual")) {
		t.Fatalf("second login of the first day hides %q", s)
	}
	clock = clock.Add(9 * time.Hour) // past 05:00
	relogin()
	if s := hidden(); s != "" {
		t.Fatalf("next day hides %q", s[:min(len(s), 40)])
	}
}

func TestInformationVisualsOncePerDay(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	c := login(t, ts)
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	u := srv.store.ByOwner(oid)
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, jst)
	skip := func(at time.Time) string {
		srv.store.Update(func() error { srv.dailyInformationVisuals(u, at); return nil })
		s, _ := c.fetchData("OwnerRecordInfoFetch", "todaySkipInformationVisualIdCsv").(string)
		return s
	}
	if s := skip(clock); s != "" {
		t.Fatalf("first login of the day hides %q", s)
	}
	if s := skip(clock.Add(3 * time.Hour)); strings.Count(s, ",")+1 != len(srv.rows("InformationVisual")) {
		t.Fatalf("second login of the day hides %d of %d", strings.Count(s, ",")+1, len(srv.rows("InformationVisual")))
	}
	if s := skip(clock.Add(19 * time.Hour)); s != "" { // 05:00 next day
		t.Fatalf("next day hides %q", s[:min(len(s), 40)])
	}
	if _, code := c.call("POST", "InformationVisualSkipTargetsUpdate", msgpack.Map{{Key: "todayVisualIdCsv", Value: "1,67"}}); code != "0" {
		t.Fatal(code)
	}
	if s, _ := c.fetchData("OwnerRecordInfoFetch", "todaySkipInformationVisualIdCsv").(string); s != "1,67" {
		t.Fatalf("skip tap not saved: %q", s)
	}
}

func TestBossQuest(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, jst) // a Monday
	srv.cfg.Now = func() time.Time { return clock }
	c := login(t, ts)
	party := c.fetchRows("PartyListFetch", "")[0]["partyUniqueId"]
	start := func(id int, want string) {
		t.Helper()
		if _, code := c.call("POST", "BossQuestStart", msgpack.Map{{Key: "bossQuestId", Value: id},
			{Key: "partyUniqueId", Value: party}}); code != want {
			t.Fatalf("BossQuestStart %d: code %s, want %s", id, code, want)
		}
	}
	token := func() any {
		r, _ := c.call("POST", "BattleSessionFetch", msgpack.Map{})
		return get(get(r, "data").(msgpack.Map), "battleSessionToken")
	}
	succeed := func(secs, flags int) {
		t.Helper()
		if _, code := c.call("POST", "BossQuestSucceed", msgpack.Map{{Key: "battleSessionToken", Value: token()},
			{Key: "resultBinary", Value: []byte("x")}, {Key: "dropBonusBinary", Value: []byte{}},
			{Key: "clearSeconds", Value: secs}, {Key: "partyRecordBinary", Value: []byte("party")},
			{Key: "partyCharacterFlags", Value: flags}}); code != "0" {
			t.Fatalf("BossQuestSucceed: %s", code)
		}
	}
	progress := func(id int64) map[string]any {
		for _, r := range c.fetchRows("BossQuestProgressFetch", "") {
			if n(r["bossQuestId"]) == id {
				return r
			}
		}
		return nil
	}
	presents := func() int { return len(c.fetchRows("PresentListFetch", "")) }

	// VS ボルケーノウィング Battle 1 (4001) then 2 (4002, needs 4001).
	start(4002, "47500")
	start(4001, "0")
	if p := progress(4001); n(p["challengeCount"]) != 1 || n(p["clearCount"]) != 0 {
		t.Fatalf("after start: %v", p)
	}
	if r, _ := c.call("POST", "BossQuestFail", msgpack.Map{{Key: "battleSessionToken", Value: token()}}); r == nil {
		t.Fatal("fail")
	}
	start(4001, "0")
	p0 := presents()
	succeed(200, 0b101)
	p := progress(4001)
	if n(p["clearCount"]) != 1 || n(p["challengeCount"]) != 2 || n(p["clearedCharacterFlags"]) != 0b101 {
		t.Fatalf("after clear: %v", p)
	}
	if b, _ := p["clearedGroupBinary"].([]byte); string(b) != base64.StdEncoding.EncodeToString([]byte{1, 0, 0, 0, 5, 0, 0, 0}) {
		t.Errorf("clearedGroupBinary %q", p["clearedGroupBinary"])
	}
	if got := presents(); got != p0+1 {
		t.Errorf("first clear reward: presents %d → %d", p0, got)
	}
	if recs := c.fetchRows("BossQuestPersonalRecordListFetch", ""); len(recs) != 1 || n(recs[0]["clearSeconds"]) != 200 {
		t.Errorf("records: %v", recs)
	}
	if v := c.fetchData("BossQuestOverallPersonalInfoFetch", "winQuestCount"); n(v) != 1 {
		t.Errorf("winQuestCount %v", v)
	}

	// 200 s earns challenges 103 (210 s) and 104 (240 s), not 101/102.
	recv := func(ids []any, want string) msgpack.Map {
		t.Helper()
		r, code := c.call("POST", "BossQuestChallengeRewardReceive", msgpack.Map{{Key: "bossQuestId", Value: 4001},
			{Key: "challengeIds", Value: ids}})
		if code != want {
			t.Fatalf("challenge %v: code %s, want %s", ids, code, want)
		}
		return r
	}
	r := recv([]any{103, 104, 101}, "0")
	if ids, _ := get(r, "challengeIds").([]any); len(ids) != 2 {
		t.Errorf("granted %v", ids)
	}
	recv([]any{103}, "47810")
	if got := presents(); got != p0+3 {
		t.Errorf("challenge rewards: presents %d → %d", p0, got)
	}

	// A second clear of the same boss is not a new win; 4002 is.
	start(4001, "0")
	succeed(140, 0b101)
	recv([]any{101, 102}, "0")
	start(4002, "0")
	succeed(100, 0b11)
	if v := c.fetchData("BossQuestOverallPersonalInfoFetch", "winQuestCount"); n(v) != 2 {
		t.Errorf("winQuestCount %v", v)
	}

	// Next week: 2 wins move to last week; bonus 1 (1 win) is claimable, bonus 2 (5) is not.
	clock = clock.AddDate(0, 0, 7)
	ov := func(k string) any { return c.fetchData("BossQuestOverallPersonalInfoFetch", k) }
	if n(ov("winQuestCount")) != 0 || n(ov("lastWeekWinQuestCount")) != 2 {
		t.Fatalf("after the week change: %v / %v", ov("winQuestCount"), ov("lastWeekWinQuestCount"))
	}
	if _, code := c.call("POST", "BossQuestOverallBonusRewardReceive", msgpack.Map{{Key: "bonusIds", Value: []any{2}}}); code != "47820" {
		t.Errorf("bonus 2: %s", code)
	}
	p1 := presents()
	if _, code := c.call("POST", "BossQuestOverallBonusRewardReceive", msgpack.Map{{Key: "bonusIds", Value: []any{1}}}); code != "0" {
		t.Fatalf("bonus 1: %s", code)
	}
	if got := presents(); got != p1+2 || ov("receivedBonusIdCsv") != "1" {
		t.Errorf("bonus 1: presents %d → %d, received %v", p1, got, ov("receivedBonusIdCsv"))
	}
	// Two weeks without play: last week counts 0.
	clock = clock.AddDate(0, 0, 14)
	if n(ov("lastWeekWinQuestCount")) != 0 {
		t.Errorf("lastWeekWinQuestCount after a gap: %v", ov("lastWeekWinQuestCount"))
	}

	// World ranking (no authentication): the player's best time.
	anon := &client{t: t, base: ts.URL, token: apicodec.DefaultToken}
	r, code := anon.call("POST", "BossQuestWorldRankingFetch", msgpack.Map{{Key: "bossQuestId", Value: 4001}})
	if code != "0" {
		t.Fatalf("ranking: %s", code)
	}
	if d, _ := get(r, "datas").([]any); len(d) != 1 {
		t.Errorf("ranking datas %v", d)
	}
}

func TestRankingEvent(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	// Ranking event 21 (冽氷の破壊竜 vol.3) is open 2026-12-03 16:00 → 12-10 05:00 in the rotation.
	clock := time.Date(2026, 12, 6, 10, 0, 0, 0, jst)
	srv.cfg.Now = func() time.Time { return clock }
	srv.rotateEvents(nil)
	c := login(t, ts)
	party := c.fetchRows("PartyListFetch", "")[0]["partyUniqueId"]
	call := func(ep string, args msgpack.Map, want string) msgpack.Map {
		t.Helper()
		r, code := c.call("POST", ep, args)
		if code != want {
			t.Fatalf("%s: code %s, want %s", ep, code, want)
		}
		return r
	}
	ev := msgpack.KV{Key: "eventId", Value: 21}
	start := func(q int, want string) {
		t.Helper()
		call("RankingEventQuestStart", msgpack.Map{{Key: "questId", Value: q}, {Key: "partyUniqueId", Value: party}}, want)
	}
	succeed := func(damage int64) {
		t.Helper()
		r, _ := c.call("POST", "BattleSessionFetch", msgpack.Map{})
		call("RankingEventQuestSucceed", msgpack.Map{{Key: "battleSessionToken", Value: get(get(r, "data").(msgpack.Map), "battleSessionToken")},
			{Key: "resultBinary", Value: []byte("x")}, {Key: "dropBonusBinary", Value: []byte{}},
			{Key: "damageValue", Value: damage}, {Key: "partyRecordBinary", Value: []byte("party")}}, "0")
	}
	progress := func() map[string]any {
		for _, r := range c.fetchRows("RankingEventProgressFetch", "") {
			if n(r["eventId"]) == 21 {
				return r
			}
		}
		return nil
	}
	medals := func() int64 {
		for _, r := range c.fetchRows("ExchangeItemListFetch", "") {
			if n(r["exchangeItemId"]) == 16 {
				return n(r["havingCount"])
			}
		}
		return 0
	}
	presents := func() int { return len(c.fetchRows("PresentListFetch", "")) }

	start(2111, "49310") // not entered
	call("RankingEventEntry", msgpack.Map{ev}, "0")
	if p := progress(); p == nil || n(p["highScore"]) != 0 {
		t.Fatalf("after entry: %v", p)
	}
	// Easy (bonus 100%, limit 3000): 10/1000 × 1,000,000 = 10,000 → 3000; medals 4% × 3000 + 650 = 770.
	start(2111, "0")
	succeed(1_000_000)
	if p := progress(); n(p["highScore"]) != 3000 || n(p["dailyHighScore"]) != 3000 || n(p["dailyMedalChallengeObtainedCount"]) != 770 {
		t.Fatalf("after easy: %v", p)
	}
	// Hard (bonus 200%, no limit): 10/1000 × 400,000 × 2 = 8000; medals 970 (+200).
	start(2113, "0")
	succeed(400_000)
	if p := progress(); n(p["highScore"]) != 8000 || string(p["partyRecordBinary"].([]byte)) != "party" {
		t.Fatalf("after hard: %v", p)
	}
	if m := medals(); m != 970 {
		t.Fatalf("medals %d, want 970", m)
	}
	p0 := presents()
	r := call("RankingEventScoreRewardReceive", msgpack.Map{ev, {Key: "scoreRewardIds", Value: []any{2101, 2112}}}, "0")
	if ids, _ := get(r, "scoreRewardIds").([]any); len(ids) != 1 || n(ids[0]) != 2101 {
		t.Fatalf("score rewards: %v", ids)
	}
	r = call("RankingEventMedalRewardReceive", msgpack.Map{ev, {Key: "medalRewardIds", Value: []any{201, 202, 203}}}, "0")
	if ids, _ := get(r, "medalRewardIds").([]any); len(ids) != 2 {
		t.Fatalf("medal rewards: %v", ids)
	}
	if got := presents(); got != p0+3 {
		t.Fatalf("presents %d → %d", p0, got)
	}
	call("RankingEventScoreRewardReceive", msgpack.Map{ev, {Key: "scoreRewardIds", Value: []any{2101}}}, "49340")
	// Free quest: AP, drops (its waves drop daily medals too), no score.
	start(2121, "0")
	succeed(9_999_999)
	if p := progress(); n(p["highScore"]) != 8000 {
		t.Fatalf("free quest scored: %v", p)
	}

	// Snapshot: one entry (this player, 8000).
	r = call("RankingEventSnapshotFetch", msgpack.Map{ev, {Key: "fetchedDataUpdateTime", Value: 0}}, "0")
	bin, _ := get(get(r, "data").(msgpack.Map), "unsortedRecordBinary").([]byte)
	raw, err := base64.StdEncoding.DecodeString(string(bin))
	if err != nil || len(raw) != 12 || binary.LittleEndian.Uint32(raw) != 1 || binary.LittleEndian.Uint32(raw[8:]) != 8000 {
		t.Fatalf("snapshot %q", bin)
	}

	// Next day (05:00): the daily fields and the medals start over, the high score stays.
	clock = clock.Add(24 * time.Hour)
	if p := progress(); n(p["dailyHighScore"]) != 0 || n(p["dailyMedalChallengeObtainedCount"]) != 0 ||
		p["receivedMedalRewardIdCsv"] != "" || n(p["highScore"]) != 8000 {
		t.Fatalf("next day: %v", p)
	}
	if m := medals(); m != 0 {
		t.Fatalf("medals next day %d", m)
	}

	// Results: 2026-12-10 16:00 → 12-17 05:00.
	call("RankingEventOrderRewardReceive", msgpack.Map{ev}, "49361")
	clock = time.Date(2026, 12, 10, 17, 0, 0, 0, jst)
	r = call("RankingEventResultFetch", msgpack.Map{ev}, "0")
	if d := get(r, "data").(msgpack.Map); n(get(d, "orderNumber")) != 1 || n(get(d, "score")) != 8000 {
		t.Fatalf("result %v", d)
	}
	p0 = presents()
	call("RankingEventOrderRewardReceive", msgpack.Map{ev}, "0")
	if got := presents(); got <= p0 {
		t.Fatalf("order rewards: presents %d → %d", p0, got)
	}
	call("RankingEventOrderRewardReceive", msgpack.Map{ev}, "49360")
	pid := progress()["progressUniqueId"]
	call("RankingEventProgressClean", msgpack.Map{{Key: "progressUniqueId", Value: pid}}, "49370")
	clock = time.Date(2026, 12, 17, 6, 0, 0, 0, jst)
	call("RankingEventProgressClean", msgpack.Map{{Key: "progressUniqueId", Value: pid}}, "0")
	if p := progress(); p != nil {
		t.Fatalf("progress not cleaned: %v", p)
	}
}

func TestBoxGacha(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	// Box gacha 1004 (raid 1004 reopened) is buyable until 2026-12-10 12:00 in the rotation; 4 × item 104 a draw.
	clock := time.Date(2026, 12, 6, 12, 0, 0, 0, jst)
	srv.cfg.Now = func() time.Time { return clock }
	srv.rotateEvents(nil)
	c := login(t, ts)
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	owner := srv.store.ByOwner(oid)
	give := func(k int) {
		srv.store.Update(func() error { _, err := srv.grant(owner, rewardExchangeItem, 104, k, 0); return err })
	}
	call := func(ep string, args msgpack.Map, want string) msgpack.Map {
		t.Helper()
		r, code := c.call("POST", ep, args)
		if code != want {
			t.Fatalf("%s: code %s, want %s", ep, code, want)
		}
		return r
	}
	args := func(box int, kv ...msgpack.KV) msgpack.Map {
		return append(msgpack.Map{{Key: "boxGachaId", Value: 1004}, {Key: "boxNumber", Value: box}}, kv...)
	}
	record := func() map[string]any {
		for _, r := range c.fetchRows("BoxGachaBuyRecordFetch", "") {
			if n(r["boxGachaId"]) == 1004 {
				return r
			}
		}
		return nil
	}
	coins := func() int64 {
		for _, r := range c.fetchRows("ExchangeItemListFetch", "") {
			if n(r["exchangeItemId"]) == 104 {
				return n(r["havingCount"])
			}
		}
		return 0
	}

	call("BoxGachaBuy", args(1, msgpack.KV{Key: "buyCount", Value: 1}), "20102") // no coins
	give(1000)
	call("BoxGachaBuy", args(2, msgpack.KV{Key: "buyCount", Value: 1}), "20100") // not the current box
	call("BoxGachaBuy", args(1, msgpack.KV{Key: "buyCount", Value: 51}), "20100")
	r := call("BoxGachaBuy", args(1, msgpack.KV{Key: "buyCount", Value: 10}), "0")
	if d, _ := get(r, "datas").([]any); len(d) != 10 {
		t.Fatalf("datas %v", r)
	}
	rec := record()
	var counts map[string]int
	json.Unmarshal([]byte(rec["emissionCountJson"].(string)), &counts)
	sum := 0
	for _, v := range counts {
		sum += v
	}
	if sum != 10 || n(rec["boughtCount"]) != 10 || n(rec["resetCount"]) != 0 || coins() != 960 {
		t.Fatalf("after 10 draws: %v, coins %d", rec, coins())
	}
	call("BoxGachaReset", args(1), "20150") // featured prizes left (unless all 5 came out in 10 draws)
	call("BoxGachaBulkBuy", args(1, msgpack.KV{Key: "expectedBuyCount", Value: 89}), "20110")
	call("BoxGachaBulkBuy", args(1, msgpack.KV{Key: "expectedBuyCount", Value: 90}), "0")
	if rec := record(); n(rec["boughtCount"]) != 100 || coins() != 600 {
		t.Fatalf("after bulk: %v, coins %d", rec, coins())
	}
	call("BoxGachaBuy", args(1, msgpack.KV{Key: "buyCount", Value: 1}), "20100") // empty
	call("BoxGachaReset", args(1), "0")
	if rec := record(); n(rec["resetCount"]) != 1 || rec["emissionCountJson"] != "{}" {
		t.Fatalf("after reset: %v", rec)
	}
	call("BoxGachaBuy", args(2, msgpack.KV{Key: "buyCount", Value: 1}), "0")

	// After the term the gacha closes; the next instance (50 weeks on) starts from box 1.
	clock = time.Date(2026, 12, 10, 13, 0, 0, 0, jst)
	call("BoxGachaBuy", args(2, msgpack.KV{Key: "buyCount", Value: 1}), "20101")
	clock = clock.AddDate(0, 0, 350)
	srv.rotateEvents(nil)
	if rec := record(); n(rec["resetCount"]) != 0 || n(rec["boughtCount"]) != 0 {
		t.Fatalf("next instance: %v", rec)
	}
}

func TestRaidEvent(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	// Raid 1009 (クリスマス, reopened) opens 2026-12-10 12:30 JST in the rotation.
	clock := time.Date(2026, 12, 10, 13, 0, 0, 0, jst)
	srv.cfg.Now = func() time.Time { return clock }
	srv.rotateEvents(nil)
	c := login(t, ts)
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	u := srv.store.ByOwner(oid)
	party := c.fetchRows("PartyListFetch", "")[0]["partyUniqueId"]
	call := func(ep string, args msgpack.Map, want string) msgpack.Map {
		t.Helper()
		r, code := c.call("POST", ep, args)
		if code != want {
			t.Fatalf("%s: code %s, want %s", ep, code, want)
		}
		return r
	}
	kv := func(k string, v any) msgpack.KV { return msgpack.KV{Key: k, Value: v} }
	register := func(story, diff int, want string) {
		t.Helper()
		call("RaidQuestBossRegister", msgpack.Map{kv("raidQuestKind", 2), kv("raidQuestBossId", 1009),
			kv("raidQuestDifficulty", diff), kv("appearanceNumber", 1), kv("raidEventStoryId", story)}, want)
	}
	bosses := func() []map[string]any {
		t.Helper()
		r := call("RaidQuestBossListFetch", msgpack.Map{kv("raidQuestKind", 2)}, "0")
		h, _ := get(r, "header").([]any)
		var out []map[string]any
		for _, row := range get(r, "datas").([]any) {
			m := map[string]any{}
			for i, v := range row.([]any) {
				m[h[i].(string)] = v
			}
			out = append(out, m)
		}
		return out
	}
	fight := func(uid any, damage int64, wantStart string) {
		t.Helper()
		call("RaidQuestStart", msgpack.Map{kv("raidQuestKind", 2), kv("raidQuestBossUniqueId", uid),
			kv("partyUniqueId", party), kv("freeChallengeRequired", true)}, wantStart)
		if wantStart != "0" {
			return
		}
		token := get(get(call("BattleSessionFetch", msgpack.Map{}, "0"), "data").(msgpack.Map), "battleSessionToken")
		call("RaidQuestFinish", msgpack.Map{kv("battleSessionToken", token), kv("damageValue", damage),
			kv("partyRecordBinary", []byte("party")), kv("freeChallengeRequired", true)}, "0")
	}
	sessionFree := func() bool {
		for _, s := range u.Records["BattleSessionUserData"] {
			return truthy(s[raidSessionFree])
		}
		return false
	}

	register(100903, 1, "32000")                                                     // prologue not read yet
	call("RaidEventStoryRead", msgpack.Map{kv("raidEventStoryId", 100906)}, "30700") // 5 defeats needed
	call("RaidEventStoryRead", msgpack.Map{kv("raidEventStoryId", 100901)}, "0")
	register(100903, 2, "32000") // EASY node, NORMAL difficulty
	register(100903, 1, "0")
	bs := bosses()
	if len(bs) != 1 || n(bs[0]["remainingHp"]) != 120000 || n(bs[0]["raidQuestBossState"]) != raidBossAppearing {
		t.Fatalf("bosses %v", bs)
	}
	uid := bs[0]["raidQuestBossUniqueId"]
	call("RaidQuestRewardReceive", msgpack.Map{kv("raidQuestKind", 2), kv("raidQuestBossUniqueId", uid)}, "32600") // alive

	fight(uid, 50000, "0")
	if n(bosses()[0]["remainingHp"]) != 70000 {
		t.Fatalf("after 50000 damage: %v", bosses())
	}
	// The boss list popup and the battle result fetch the boss by id without a session (fetchPolicy 1,
	// auth false), and so does the relief lottery (seen on the emulator 2026-12-07: E19000, 0 damage).
	anon := &client{t: t, base: c.base, token: apicodec.DefaultToken} // built-in token, no signature, no session
	tr, code := anon.call("POST", "TargetRaidQuestBossInfoFetch", msgpack.Map{kv("raidQuestKind", 2),
		kv("raidQuestBossUniqueIds", []any{uid, 999})})
	if code != "0" || len(get(tr, "datas").([]any)) != 1 {
		t.Fatalf("TargetRaidQuestBossInfoFetch: %s %v", code, tr)
	}
	if row := get(tr, "datas").([]any)[0].([]any); n(row[slices.Index(get(tr, "header").([]any), any("remainingHp"))]) != 70000 {
		t.Errorf("TargetRaidQuestBossInfoFetch row %v", row)
	}
	if _, code := anon.call("POST", "RaidQuestReliefRequestLotteryDraw", msgpack.Map{kv("raidQuestKind", 2),
		kv("lotteryUnitCount", 5), kv("bossFilterId", 100903)}); code != "0" {
		t.Errorf("RaidQuestReliefRequestLotteryDraw without a session: code %s", code)
	}
	fight(uid, 999999, "0") // clamped to the HP left
	b := bosses()[0]
	if n(b["remainingHp"]) != 0 || n(b["raidQuestBossState"]) != raidBossDefeated {
		t.Fatalf("not defeated: %v", b)
	}
	fight(uid, 1, "32103") // defeated bosses can't be fought

	r := call("RaidQuestRewardReceive", msgpack.Map{kv("raidQuestKind", 2), kv("raidQuestBossUniqueId", uid)}, "0")
	d, _ := get(r, "datas").([]any)
	if len(d) != 1 || n(get(d[0].(msgpack.Map), "rewardId")) != 109 || n(get(d[0].(msgpack.Map), "rewardAmount")) != 10 {
		t.Fatalf("reward %v", r) // SS: クリスマスカード ×10
	}
	call("RaidQuestRewardReceive", msgpack.Map{kv("raidQuestKind", 2), kv("raidQuestBossUniqueId", uid)}, "32601")
	rec := srv.raidRecord(u, 1009, 1)
	if num(rec["defeatedCount"]) != 1 || num(rec["oneFightDefeatedCount"]) != 0 || num(rec["dailyChallengeCount"]) != 2 {
		t.Fatalf("record %v", rec)
	}
	if p := srv.raidStory(u, 100903); num(p["clearCount"]) != 1 {
		t.Fatalf("EASY node %v", p)
	}
	for _, r := range c.fetchRows("ExchangeItemListFetch", "") {
		if n(r["exchangeItemId"]) == 109 && n(r["havingCount"]) != 10 {
			t.Fatalf("cards %v", r)
		}
	}

	// Third fight is the last free one today; the fourth costs 20 AP.
	register(100904, 2, "0")
	var uid2 any
	for _, b := range bosses() {
		if n(b["raidQuestBossState"]) == raidBossAppearing {
			uid2 = b["raidQuestBossUniqueId"]
		}
	}
	call("RaidQuestStart", msgpack.Map{kv("raidQuestKind", 2), kv("raidQuestBossUniqueId", uid2),
		kv("partyUniqueId", party), kv("freeChallengeRequired", true)}, "0")
	if !sessionFree() {
		t.Fatal("third challenge not free")
	}
	call("RaidQuestStart", msgpack.Map{kv("raidQuestKind", 2), kv("raidQuestBossUniqueId", uid2),
		kv("partyUniqueId", party), kv("freeChallengeRequired", true)}, "0")
	if sessionFree() {
		t.Fatal("fourth challenge free")
	}
	o := srv.store.ByOwner(oid)
	ap0 := srv.nowAp(owner(o), clock.Unix())
	token := get(get(call("BattleSessionFetch", msgpack.Map{}, "0"), "data").(msgpack.Map), "battleSessionToken")
	call("RaidQuestFinish", msgpack.Map{kv("battleSessionToken", token), kv("damageValue", 1000),
		kv("partyRecordBinary", []byte("party"))}, "0")
	if ap := srv.nowAp(owner(o), clock.Unix()); ap != ap0-20 && ap < ap0 { // a level-up refills AP
		t.Errorf("AP %d -> %d", ap0, ap)
	}

	// After the 05:00 day change the free challenges are back (the boss escapes at 13:00).
	clock = clock.Add(18 * time.Hour)
	call("RaidQuestStart", msgpack.Map{kv("raidQuestKind", 2), kv("raidQuestBossUniqueId", uid2),
		kv("partyUniqueId", party), kv("freeChallengeRequired", true)}, "0")
	if !sessionFree() {
		t.Error("free challenge not reset the next day")
	}
	receive2 := msgpack.Map{kv("raidQuestKind", 2), kv("raidQuestBossUniqueId", uid2)}
	call("RaidQuestRewardReceive", receive2, "32600") // still there
	// Once it has escaped, the game offers its result too (seen on the emulator 2026-12-24: 32600). It pays
	// the contribution level's reward (1,000 of 500,000 damage: C) and isn't counted as a defeat.
	clock = clock.Add(7 * time.Hour)
	er := call("RaidQuestRewardReceive", receive2, "0")
	rt := srv.byID("RaidQuestRewardTable", num(raidDiffField(srv.byID("RaidQuestBoss", 1009), 2, "RewardTableId")))
	want := srv.where("RaidQuestReward", "raidQuestRewardGroupId", num(rt["levelCRewardGroupId"]))
	if d, _ := get(er, "datas").([]any); len(want) != 1 || len(d) != 1 ||
		n(get(d[0].(msgpack.Map), "rewardId")) != int64(num(want[0]["rewardId"])) ||
		n(get(d[0].(msgpack.Map), "rewardAmount")) != int64(num(want[0]["rewardAmount"])) {
		t.Errorf("escaped boss's reward %v, want %v", er, want)
	}
	call("RaidQuestRewardReceive", receive2, "32601")
	if rec := srv.raidRecord(u, 1009, 2); num(rec["defeatedCount"]) != 0 || num(rec["oneFightDefeatedCount"]) != 0 {
		t.Errorf("an escaped boss counted as defeated: %v", rec)
	}
	if p := srv.raidStory(u, 100904); num(p["clearCount"]) != 0 {
		t.Errorf("an escaped boss cleared the NORMAL node: %v", p)
	}
	// The defeated boss is dropped a day after its defeat.
	for _, b := range bosses() {
		if b["raidQuestBossUniqueId"] == uid {
			t.Error("defeated boss still listed after a day")
		}
	}

	// Damage log: the client gets hex text of [u16 len][msgpack [owner, damage, time]]; the store keeps
	// that text as hex too.
	_, boss := raidFindBoss([]*store.User{u}, int(n(uid2)))
	text, _ := hex.DecodeString(boss["damageLogBinary"].(string))
	log, _ := hex.DecodeString(string(text))
	if len(log) != 26 || binary.LittleEndian.Uint16(log) != 24 || log[2] != 0x93 ||
		int32(binary.BigEndian.Uint32(log[4:])) != int32(oid) || int64(binary.BigEndian.Uint64(log[9:])) != 1000 {
		t.Errorf("damage log %x", log)
	}
}

func TestCampaignLoginBonusRotation(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	clock := time.Date(2026, 12, 6, 12, 0, 0, 0, jst) // campaign 22 (アップデート記念) is open in the rotation
	srv.cfg.Now = func() time.Time { return clock }
	srv.rotateEvents(nil)
	start := time.Unix(int64(toFloat(srv.byID("LoginBonus", 22)["openStartTime"])), 0).In(jst)
	clock = start.Add(time.Hour)
	c := login(t, ts)
	check := func() (got bool) {
		t.Helper()
		r, code := c.call("POST", "LoginBonusCheck", msgpack.Map{})
		if code != "0" {
			t.Fatalf("LoginBonusCheck: %s", code)
		}
		for _, id := range get(r, "loginBonusIds").([]any) {
			got = got || n(id) == 22
		}
		return got
	}
	days := func() int64 {
		for _, r := range c.fetchRows("LoginBonusProgressListFetch", "") {
			if n(r["loginBonusId"]) == 22 {
				return n(r["days"])
			}
		}
		return -1
	}
	for d := 1; d <= 7; d++ {
		if !check() || days() != int64(d) {
			t.Fatalf("day %d: progress %d", d, days())
		}
		clock = clock.Add(24 * time.Hour)
	}
	if check() || days() != 7 { // finished (Once), though the campaign is still open
		t.Fatalf("day 8: progress %d", days())
	}

	// 50 weeks later the campaign runs again and starts over.
	clock = start.Add(50*7*24*time.Hour + time.Hour)
	srv.rotateEvents(nil)
	if s := toFloat(srv.byID("LoginBonus", 22)["openStartTime"]); int64(s) != start.Add(50*7*24*time.Hour).Unix() {
		t.Fatalf("campaign 22 not rotated: %v", s)
	}
	if !check() || days() != 1 {
		t.Fatalf("next run: progress %d", days())
	}
}

func TestEventShopRotation(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	clock := time.Date(2026, 12, 6, 12, 0, 0, 0, jst) // second エンドエルピス period on again (to 2027-01-21)
	srv.cfg.Now = func() time.Time { return clock }
	srv.rotateEvents(nil)
	c := login(t, ts)
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	owner := srv.store.ByOwner(oid)
	give := func(item, k int) {
		srv.store.Update(func() error { _, err := srv.grant(owner, rewardExchangeItem, item, k, 0); return err })
	}
	having := func(item int64) int64 {
		for _, r := range c.fetchRows("ExchangeItemListFetch", "") {
			if n(r["exchangeItemId"]) == item {
				return n(r["havingCount"])
			}
		}
		return 0
	}
	buy := func(goods int, want int) {
		t.Helper()
		if _, code := c.call("POST", "ShopGoodsBuy", msgpack.Map{{Key: "shopGoodsId", Value: goods}, {Key: "buyCount", Value: 1}}); code != strconv.Itoa(want) {
			t.Fatalf("ShopGoodsBuy %d: code %s, want %d", goods, code, want)
		}
	}

	give(19, 200)                     // エンドエルピス (second period)
	buy(90001, ErrShopGoodsBuyTermNg) // first period's goods: not on sale
	buy(90143, ErrNone)               // ★5ユニット交換券, one per period
	buy(90143, ErrShopGoodsBuyLimitCount)
	if having(1) != 1 || having(19) != 160 {
		t.Fatalf("after the buy: tickets %d, エンドエルピス %d", having(1), having(19))
	}
	c.fetchRows("ShopBuyRecordFetch", "")

	// 金のハート (raid 1004's currency) is cleared at 2026-12-17 05:00, a week after its shop closed.
	clock = time.Date(2026, 12, 16, 12, 0, 0, 0, jst)
	c.call("POST", "DailyCheck", msgpack.Map{})
	give(104, 50)
	clock = time.Date(2026, 12, 17, 4, 0, 0, 0, jst) // same game day
	c.call("POST", "DailyCheck", msgpack.Map{})
	if having(104) != 50 {
		t.Fatalf("hearts cleared early: %d", having(104))
	}
	clock = time.Date(2026, 12, 17, 6, 0, 0, 0, jst)
	c.call("POST", "DailyCheck", msgpack.Map{})
	if having(104) != 0 || having(19) != 160 {
		t.Fatalf("after the reset: hearts %d, エンドエルピス %d", having(104), having(19))
	}

	// 50 weeks later the period runs again and its limit applies afresh.
	clock = time.Date(2026, 12, 6, 12, 0, 0, 0, jst).Add(50 * 7 * 24 * time.Hour)
	srv.rotateEvents(nil)
	c.fetchRows("ShopBuyRecordFetch", "")
	buy(90143, ErrNone)
}

func TestGachaPoints(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	c := login(t, ts)
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	owner := srv.store.ByOwner(oid)
	srv.store.Update(func() error { _, err := srv.grant(owner, rewardFreePaymentStone, 0, 50000, 0); return err })
	points := func(id int64) int64 {
		for _, r := range c.fetchRows("GachaPointListFetch", "") {
			if n(r["gachaPointId"]) == id {
				return n(r["havingCount"])
			}
		}
		return 0
	}
	gacha := func(id int) {
		t.Helper()
		if _, code := c.call("POST", "GachaBuy", msgpack.Map{{Key: "gachaId", Value: id}}); code != "0" {
			t.Fatalf("GachaBuy %d: %s", id, code)
		}
	}
	exchange := func(goods int, want string) {
		t.Helper()
		if _, code := c.call("POST", "ShopGoodsBuy", msgpack.Map{{Key: "shopGoodsId", Value: goods}, {Key: "buyCount", Value: 1}}); code != want {
			t.Fatalf("ShopGoodsBuy %d: %s, want %s", goods, code, want)
		}
	}
	// ビーストスレイヤー 小嶺 幸 pickup (group 1234) -> point shop 70, the featured unit 79 for 150 points.
	if p := num(srv.byID("Gacha", 12342)["gachaPointId"]); p != 70 {
		t.Fatalf("gacha 12342 point id %d, want 70", p)
	}
	gacha(12341) // single: 1 point
	for range 14 {
		gacha(12342) // ten: 10 points
	}
	if p := points(70); p != 141 {
		t.Fatalf("points after 141 draws: %d", p)
	}
	exchange(90068, "20503") // 150 needed
	for range 9 {
		gacha(12341)
	}
	exchange(90068, "0")
	if p := points(70); p != 0 {
		t.Errorf("points after the exchange: %d", p)
	}
	if u := find(owner, "UnitUserData", "unitId", 79); u == nil {
		t.Error("unit 79 not given by the point exchange")
	}
	// Ticket and daily gachas earn no points.
	if p := num(srv.byID("Gacha", 21)["gachaPointId"]); p != 0 {
		t.Errorf("ticket gacha has point id %d", p)
	}
}
