package master

import (
	"fmt"
	"sort"
	"strings"

	"barcarolle-rev/internal/msgpack"
)

// Event rotation (Phase 6). Every event ran on fixed dates between 2022-04-07 and 2023-03-23:
// a raid event week (with its box gacha and shop open for two weeks), then a ranking event week
// (results the week after), some ranking-only weeks and reopened raids. That timeline is exactly
// 50 weeks long, so it is replayed forever: each dated row of the event tables moves forward by
// whole 50-week cycles to its next instance that hasn't ended. Weekdays and times stay as they
// were (events started on Thursdays).
//
// Rows are recomputed by Rotate, which the server calls at start-up and on every
// MasterDataVersionCheck. A table's versionCode is its base + rotationRevision*1e6 + the sum of
// its rows' cycle counts: it only goes up, and changes exactly when a row moves, so the client
// downloads the new dates then (PublicMasterDataMap.collectNotAppliedMasterData only fetches a
// table whose versionCode went up).
const (
	RotationStart  = 1649257200     // 2022-04-07 00:00 JST, the first event day (a Thursday)
	RotationPeriod = 50 * 7 * 86400 // the timeline's length: 50 weeks
	// rotationSlack lets rows that end a little after the 50 weeks (shops, results) rotate too.
	rotationSlack = 4 * 7 * 86400
	// rotationRevision: bump when the rotation rules change, so clients download again.
	rotationRevision = 1
)

// RotationTables lists the tables whose dated rows follow the event timeline. Rows outside the
// timeline (permanent rows, rows ending in 3000, the gacha home banners) never move.
var RotationTables = []string{
	"RaidEvent", "RaidEventStory", "RankingEvent", "BoxGacha", "LoginBonus", "MyPageBanner",
	"Expedition", "ExchangeItemReset", "ShopPeriod", "ShopGoods",
}

// ShopGoods keeps its sale term in buyableTermValue1/2, which are times only for
// buyableTermKind Absolute (1); 2 counts days after the tutorial. Paid-stone (ChargedPaymentStone)
// goods move too: the client greys them out and the server refuses them, as for every paid good.
const shopTermAbsolute = 1

// rowTimeFields returns the indexes of a table's time fields, and the index of the field a row
// must have set to 1 for them to count as times (-1 = always).
func rowTimeFields(name string, h []string) ([]int, int) {
	if name != "ShopGoods" {
		return rowTimes(h), -1
	}
	var idx []int
	cond := -1
	for i, f := range h {
		switch f {
		case "buyableTermValue1", "buyableTermValue2":
			idx = append(idx, i)
		case "buyableTermKind":
			cond = i
		}
	}
	if cond < 0 {
		return nil, -1
	}
	return idx, cond
}

type rotState struct {
	base *Table // the table after ApplyOverrides, before any rotation
	sumK int    // the cycle counts in the published table (-1 = not published yet)
}

// rowTimes returns the indexes of a header's time fields (UnixTime fields end in "Time").
func rowTimes(h []string) []int {
	var idx []int
	for i, f := range h {
		if strings.HasSuffix(f, "Time") {
			idx = append(idx, i)
		}
	}
	return idx
}

func toInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case float32:
		return int64(x), true
	}
	n, ok := msgpack.Int(v)
	return n, ok
}

// rotationCycles returns how many periods a row with these times moves at now, and whether the
// row follows the timeline at all (every set time inside it).
func rotationCycles(times []int64, now int64) (int64, bool) {
	var hi int64
	n := 0
	for _, t := range times {
		if t == 0 {
			continue
		}
		if t < RotationStart || t > RotationStart+RotationPeriod+rotationSlack {
			return 0, false
		}
		hi = max(hi, t)
		n++
	}
	if n == 0 || now <= hi {
		return 0, n > 0
	}
	return (now - hi + RotationPeriod - 1) / RotationPeriod, true
}

// Rotate moves the event tables' rows to their current instances at now. It returns the names of
// the tables it republished (their content and versionCode changed).
func (s *Set) Rotate(now int64) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rot == nil {
		s.rot = map[int]*rotState{}
		for id, t := range s.Tables {
			for _, n := range RotationTables {
				if t.Name == n {
					s.rot[id] = &rotState{base: t, sumK: -1}
				}
			}
		}
	}
	ids := make([]int, 0, len(s.rot))
	for id := range s.rot {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	var changed []string
	for _, id := range ids {
		st := s.rot[id]
		recs, err := st.base.Decode()
		if err != nil {
			return changed, err
		}
		h := headerOf(recs)
		tidx, cond := rowTimeFields(st.base.Name, h)
		sumK := 0
		for i := 1; i < len(recs); i++ {
			row, _ := recs[i].([]any)
			if cond >= 0 {
				if cond >= len(row) {
					continue
				}
				if k, _ := toInt64(row[cond]); k != shopTermAbsolute {
					continue
				}
			}
			times := make([]int64, 0, len(tidx))
			for _, j := range tidx {
				if j < len(row) {
					v, _ := toInt64(row[j])
					times = append(times, v)
				}
			}
			k, ok := rotationCycles(times, now)
			if !ok || k == 0 {
				continue
			}
			sumK += int(k)
			for _, j := range tidx {
				if j < len(row) {
					if v, _ := toInt64(row[j]); v != 0 {
						row[j] = float64(v + k*RotationPeriod)
					}
				}
			}
		}
		if sumK == st.sumK {
			continue
		}
		b, err := msgpack.Marshal(recs)
		if err != nil {
			return changed, fmt.Errorf("rotate %s: %w", st.base.Name, err)
		}
		nt := *st.base
		nt.Records = msgpack.Raw(b)
		nt.VersionCode = st.base.VersionCode + rotationRevision*1_000_000 + sumK
		s.Tables[id] = &nt
		st.sumK = sumK
		changed = append(changed, st.base.Name)
	}
	return changed, nil
}
