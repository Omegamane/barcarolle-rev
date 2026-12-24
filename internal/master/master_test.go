package master

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"barcarolle-rev/internal/gamedata"
	"barcarolle-rev/internal/msgpack"
)

// Checks the raw cache against data/master/*.json (tools/decrypt_master.py output).
func TestLoadMatchesDecryptedJSON(t *testing.T) {
	dir := filepath.Join("..", "..", "raw", "w.dgs.rel.mas")
	if _, err := os.Stat(dir); err != nil {
		t.Skip("raw/w.dgs.rel.mas not present")
	}
	types, err := LoadTypes(gamedata.MasterTypes)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Load(dir, types)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d tables, skipped %d (unknown to v1.0.5): %v", len(s.Tables), len(s.Skipped), s.Skipped)
	type docT struct {
		File     string
		Metadata []int
		Fields   []string
		Rows     []json.RawMessage
	}
	docs := map[string]docT{}
	files, _ := filepath.Glob(filepath.Join("..", "..", "data", "master", "*.json"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		var d docT
		if json.Unmarshal(b, &d) == nil && d.File != "" {
			docs[d.File] = d
		}
	}
	for id, tb := range s.Tables {
		doc, ok := docs[fmt.Sprintf("m!%d", id)]
		if !ok {
			t.Errorf("%s: no decrypted JSON", tb.Name)
			continue
		}
		f, _ := tb.Fields()
		if len(doc.Rows) != tb.Rows || len(f) != len(doc.Fields) || doc.Metadata[1] != tb.VersionCode {
			t.Errorf("%s: rows %d/%d fields %d/%d version %d/%d", tb.Name, tb.Rows, len(doc.Rows),
				len(f), len(doc.Fields), tb.VersionCode, doc.Metadata[1])
		}
	}
	if r, ok := s.Records(TypeGameRedirect).([]any); !ok || len(r) != 1 {
		t.Error("GameRedirect must be header only")
	}
	vc := s.VersionCheckResponse()
	datas, _ := vc.Get("datas")
	if len(datas.([]any)) != len(s.Tables)+1 {
		t.Errorf("version check lists %d types", len(datas.([]any)))
	}
	if _, err := msgpack.Marshal(vc); err != nil {
		t.Fatal(err)
	}
}

func TestRotation(t *testing.T) {
	dir := filepath.Join("..", "..", "raw", "w.dgs.rel.mas")
	if _, err := os.Stat(dir); err != nil {
		t.Skip("raw/w.dgs.rel.mas not present")
	}
	types, _ := LoadTypes(gamedata.MasterTypes)
	s, err := Load(dir, types)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyOverrides(); err != nil {
		t.Fatal(err)
	}
	ev := s.Get("RaidEvent")
	v0 := ev.VersionCode
	// Raid event 1 opened 2022-04-07 16:00 JST and ran to 2022-04-21 16:00, its shop to 04-28 12:00.
	// Five periods later (250 weeks) plus a day it is on again.
	now := int64(1649314800 + 5*RotationPeriod + 86400)
	moved, err := s.Rotate(now)
	if err != nil || len(moved) == 0 {
		t.Fatalf("Rotate: %v %v", moved, err)
	}
	rows, _ := s.Get("RaidEvent").RowMaps()
	open := 0
	for _, r := range rows {
		st, _ := toInt64(r["openStartTime"])
		en, _ := toInt64(r["openEndTime"])
		if st <= now && now <= en {
			open++
			if id, _ := toInt64(r["raidEventId"]); id != 1 {
				t.Errorf("open raid event %d, want 1", id)
			}
		}
		if st > now+pastRunLead {
			t.Errorf("raid event %v is at a run more than %d days away: Memories can't list it", r["raidEventId"], pastRunLead/86400)
		}
	}
	if open != 1 {
		t.Errorf("%d raid events open", open)
	}
	if v := s.Get("RaidEvent").VersionCode; v <= v0 {
		t.Errorf("versionCode %d -> %d", v0, v)
	}
	// Same time again: nothing moves. A week later: something does, and the version goes up again.
	if moved, _ := s.Rotate(now); len(moved) != 0 {
		t.Errorf("moved again: %v", moved)
	}
	v1 := s.Get("RaidEvent").VersionCode
	if moved, _ := s.Rotate(now + 21*86400); len(moved) == 0 || s.Get("RaidEvent").VersionCode <= v1 {
		t.Errorf("3 weeks later: moved %v, version %d -> %d", moved, v1, s.Get("RaidEvent").VersionCode)
	}

	// ShopGoods: absolute sale terms move with the timeline. On 2026-12-06 12:00 JST the second
	// エンドエルピス period (2022-10-27 – 2023-03-23) is on again, so its goods (90143–90148) are on sale,
	// and the first period's goods are not.
	now = 1796526000
	s.Rotate(now)
	goods, _ := s.Get("ShopGoods").RowMaps()
	onSale := map[int64]bool{}
	for _, r := range goods {
		id, _ := toInt64(r["shopGoodsId"])
		kind, _ := toInt64(r["buyableTermKind"])
		a, _ := toInt64(r["buyableTermValue1"])
		b, _ := toInt64(r["buyableTermValue2"])
		if kind == shopTermAbsolute && a <= now && now <= b {
			onSale[id] = true
		}
	}
	for id := int64(90143); id <= 90148; id++ {
		if !onSale[id] {
			t.Errorf("period goods %d not on sale", id)
		}
	}
	if onSale[90001] {
		t.Error("first-period goods 90001 on sale with the second period")
	}
}

// TestRotationPastRaids walks a whole period, with and without a calendar shift: ended raids stay at their
// last run (the Memories screen lists original raids with openEndTime < now), every raid still opens on
// time with its stories, a run is published ahead of its start, and versionCodes never go down.
func TestRotationPastRaids(t *testing.T) {
	dir := filepath.Join("..", "..", "raw", "w.dgs.rel.mas")
	if _, err := os.Stat(dir); err != nil {
		t.Skip("raw/w.dgs.rel.mas not present")
	}
	types, _ := LoadTypes(gamedata.MasterTypes)
	for _, cal := range []Calendar{{}, {Shift: 9 * week, Revision: 1}} {
		s, err := Load(dir, types)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.ApplyOverrides(); err != nil {
			t.Fatal(err)
		}
		base, err := s.Get("RaidEvent").RowMaps()
		if err != nil {
			t.Fatal(err)
		}
		s.SetCalendar(cal)
		versions := map[string]int{}
		const step = 6 * 3600
		start := int64(1798088400) // 2026-12-24 14:00 JST
		for now := start; now < start+RotationPeriod; now += step {
			if _, err := s.Rotate(now); err != nil {
				t.Fatal(err)
			}
			for _, n := range []string{"RaidEvent", "RaidEventStory"} {
				if v := s.Get(n).VersionCode; v < versions[n] {
					t.Fatalf("shift %d, at %d: %s versionCode %d -> %d", cal.Shift, now, n, versions[n], v)
				} else {
					versions[n] = v
				}
			}
			rows, _ := s.Get("RaidEvent").RowMaps()
			events := map[int64][2]int64{}
			past := 0
			for i, r := range rows {
				id, _ := toInt64(r["raidEventId"])
				st, _ := toInt64(r["openStartTime"])
				en, _ := toInt64(r["openEndTime"])
				events[id] = [2]int64{st, en}
				if o, _ := toInt64(r["reopenOriginRaidEventId"]); o == 0 && en < now {
					past++
				}
				// Where this raid is in its 50 weeks, from its original dates.
				bs, _ := toInt64(base[i]["openStartTime"])
				be, _ := toInt64(base[i]["openEndTime"])
				pos := (now - cal.Shift - bs) % RotationPeriod
				if running := pos <= be-bs; running != (st <= now && now <= en) {
					t.Fatalf("shift %d, at %d: raid %d running %v, table %d..%d", cal.Shift, now, id, running, st, en)
				}
				if until := RotationPeriod - pos; until <= pastRunLead && st != now+until {
					t.Fatalf("shift %d, at %d: raid %d starts in %d s, table says %d", cal.Shift, now, id, until, st-now)
				}
			}
			if past < 10 {
				t.Fatalf("shift %d, at %d: %d past raids listed, want at least 10 of 13", cal.Shift, now, past)
			}
			stories, _ := s.Get("RaidEventStory").RowMaps()
			for _, r := range stories {
				id, _ := toInt64(r["raidEventId"])
				st, _ := toInt64(r["openStartTime"])
				en, _ := toInt64(r["openEndTime"])
				ev := events[id]
				if open := ev[0] <= now && now <= ev[1]; open && !(st <= now && now <= en) {
					t.Fatalf("shift %d, at %d: raid %d is open, its story %v is not", cal.Shift, now, id, r["raidEventStoryId"])
				}
				if ev[1] < now && en != ev[1] && st < ev[1] {
					t.Fatalf("shift %d, at %d: raid %d is past, story %v is at another run", cal.Shift, now, id, r["raidEventStoryId"])
				}
			}
		}
	}
}

// TestCalendarShift opens an event on demand: on 2026-12-07 (raid 1009 / ranking 21 week next) the
// calendar moves so the Christmas raid (raid event 9, 2022-12-15 12:30 – 12-22 12:00) is on, with its box gacha.
func TestCalendarShift(t *testing.T) {
	dir := filepath.Join("..", "..", "raw", "w.dgs.rel.mas")
	if _, err := os.Stat(dir); err != nil {
		t.Skip("raw/w.dgs.rel.mas not present")
	}
	types, _ := LoadTypes(gamedata.MasterTypes)
	s, err := Load(dir, types)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyOverrides(); err != nil {
		t.Fatal(err)
	}
	now := int64(1796612400) // 2026-12-07 12:00 JST (a Monday)
	s.Rotate(now)
	v0 := s.Get("RaidEvent").VersionCode
	openRaids := func() []int64 {
		rows, _ := s.Get("RaidEvent").RowMaps()
		var ids []int64
		for _, r := range rows {
			st, _ := toInt64(r["openStartTime"])
			en, _ := toInt64(r["openEndTime"])
			if st <= now && now < en {
				id, _ := toInt64(r["raidEventId"])
				ids = append(ids, id)
			}
			if st > now+pastRunLead {
				t.Errorf("raid event %v is at a run more than %d days away", r["raidEventId"], pastRunLead/86400)
			}
		}
		return ids
	}
	if ids := openRaids(); len(ids) != 0 {
		t.Fatalf("raids open before the shift: %v", ids)
	}
	shift := ShiftFor(1671075000, 1671678000, now)
	if shift%week != 0 || shift < 0 || shift >= RotationPeriod {
		t.Fatalf("shift %d", shift)
	}
	s.SetCalendar(Calendar{Shift: shift, Revision: 1, Label: "raid 9"})
	if moved, _ := s.Rotate(now); len(moved) == 0 {
		t.Fatal("nothing moved")
	}
	if ids := openRaids(); len(ids) != 1 || ids[0] != 9 {
		t.Errorf("open raids %v, want [9]", ids)
	}
	if v := s.Get("RaidEvent").VersionCode; v <= v0 {
		t.Errorf("versionCode %d -> %d", v0, v)
	}
	boxes, _ := s.Get("BoxGacha").RowMaps()
	for _, r := range boxes {
		if id, _ := toInt64(r["boxGachaId"]); id == 9 {
			a, _ := toInt64(r["buyableStartTime"])
			b, _ := toInt64(r["buyableEndTime"])
			if !(a <= now && now < b) {
				t.Errorf("box gacha 9 not on sale: %d..%d", a, b)
			}
		}
	}
	// Back to the plain rotation: versions still go up.
	v1 := s.Get("RaidEvent").VersionCode
	s.SetCalendar(Calendar{Revision: 2})
	s.Rotate(now)
	if ids := openRaids(); len(ids) != 0 {
		t.Errorf("raids open after the reset: %v", ids)
	}
	if v := s.Get("RaidEvent").VersionCode; v <= v1 {
		t.Errorf("versionCode after reset %d -> %d", v1, v)
	}
}

// The announcement popups and the home banner whose pictures were never cached (blank boxes on the
// home screen) are switched off; nothing else is.
func TestBlankVisualsHidden(t *testing.T) {
	types, err := LoadTypes(gamedata.MasterTypes)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join("..", "..", "raw", "w.dgs.rel.mas")
	if _, err := os.Stat(dir); err != nil {
		t.Skip("raw/w.dgs.rel.mas not present")
	}
	for _, c := range []struct {
		table, id string
		want      []int64
	}{
		{"InformationVisual", "informationVisualId", []int64{1, 67}},
		{"MyPageBanner", "myPageBannerId", []int64{6}},
	} {
		s, err := Load(dir, types)
		if err != nil {
			t.Fatal(err)
		}
		// showing lists the ids the client shows at now (its isCurrentOpeningData).
		now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC).Unix()
		showing := func() map[int64]bool {
			rows, err := s.Get(c.table).RowMaps()
			if err != nil {
				t.Fatal(err)
			}
			ids := map[int64]bool{}
			for _, r := range rows {
				from, _ := toInt64(r["openStartTime"])
				to, _ := toInt64(r["openEndTime"])
				if on, ok := r["openEnabled"].(bool); from <= now && now <= to && (on || !ok) {
					id, _ := toInt64(r[c.id])
					ids[id] = true
				}
			}
			return ids
		}
		before, version := showing(), s.Get(c.table).VersionCode
		if _, err := s.ApplyOverrides(); err != nil {
			t.Fatal(err)
		}
		after := showing()
		for _, id := range c.want {
			if !before[id] || after[id] {
				t.Errorf("%s %d: shown before %v, after %v", c.table, id, before[id], after[id])
			}
		}
		if len(after) != len(before)-len(c.want) {
			t.Errorf("%s: %d shown, then %d", c.table, len(before), len(after))
		}
		if v := s.Get(c.table).VersionCode; v <= version {
			t.Errorf("%s: versionCode %d -> %d, clients keep the old table", c.table, version, v)
		}
	}
}

// Every enemy a battle can load has a model and every wave a background among the bundles we have:
// a missing model stops the battle with an error popup (X2-2<resource id>).
func TestEnemyModelsPresent(t *testing.T) {
	types, err := LoadTypes(gamedata.MasterTypes)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join("..", "..", "raw", "w.dgs.rel.mas")
	if _, err := os.Stat(dir); err != nil {
		t.Skip("raw/w.dgs.rel.mas not present")
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "notes", "bundle_deps.json"))
	if err != nil {
		t.Fatal(err)
	}
	var bundles map[string]json.RawMessage
	if err := json.Unmarshal(b, &bundles); err != nil {
		t.Fatal(err)
	}
	s, err := Load(dir, types)
	if err != nil {
		t.Fatal(err)
	}
	missing := func(table, field, bundle string) map[int64]bool {
		rows, err := s.Get(table).RowMaps()
		if err != nil {
			t.Fatal(err)
		}
		ids := map[int64]bool{}
		for _, r := range rows {
			id, _ := toInt64(r[field])
			if _, ok := bundles[fmt.Sprintf(bundle, id)]; !ok {
				ids[id] = true
			}
		}
		return ids
	}
	models := func() map[int64]bool { return missing("Enemy", "enemyResourceId", "ss/enemy/enemy%04d.assetbundle") }
	backgrounds := func() map[int64]bool {
		return missing("Wave", "waveBackgroundId", "battle/background/bg_btl_%04d.assetbundle")
	}
	if m, w := models(), backgrounds(); len(m) != len(enemyModelStandIns) || !w[3006] {
		t.Errorf("before the overrides: missing models %v, backgrounds %v", m, w)
	}
	enemy, wave := s.Get("Enemy").VersionCode, s.Get("Wave").VersionCode
	if _, err := s.ApplyOverrides(); err != nil {
		t.Fatal(err)
	}
	if m, w := models(), backgrounds(); len(m) != 0 || len(w) != 0 {
		t.Errorf("missing models %v, backgrounds %v", m, w)
	}
	if s.Get("Enemy").VersionCode <= enemy || s.Get("Wave").VersionCode <= wave {
		t.Error("versionCode not raised: clients would keep the old tables")
	}
}
