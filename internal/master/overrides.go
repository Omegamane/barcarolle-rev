package master

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"strings"

	"barcarolle-rev/internal/gamedata"
	"barcarolle-rev/internal/msgpack"
)

// Override rewrites a table's rows: fn edits each row in place (fields by name). The records are
// re-encoded and versionCode is bumped by one, so a client that already cached the original
// table downloads it again (the client re-downloads when PublicMasterData.versionCode differs
// from its cache metadata).
func (s *Set) Override(name string, fn func(row map[string]any)) error {
	t := s.Get(name)
	if t == nil {
		return fmt.Errorf("override: table %s not loaded", name)
	}
	return t.override(fn)
}

func (t *Table) override(fn func(row map[string]any)) error {
	recs, err := t.Decode()
	if err != nil {
		return err
	}
	h := headerOf(recs)
	for i := 1; i < len(recs); i++ {
		row, _ := recs[i].([]any)
		m := make(map[string]any, len(h))
		for j, f := range h {
			if j < len(row) {
				m[f] = row[j]
			}
		}
		fn(m)
		for j, f := range h {
			if j < len(row) {
				row[j] = m[f]
			}
		}
	}
	b, err := msgpack.Marshal(recs)
	if err != nil {
		return err
	}
	t.Records = msgpack.Raw(b)
	t.VersionCode++
	return nil
}

// enemyModelStandIns: Enemy.enemyResourceId never cached -> the nearest model we have, with the same
// animations and at least as many skills.
var enemyModelStandIns = map[int64]int64{
	4:    1,    // walker, light -> fire
	5:    3,    // walker, dark -> ice
	265:  261,  // larva, dark -> fire
	5015: 5011, // Blind Worm -> Inferno Worm
	5031: 5034, // Flame Horn -> Flash Spine
	5035: 5032, // Dark Tactile -> Cold Claw
	5073: 5075, // Gryphius Bleue -> Gryphius Noct
	5111: 5032, // Combat Rhino -> Cold Claw (same skill sounds as Dark Tactile)
	9001: 9002, // diamond gimmick, fire -> wind
}

// ApplyOverrides adapts the cached master data (Feb–Mar 2023, made for v1.23.0; originally served to the v1.0.5
// client) to the client the server targets. Returns one line per change, for the log.
func (s *Set) ApplyOverrides() ([]string, error) {
	var notes []string
	// GamePublishing: every row says appVersionCode 1230000 (v1.23.0), updateForced. The client
	// (GamePublishingMasterDataMap.findNewerApplicationPublished 0x10F17F8) takes a row for its
	// platform (or 0) with appVersionCode > its own and openStartTime passed, and then opens
	// ExternalLink kind AppStore (the DMM store page) instead of the home screen.
	if s.Get("GamePublishing") != nil {
		if err := s.Override("GamePublishing", func(r map[string]any) {
			r["appVersionCode"] = int64(0)
			r["updateForced"] = false
		}); err != nil {
			return notes, err
		}
		notes = append(notes, "GamePublishing: appVersionCode 0, updateForced false (no forced update)")
	}
	// The device cache this data comes from holds three tables twice: m!40 = m!41, m!42 = m!43 and
	// m!211 = m!212 (byte-identical). So Mission, Gacha and PremiumTarget were never saved, and
	// their files hold MyPageBanner, GachaTable and Premium rows. Serve them empty (header only)
	// rather than as mislabeled rows; the real content has to be rebuilt (Phase 5).
	for _, e := range []struct{ name, key string }{
		{"Mission", "missionId"}, {"Gacha", "gachaId"}, {"PremiumTarget", "targetId"},
	} {
		t := s.Get(e.name)
		if t == nil {
			continue
		}
		if f, err := t.Fields(); err == nil && len(f) > 0 && f[0] == e.key {
			continue // real data (a better cache copy was found)
		}
		if src, ok := map[string][]byte{"Gacha": gamedata.Gacha, "Mission": gamedata.Mission}[e.name]; ok {
			n, err := s.ReplaceJSON(e.name, src)
			if err != nil {
				return notes, fmt.Errorf("rebuilt %s: %w", e.name, err)
			}
			notes = append(notes, fmt.Sprintf("%s: %d rebuilt rows (tools/gen_%s.py)", e.name, n,
				map[string]string{"Gacha": "gacha", "Mission": "missions"}[e.name]))
			continue
		}
		if err := s.Empty(e.name, e.key); err != nil {
			return notes, err
		}
		notes = append(notes, e.name+": served empty (device cache holds another table's rows)")
	}
	// ShopGoods: the 172 stone-shop goods priced in ChargedPaymentStone (6, paid stones: real money,
	// which this server never sells) cost the same amount of PaymentStone (1, free stones) instead,
	// so they can be bought (the user's choice, 2026-12-06). PaymentItem gem packs stay ended.
	if s.Get("ShopGoods") != nil {
		n := 0
		if err := s.Override("ShopGoods", func(r map[string]any) {
			if k, _ := toInt64(r["priceKind"]); k == priceKindChargedStone {
				r["priceKind"] = int64(priceKindStone)
				n++
			}
		}); err != nil {
			return notes, err
		}
		notes = append(notes, fmt.Sprintf("ShopGoods: %d paid-stone goods priced in free stones", n))
	}
	// Pictures the device cache never held, shown as blank boxes at every new player's home screen: two of the
	// four permanent announcement popups (info_gachaimage_gch0006 and gch0084) and the top home banner
	// (banner_image0006). Switch those rows off; the gachas they point to stay on the gacha screen.
	if s.Get("InformationVisual") != nil {
		if err := s.Override("InformationVisual", func(r map[string]any) {
			if id, _ := toInt64(r["informationVisualId"]); id == 1 || id == 67 {
				r["openEnabled"] = false
			}
		}); err != nil {
			return notes, err
		}
		notes = append(notes, "InformationVisual: 1 and 67 off (pictures never cached)")
	}
	if s.Get("MyPageBanner") != nil {
		if err := s.Override("MyPageBanner", func(r map[string]any) {
			if id, _ := toInt64(r["myPageBannerId"]); id == 6 {
				r["openEndTime"] = r["openStartTime"] // 1997: ended, and outside the rotated timeline
			}
		}); err != nil {
			return notes, err
		}
		notes = append(notes, "MyPageBanner: 6 ended (picture never cached)")
	}
	// Enemy: nine enemy models were never cached, and a battle that needs one stops with the error
	// popup X2-2<resource id> (light and dark SP quests, two boss quests, two raids, ranking events).
	// They are colour variants; use the nearest one we have. Names, elements and values stay.
	if s.Get("Enemy") != nil {
		if err := s.Override("Enemy", func(r map[string]any) {
			id, _ := toInt64(r["enemyResourceId"])
			if to, ok := enemyModelStandIns[id]; ok {
				r["enemyResourceId"] = to
			}
		}); err != nil {
			return notes, err
		}
		notes = append(notes, fmt.Sprintf("Enemy: stand-ins for %d models never cached", len(enemyModelStandIns)))
	}
	// Wave: battle background 3006 (the summer raid's beach) was never cached: the lakeside instead.
	if s.Get("Wave") != nil {
		if err := s.Override("Wave", func(r map[string]any) {
			if id, _ := toInt64(r["waveBackgroundId"]); id == 3006 {
				r["waveBackgroundId"] = int64(8)
			}
		}); err != nil {
			return notes, err
		}
		notes = append(notes, "Wave: background 3006 -> 8 (never cached)")
	}
	// TowerQuestSchedule: the tower rotated weekly through its five elements (Monday 05:00 JST) and
	// the last row ended 2023-08-07, so no tower would ever open. Continue the rotation.
	if s.Get("TowerQuestSchedule") != nil {
		n, err := s.extendTowerSchedule(towerScheduleUntil)
		if err != nil {
			return notes, err
		}
		notes = append(notes, fmt.Sprintf("TowerQuestSchedule: %d weekly rows added (rotation continued to 2040)", n))
	}
	return notes, nil
}

const (
	priceKindStone        = 1 // PriceKind PaymentStone (free stones)
	priceKindChargedStone = 6 // PriceKind ChargedPaymentStone (paid stones)

	towerScheduleUntil = 2208956400 // 2040-01-01 00:00 JST
	towerScheduleWeek  = 7 * 24 * 3600
	// towerScheduleRevision raises the table's versionCode; bump it whenever the generated rows change
	// (the client only downloads a table whose versionCode went up).
	towerScheduleRevision = 1
)

// extendTowerSchedule appends week-long schedules after the last one until the given time, cycling
// towerQuestId 1..5 on from the last row and keeping its goodsGroupId (the tower shop).
func (s *Set) extendTowerSchedule(until int64) (int, error) {
	t := s.Get("TowerQuestSchedule")
	recs, err := t.Decode()
	if err != nil {
		return 0, err
	}
	h := headerOf(recs)
	col := map[string]int{}
	for i, f := range h {
		col[f] = i
	}
	for _, f := range []string{"towerQuestScheduleId", "towerQuestId", "openStartTime", "openEndTime", "goodsGroupId"} {
		if _, ok := col[f]; !ok {
			return 0, fmt.Errorf("TowerQuestSchedule: no field %s", f)
		}
	}
	num := func(v any) int64 {
		switch x := v.(type) {
		case float64:
			return int64(x)
		case float32:
			return int64(x)
		}
		n, _ := msgpack.Int(v)
		return n
	}
	var last []any
	towers := int64(0)
	for _, r := range recs[1:] {
		row, _ := r.([]any)
		if last == nil || num(row[col["openEndTime"]]) > num(last[col["openEndTime"]]) {
			last = row
		}
		towers = max(towers, num(row[col["towerQuestId"]]))
	}
	if last == nil || towers == 0 {
		return 0, fmt.Errorf("TowerQuestSchedule: no rows")
	}
	id, tower := num(last[col["towerQuestScheduleId"]]), num(last[col["towerQuestId"]])
	start := num(last[col["openEndTime"]]) + 1
	added := 0
	for ; start < until; start += towerScheduleWeek {
		id++
		tower = tower%towers + 1
		row := make([]any, len(h))
		copy(row, last)
		row[col["towerQuestScheduleId"]] = id
		row[col["towerQuestId"]] = tower
		row[col["openStartTime"]] = float64(start)
		row[col["openEndTime"]] = float64(start + towerScheduleWeek - 1)
		recs = append(recs, row)
		added++
	}
	b, err := msgpack.Marshal(recs)
	if err != nil {
		return 0, err
	}
	t.Records, t.Rows = msgpack.Raw(b), len(recs)-1
	t.VersionCode += 100 + towerScheduleRevision
	return added, nil
}

// Empty replaces a table with a header-only records array and bumps its versionCode.
func (s *Set) Empty(name string, header ...string) error {
	t := s.Get(name)
	if t == nil {
		return fmt.Errorf("empty: table %s not loaded", name)
	}
	h := make([]any, len(header))
	for i, f := range header {
		h[i] = f
	}
	b, err := msgpack.Marshal([]any{h})
	if err != nil {
		return err
	}
	t.Records, t.Rows = msgpack.Raw(b), 0
	t.VersionCode++
	return nil
}

// ReplaceJSON replaces a table with {"header": [...], "rows": [[...]]} (numbers with a '.' or
// exponent become float64, e.g. UnixTime fields; the rest int64) and bumps its versionCode.
// It returns the number of rows.
func (s *Set) ReplaceJSON(name string, raw []byte) (int, error) {
	t := s.Get(name)
	if t == nil {
		return 0, fmt.Errorf("replace: table %s not loaded", name)
	}
	var in struct {
		Revision int      `json:"revision"`
		Header   []string `json:"header"`
		Rows     [][]any  `json:"rows"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&in); err != nil {
		return 0, err
	}
	recs := make([]any, 0, len(in.Rows)+1)
	h := make([]any, len(in.Header))
	for i, f := range in.Header {
		h[i] = f
	}
	recs = append(recs, h)
	for i, row := range in.Rows {
		if len(row) != len(in.Header) {
			return 0, fmt.Errorf("row %d: %d fields, header has %d", i, len(row), len(in.Header))
		}
		out := make([]any, len(row))
		for j, v := range row {
			if n, ok := v.(json.Number); ok {
				if strings.ContainsAny(string(n), ".eE") {
					f, err := n.Float64()
					if err != nil {
						return 0, err
					}
					out[j] = f
				} else {
					k, err := n.Int64()
					if err != nil {
						return 0, err
					}
					out[j] = k
				}
			} else {
				out[j] = v
			}
		}
		recs = append(recs, out)
	}
	b, err := msgpack.Marshal(recs)
	if err != nil {
		return 0, err
	}
	t.Records, t.Rows = msgpack.Raw(b), len(in.Rows)
	// The client downloads a table only when its applied versionCode is LOWER than the server's
	// (PublicMasterDataMap.collectNotAppliedMasterData 0xf58bc8: applied >= server skips), so the
	// version must only go up. A file with "revision" (minutes since 1970, written by the generator
	// when the rows change) uses it. Older files fall back to +2 plus a checksum of the JSON (+1 is
	// what Empty gave); that is what clients cached for them, but it can go down, so a file that
	// changes must carry a revision (gen_missions.py does).
	if in.Revision > 0 {
		t.VersionCode += 2 + in.Revision
	} else {
		t.VersionCode += 2 + int(crc32.ChecksumIEEE(raw)%1_000_000)
	}
	return len(in.Rows), nil
}
