package server

// Admin tools (Phase 7): a small web page plus JSON endpoints for the person running the server, on
// their own listener (cmd/server -admin, 127.0.0.1:8081 by default) so the game's port never serves
// them. They replace -dev-grant and hand edits of state/users.json:
//
//	GET  /admin/                 the page (admin.html)
//	GET  /admin/api/players      every account with its name, rank, stones and money
//	GET  /admin/api/catalog      what can be given: reward kinds and their ids/names from the master data
//	POST /admin/api/grant        {owner, kind, id, amount}: one reward through the normal grant path
//	POST /admin/api/testpack     {owner}: the old -dev-grant pack
//	POST /admin/api/unlock       {owner, what}: story (every main episode cleared), memories (every past
//	                             event's stories), units (one of each unit), profile (every title, icon, background)
//	POST /admin/api/reset        {owner}: back to a fresh starter account, same login (the device stays signed in)
//	POST /admin/api/delete       {owner}: remove the account (that device then needs its app data cleared)
//	POST /admin/api/transfercode {owner, password}: issue an in-game transfer code (the game itself can't
//	                             in v1.23.0); enter it with the password on the new device's title screen
//	GET  /admin/api/export?owner=N  one account's records as a JSON file (no login credentials)
//	POST /admin/api/import       {owner, data}: replace that account's records with an exported file's,
//	                             keeping its login and display id (restore a backup onto a device's account)
//	GET  /admin/api/events       the 2022–23 raid and ranking events, which are on now, and the calendar
//	POST /admin/api/calendar     {kind: "raid"|"ranking", id} opens that event now; {kind: "rotation"} undoes it
//
// The client reads lists again when it changes screens, and event tables at its next
// MasterDataVersionCheck (a scene change); restarting the app always shows everything.
//
// Requests must name a loopback host (no DNS rebinding) and POSTs must be JSON (a page on another
// site can't send that without a CORS preflight, which is never answered). With Config.AdminKey set,
// they must also carry the key: ?key= once (answered with a cookie and a redirect without it), then the cookie.
// With Config.AdminLinkHash set, the page itself opens without a key and sends the code after its address's # with
// every request (X-Barcarolle-Code). That is the way for the phone's own browser. It gets no cookie: browsers send
// those to every port of 127.0.0.1, so another app on the phone could collect one.

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"barcarolle-rev/internal/master"
	"barcarolle-rev/internal/store"
)

//go:embed admin.html
var adminPage []byte

// AdminHandler serves the admin page and API.
func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/", http.StatusFound)
	})
	mux.HandleFunc("GET /admin/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Write(adminPage)
	})
	get := func(path string, fn func(r *http.Request) (any, error)) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) { s.adminReply(w, r, fn) })
	}
	post := func(path string, fn func(r *http.Request) (any, error)) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				http.Error(w, "JSON only", http.StatusUnsupportedMediaType)
				return
			}
			s.adminReply(w, r, fn)
		})
	}
	get("/admin/api/players", s.adminPlayers)
	get("/admin/api/catalog", s.adminCatalog)
	get("/admin/api/events", s.adminEvents)
	post("/admin/api/grant", s.adminGrant)
	post("/admin/api/testpack", s.adminTestPack)
	post("/admin/api/unlock", s.adminUnlock)
	post("/admin/api/reset", s.adminReset)
	post("/admin/api/delete", s.adminDelete)
	post("/admin/api/calendar", s.adminCalendar)
	post("/admin/api/transfercode", s.adminTransferCode)
	mux.HandleFunc("GET /admin/api/export", s.adminExport)
	mux.HandleFunc("POST /admin/api/import", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "JSON only", http.StatusUnsupportedMediaType)
			return
		}
		s.adminReply(w, r, s.adminImport)
	})
	return adminGuard(adminKeyGuard(s.cfg.AdminKey, s.cfg.AdminLinkHash, mux))
}

const adminCookie = "barcarolle_admin"

// adminCodeHeader carries the private link's code.
const adminCodeHeader = "X-Barcarolle-Code"

// adminSentHeader is when the page sent a change (Unix milliseconds). Android freezes the game a minute or so after
// the player switches to the browser. A change sent then would wait and be made when the game wakes up, long after
// the page gave up on it and the player tried again. The page gives up after 15 seconds, so adminMaxAge is shorter.
const adminSentHeader = "X-Barcarolle-Sent"

const adminMaxAge = 10 * time.Second

func sentJustNow(r *http.Request) bool {
	ms, err := strconv.ParseInt(r.Header.Get(adminSentHeader), 10, 64)
	return err == nil && time.Since(time.UnixMilli(ms)).Abs() <= adminMaxAge // the same phone's clock
}

func tooLate(w http.ResponseWriter) {
	http.Error(w, "admin: this change waited too long and was not made", http.StatusRequestTimeout)
}

// AdminLinkHash is what the app keeps of a private link's code. Case, dashes and look-alike letters don't matter,
// so a code can be typed by hand.
func AdminLinkHash(code string) string {
	code = strings.NewReplacer("-", "", " ", "", "o", "0", "i", "1", "l", "1").Replace(strings.ToLower(code))
	h := sha256.Sum256([]byte("barcarolle admin link " + code))
	return hex.EncodeToString(h[:])
}

// ValidAdminLinkHash reports whether h can be a hash from AdminLinkHash.
func ValidAdminLinkHash(h string) bool {
	b, err := hex.DecodeString(h)
	return err == nil && len(b) == sha256.Size
}

// adminKeyGuard refuses requests without the admin key or the private link's code (see the package comment);
// key "" lets all through.
func adminKeyGuard(key, linkHash string, h http.Handler) http.Handler {
	if key == "" {
		return h
	}
	same := func(v string) bool { return subtle.ConstantTimeCompare([]byte(v), []byte(key)) == 1 }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ValidAdminLinkHash(linkHash) {
			code := r.Header.Get(adminCodeHeader)
			if code != "" && subtle.ConstantTimeCompare([]byte(AdminLinkHash(code)), []byte(strings.ToLower(linkHash))) == 1 {
				if r.Method != http.MethodGet && !sentJustNow(r) {
					tooLate(w)
					return
				}
				h.ServeHTTP(w, r)
				return
			}
			if r.Method == http.MethodGet && r.URL.Path == "/admin/" && r.URL.RawQuery == "" { // the page, no data in it
				h.ServeHTTP(w, r)
				return
			}
		}
		if q := r.URL.Query(); q.Has("key") {
			if !same(q.Get("key")) {
				http.Error(w, "admin: wrong key", http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: key, Path: "/admin/", HttpOnly: true,
				SameSite: http.SameSiteStrictMode})
			q.Del("key")
			u := *r.URL
			u.RawQuery = q.Encode()
			http.Redirect(w, r, u.String(), http.StatusSeeOther) // the key out of the address bar and history
			return
		}
		if c, err := r.Cookie(adminCookie); err != nil || !same(c.Value) {
			http.Error(w, "admin: this page needs its key. Open it from a PC with: barcarolle admin", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// adminGuard refuses requests whose Host isn't a loopback name.
func adminGuard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if hh, _, err := net.SplitHostPort(host); err == nil {
			host = hh
		}
		host = strings.Trim(host, "[]")
		if ip := net.ParseIP(host); !(host == "localhost" || (ip != nil && ip.IsLoopback())) {
			http.Error(w, "admin: loopback hosts only", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Server) adminReply(w http.ResponseWriter, r *http.Request, fn func(r *http.Request) (any, error)) {
	var body []byte
	if r.Method == http.MethodPost {
		body, _ = io.ReadAll(io.LimitReader(r.Body, 64<<20))
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Header.Get(adminCodeHeader) != "" && !sentJustNow(r) { // frozen while the body arrived
			tooLate(w)
			return
		}
	}
	v, err := fn(r)
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodPost {
		s.LogAdmin(r.URL.Path, body, v, err)
	}
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		log.Printf("admin %s %s: %v", r.Method, r.URL.Path, err)
		return
	}
	if r.Method == http.MethodPost {
		log.Printf("admin %s: %v", r.URL.Path, v)
	}
	json.NewEncoder(w).Encode(v)
}

// LogAdmin writes an admin action (a POST to the admin API, or -dev-grant as /admin/api/testpack)
// to the request log, so replays (internal/replay) can repeat it in its place among the game's calls.
func (s *Server) LogAdmin(path string, body []byte, v any, err error) {
	now := s.cfg.Now()
	rec := &logRecord{
		TS: now.Format("2006-01-02T15:04:05.000"), Client: "admin", Method: http.MethodPost, Path: path,
		Headers: map[string]string{"Content-Type": "application/json"}, BodyLen: len(body), Body: string(body),
		Handler: "admin",
		Response: responseLog{Status: http.StatusOK, Data: v,
			Headers: map[string]string{"X-Server-Time": strconv.FormatInt(now.Unix(), 10)}},
	}
	if err != nil {
		rec.Response.Status, rec.Response.Data, rec.Note = http.StatusBadRequest, nil, err.Error()
	}
	s.writeLog(rec)
}

// adminRequest is every POST body (fields unused by an endpoint are ignored).
type adminRequest struct {
	Owner    int    `json:"owner"`
	Kind     any    `json:"kind"` // a reward kind (number) or a calendar kind (string)
	ID       int    `json:"id"`
	Amount   int    `json:"amount"`
	What     string `json:"what"`
	Password string `json:"password"`
}

func readAdmin(r *http.Request) (adminRequest, error) {
	var a adminRequest
	err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<16)).Decode(&a)
	return a, err
}

// adminUser decodes the body and finds its account (before any store.Update: ByOwner locks).
func (s *Server) adminUser(r *http.Request) (adminRequest, *store.User, error) {
	a, err := readAdmin(r)
	if err != nil {
		return a, nil, err
	}
	u := s.store.ByOwner(a.Owner)
	if u == nil {
		return a, nil, fmt.Errorf("no account %d", a.Owner)
	}
	return a, u, nil
}

type adminPlayer struct {
	Owner     int    `json:"owner"`
	DisplayID int    `json:"displayId"`
	Name      string `json:"name"`
	Rank      int    `json:"rank"`
	Stones    int    `json:"stones"`
	Money     int    `json:"money"`
	Units     int    `json:"units"`
	Created   string `json:"created"`
	Note      string `json:"note,omitempty"` // owner reset, transfer code
}

func (s *Server) adminPlayers(*http.Request) (any, error) {
	var out []adminPlayer
	for _, u := range s.store.Users() {
		var p adminPlayer
		s.store.View(func() { // read under the lock: handlers change these records
			o := u.First("OwnerUserData")
			p = adminPlayer{Owner: u.OwnerUniqueID, DisplayID: num(o["userSearchId"]), Name: fmt.Sprint(o["userName"]),
				Rank: num(o["userLevelId"]), Stones: num(o["freePaymentStoneCount"]), Money: num(o["gameMoneyCount"]),
				Units: len(u.Records["UnitUserData"]), Created: time.Unix(u.CreatedAt, 0).In(jst).Format("2006-01-02 15:04")}
		})
		out = append(out, p)
	}
	return out, nil
}

// catalogKind is one reward kind the page offers, with its master rows (id, name).
type catalogKind struct {
	Kind  int           `json:"kind"`
	Name  string        `json:"name"`
	NoID  bool          `json:"noId,omitempty"` // stones, money: amount only
	Items []catalogItem `json:"items,omitempty"`
}

type catalogItem struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

func (s *Server) adminCatalog(*http.Request) (any, error) {
	list := func(table, idField string, name func(row) string) []catalogItem {
		var items []catalogItem
		for _, r := range s.rows(table) {
			items = append(items, catalogItem{num(r[idField]), name(r)})
		}
		sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
		return items
	}
	field := func(f string) func(row) string { return func(r row) string { return fmt.Sprint(r[f]) } }
	unitName := func(r row) string { return fmt.Sprintf("%v%v", r["crownName"], r["name"]) }
	shops := map[int]string{} // gacha point id -> its point shop's name (gen_gacha.py links them)
	for _, g := range s.rows("Gacha") {
		if id := num(g["gachaPointId"]); id != 0 && shops[id] == "" {
			shops[id] = fmt.Sprint(g["name"])
		}
	}
	return []catalogKind{
		{Kind: rewardFreePaymentStone, Name: "Free stones (無償石)", NoID: true},
		{Kind: rewardGameMoney, Name: "Gold (ゴールド)", NoID: true},
		{Kind: rewardExchangeItem, Name: "Exchange items, event currencies", Items: list("ExchangeItem", "exchangeItemId", field("name"))},
		{Kind: rewardBoostItem, Name: "Boost items (spheres)", Items: list("BoostItem", "boostItemId", field("name"))},
		{Kind: rewardRune, Name: "Runes", Items: list("Rune", "runeId", field("name"))},
		{Kind: rewardApPotion, Name: "AP potions", Items: list("ApPotion", "apPotionId", field("name"))},
		{Kind: rewardGachaTicket, Name: "Gacha tickets", Items: list("GachaTicket", "gachaTicketId", field("name"))},
		{Kind: rewardGachaPoint, Name: "Gacha points", Items: list("GachaPoint", "gachaPointId", func(r row) string {
			if n := shops[num(r["gachaPointId"])]; n != "" {
				return n
			}
			return fmt.Sprintf("gacha point %d", num(r["gachaPointId"]))
		})},
		{Kind: rewardUnit, Name: "Units (a copy you have becomes personal cores)", Items: list("Unit", "unitId", unitName)},
		{Kind: rewardUnitPersonalCore, Name: "Personal cores", Items: list("Unit", "unitId", unitName)},
		{Kind: rewardEquipment, Name: "Equipment", Items: list("Equipment", "equipmentId", field("name"))},
		{Kind: rewardItemPack, Name: "Item packs", Items: list("ItemPack", "itemPackId", field("name"))},
		{Kind: rewardAlias, Name: "Titles", Items: list("Alias", "aliasId", field("name"))},
		{Kind: rewardEventUserIcon, Name: "Event icons", Items: list("EventUserIcon", "iconId", field("name"))},
		{Kind: rewardMyPageBackground, Name: "Home backgrounds", Items: list("MyPageBackground", "myPageBackgroundId", field("name"))},
	}, nil
}

func (s *Server) adminGrant(r *http.Request) (any, error) {
	a, u, err := s.adminUser(r)
	if err != nil {
		return nil, err
	}
	kind, ok := a.Kind.(float64)
	if !ok || a.Amount < 1 || a.Amount > 10_000_000 {
		return nil, errors.New("need a reward kind and an amount from 1 to 10,000,000")
	}
	var msg string
	err = s.store.Update(func() error {
		var err error
		msg, err = s.grant(u, int(kind), a.ID, a.Amount, s.cfg.Now().Unix())
		return err
	})
	return fmt.Sprintf("owner %d: gave %s", u.OwnerUniqueID, msg), err
}

func (s *Server) adminTestPack(r *http.Request) (any, error) {
	a, err := readAdmin(r)
	if err != nil {
		return nil, err
	}
	return s.DevGrant(a.Owner)
}

func (s *Server) adminUnlock(r *http.Request) (any, error) {
	a, u, err := s.adminUser(r)
	if err != nil {
		return nil, err
	}
	now := s.cfg.Now().Unix()
	n := 0
	err = s.store.Update(func() error {
		switch a.What {
		case "story": // first-clear rewards are not paid
			for _, ep := range s.rows("MainQuestEpisode") {
				if setQuestProgress(u, num(ep["mainQuestEpisodeId"]), mainQuestEpisodeCleared) {
					n++
				}
			}
		case "memories": // what MemoriesEventScenarioOpen does, for every event, free
			for _, st := range s.rows("RaidEventStory") {
				if num(st["raidEventPartKind"]) != raidEventPartKindAdventure {
					continue
				}
				sid := num(st["raidEventStoryId"])
				if r := find(u, "RaidEventStoryProgressUserData", "raidEventStoryId", sid); r != nil {
					if num(r["clearCount"]) < 1 {
						r["clearCount"] = 1
						n++
					}
				} else {
					u.Add("RaidEventStoryProgressUserData", store.Record{
						"raidEventStoryProgressUniqueId": u.NewID("RaidEventStoryProgressUserData"),
						"ownerUniqueId":                  u.OwnerUniqueID, "raidEventStoryId": sid, "clearCount": 1})
					n++
				}
			}
		case "units":
			for _, ur := range s.rows("Unit") {
				if id := num(ur["unitId"]); find(u, "UnitUserData", "unitId", id) == nil {
					s.giveUnit(u, id, now)
					n++
				}
			}
		case "profile":
			for _, k := range []struct {
				kind         int
				table, field string
			}{{rewardAlias, "Alias", "aliasId"}, {rewardEventUserIcon, "EventUserIcon", "iconId"},
				{rewardMyPageBackground, "MyPageBackground", "myPageBackgroundId"}} {
				for _, row := range s.rows(k.table) {
					if _, err := s.grant(u, k.kind, num(row[k.field]), 1, now); err != nil {
						return err
					}
					n++
				}
			}
		default:
			return fmt.Errorf("unlock %q: want story, memories, units or profile", a.What)
		}
		return nil
	})
	return fmt.Sprintf("owner %d: unlocked %s (%d new)", u.OwnerUniqueID, a.What, n), err
}

func (s *Server) adminReset(r *http.Request) (any, error) {
	_, u, err := s.adminUser(r)
	if err != nil {
		return nil, err
	}
	now := s.cfg.Now().Unix()
	err = s.store.Update(func() error {
		u.Records, u.NextID = map[string][]store.Record{}, map[string]int{}
		u.CreatedAt = now
		s.seedStarter(u, now)
		return nil
	})
	return fmt.Sprintf("owner %d reset to a starter account (restart the app)", u.OwnerUniqueID), err
}

func (s *Server) adminDelete(r *http.Request) (any, error) {
	a, err := readAdmin(r)
	if err != nil {
		return nil, err
	}
	ok, err := s.store.Delete(a.Owner)
	if err == nil && !ok {
		err = fmt.Errorf("no account %d", a.Owner)
	}
	return fmt.Sprintf("owner %d deleted", a.Owner), err
}

// adminEvent is one dated event of the 2022–23 timeline.
type adminEvent struct {
	Kind       string `json:"kind"` // raid, ranking
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Start      string `json:"start"` // original dates (JST)
	End        string `json:"end"`
	Open       bool   `json:"open"` // on now (after rotation and calendar)
	start, end int64
}

func (s *Server) timelineEvents() ([]adminEvent, error) {
	now := s.cfg.Now().Unix()
	date := func(t int64) string { return time.Unix(t, 0).In(jst).Format("2006-01-02 (Mon) 15:04") }
	openNow := func(table, idField string) map[int]bool {
		on := map[int]bool{}
		for _, r := range s.rows(table) {
			if int64(num(r["openStartTime"])) <= now && now < int64(num(r["openEndTime"])) {
				on[num(r[idField])] = true
			}
		}
		return on
	}
	var out []adminEvent
	// Raids: no name in the master data; their box gacha currency says which one it is.
	currency := map[int]string{}
	for _, r := range s.rows("ExchangeItem") {
		currency[num(r["exchangeItemId"])] = fmt.Sprint(r["name"])
	}
	boxPrice := map[int]int{}
	for _, r := range s.rows("BoxGacha") {
		boxPrice[num(r["boxGachaId"])] = num(r["priceId"])
	}
	raids, err := s.master.BaseRows("RaidEvent")
	if err != nil {
		return nil, err
	}
	on := openNow("RaidEvent", "raidEventId")
	for _, r := range raids {
		id, st, en := num(r["raidEventId"]), int64(num(r["openStartTime"])), int64(num(r["openEndTime"]))
		name := fmt.Sprintf("Raid %d: %s", id, currency[boxPrice[num(r["boxGachaId"])]])
		if o := num(r["reopenOriginRaidEventId"]); o != 0 {
			name += fmt.Sprintf(" (rerun of raid %d)", o)
		}
		out = append(out, adminEvent{Kind: "raid", ID: id, Name: name, Start: date(st), End: date(en), Open: on[id], start: st, end: en})
	}
	// Ranking events: all called ランキングイベント; the 1st-place title names the boss and volume.
	alias := map[int]string{}
	for _, r := range s.rows("Alias") {
		alias[num(r["aliasId"])] = strings.TrimSuffix(fmt.Sprint(r["name"]), " 第1位")
	}
	first := map[int]int{} // ranks group -> order reward group of 1st place
	for _, r := range s.rows("RankingEventRanks") {
		if num(r["topOrderNumber"]) == 1 {
			first[num(r["ranksGroupId"])] = num(r["orderRewardGroupId"])
		}
	}
	title := map[int]string{} // order reward group -> title name
	for _, r := range s.rows("RankingEventOrderReward") {
		if num(r["rewardKind"]) == rewardAlias {
			title[num(r["orderRewardGroupId"])] = alias[num(r["rewardId"])]
		}
	}
	ranking, err := s.master.BaseRows("RankingEvent")
	if err != nil {
		return nil, err
	}
	on = openNow("RankingEvent", "eventId")
	for _, r := range ranking {
		id, st, en := num(r["eventId"]), int64(num(r["openStartTime"])), int64(num(r["openEndTime"]))
		name := fmt.Sprintf("Ranking %d: %s", id, title[first[num(r["ranksGroupId"])]])
		out = append(out, adminEvent{Kind: "ranking", ID: id, Name: name, Start: date(st), End: date(en), Open: on[id], start: st, end: en})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].start < out[j].start })
	return out, nil
}

func (s *Server) adminEvents(*http.Request) (any, error) {
	ev, err := s.timelineEvents()
	if err != nil {
		return nil, err
	}
	cal := s.master.Calendar()
	return map[string]any{"events": ev, "calendar": cal, "shiftWeeks": cal.Shift / (7 * 86400)}, nil
}

func (s *Server) adminCalendar(r *http.Request) (any, error) {
	a, err := readAdmin(r)
	if err != nil {
		return nil, err
	}
	cal := s.master.Calendar()
	cal.Revision++
	switch kind, _ := a.Kind.(string); kind {
	case "rotation":
		cal.Shift, cal.Label = 0, ""
	case "raid", "ranking":
		ev, err := s.timelineEvents()
		if err != nil {
			return nil, err
		}
		var hit *adminEvent
		for i := range ev {
			if ev[i].Kind == kind && ev[i].ID == a.ID {
				hit = &ev[i]
			}
		}
		if hit == nil {
			return nil, fmt.Errorf("no %s event %d", kind, a.ID)
		}
		cal.Shift = master.ShiftFor(hit.start, hit.end, s.cfg.Now().Unix())
		cal.Label = hit.Name
	default:
		return nil, errors.New(`kind must be "raid", "ranking" or "rotation"`)
	}
	if err := s.saveCalendar(cal); err != nil {
		return nil, err
	}
	s.master.SetCalendar(cal)
	s.rotateEvents(nil)
	if cal.Label == "" {
		return "calendar back to the plain rotation", nil
	}
	return fmt.Sprintf("calendar moved %d weeks: %s is on (the client sees it after a scene change or a restart)",
		cal.Shift/(7*86400), cal.Label), nil
}

// LoadCalendar reads the saved calendar (a missing file is the plain rotation).
func LoadCalendar(path string) (master.Calendar, error) {
	var c master.Calendar
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) || path == "" {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(b, &c)
}

func (s *Server) saveCalendar(c master.Calendar) error {
	if s.cfg.CalendarPath == "" {
		return nil
	}
	b, _ := json.MarshalIndent(c, "", " ")
	if err := os.MkdirAll(filepath.Dir(s.cfg.CalendarPath), 0o755); err != nil {
		return err
	}
	tmp := s.cfg.CalendarPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.cfg.CalendarPath)
}

// accountExport is the export file: one account's records, without its login credentials.
type accountExport struct {
	Format        string                    `json:"format"`
	Version       int                       `json:"version"`
	ExportedAt    string                    `json:"exportedAt"`
	OwnerUniqueID int                       `json:"ownerUniqueId"`
	CreatedAt     int64                     `json:"createdAt"`
	Records       map[string][]store.Record `json:"records"`
	NextID        map[string]int            `json:"nextId"`
}

const accountExportFormat = "barcarolle-rev account"

func (s *Server) adminExport(w http.ResponseWriter, r *http.Request) {
	var owner int
	fmt.Sscan(r.URL.Query().Get("owner"), &owner)
	u := s.store.ByOwner(owner)
	if u == nil {
		http.Error(w, fmt.Sprintf("no account %d", owner), http.StatusNotFound)
		return
	}
	now := s.cfg.Now().In(jst)
	var b []byte
	var err error
	s.store.View(func() {
		b, err = json.MarshalIndent(accountExport{Format: accountExportFormat, Version: 1, ExportedAt: now.Format(time.RFC3339),
			OwnerUniqueID: u.OwnerUniqueID, CreatedAt: u.CreatedAt, Records: u.Records, NextID: u.NextID}, "", " ")
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="barcarolle-account-%d-%s.json"`, owner, now.Format("20060102-1504")))
	w.Write(b)
	log.Printf("admin export: owner %d, %d bytes", owner, len(b))
}

func (s *Server) adminImport(r *http.Request) (any, error) {
	var a struct {
		Owner int           `json:"owner"`
		Data  accountExport `json:"data"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 32<<20)).Decode(&a); err != nil {
		return nil, err
	}
	d := a.Data
	if d.Format != accountExportFormat || d.Version != 1 {
		return nil, fmt.Errorf("not an account export (format %q, version %d)", d.Format, d.Version)
	}
	if len(d.Records["OwnerUserData"]) != 1 {
		return nil, errors.New("export has no OwnerUserData record")
	}
	u := s.store.ByOwner(a.Owner)
	if u == nil {
		return nil, fmt.Errorf("no account %d", a.Owner)
	}
	old := float64(d.OwnerUniqueID)
	n := 0
	err := s.store.Update(func() error {
		var searchID any
		if o := u.First("OwnerUserData"); o != nil {
			searchID = o["userSearchId"]
		}
		for _, rows := range d.Records {
			for _, row := range rows {
				n++
				for k, v := range row {
					if f, ok := v.(float64); ok && f == old && (k == "ownerUniqueId" || strings.HasSuffix(k, "OwnerUniqueId")) {
						row[k] = u.OwnerUniqueID
					}
				}
			}
		}
		delete(d.Records, transferClass) // a code belongs to the account it was issued on
		if searchID != nil {
			d.Records["OwnerUserData"][0]["userSearchId"] = searchID
		}
		if d.NextID == nil {
			d.NextID = map[string]int{}
		}
		u.Records, u.NextID = d.Records, d.NextID
		if d.CreatedAt != 0 {
			u.CreatedAt = d.CreatedAt
		}
		return nil
	})
	return fmt.Sprintf("owner %d: imported %d records exported from owner %d on %s (restart the app)",
		u.OwnerUniqueID, n, d.OwnerUniqueID, d.ExportedAt), err
}

func (s *Server) adminTransferCode(r *http.Request) (any, error) {
	a, u, err := s.adminUser(r)
	if err != nil {
		return nil, err
	}
	code, err := s.issueTransferCode(u, a.Password)
	if err != nil {
		return nil, err
	}
	return map[string]any{"owner": u.OwnerUniqueID, "code": code,
		"message": fmt.Sprintf("owner %d: transfer code %s (enter it with the password on the new device's title screen)", u.OwnerUniqueID, code)}, nil
}
