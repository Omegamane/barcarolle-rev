package server

// Box gacha (イベント限定ガチャ, Phase 6): the raid events' gacha. Each box holds a fixed set of
// prizes (BoxGachaEmission containedCount, 100 in total); draws take prizes out of the box until it
// is reset to the next one. BoxGacha rows follow the event rotation (internal/master/rotation.go).
//
//   - BoxGachaBuy {boxGachaId, boxNumber, buyCount} -> {datas: RewardResult[]}; then
//     RewardBuyRefreshTask.createTaskForBoxGachaBuy refetches the buy record, the prizes' kinds and
//     the price. buyCount is at most BoxGachaConst.BUY_COUNT_UNIT_LIMIT (50).
//   - BoxGachaBulkBuy {boxGachaId, boxNumber, expectedBuyCount} (no reply keys): draws everything
//     left in the box. The client predicts the result itself from the previous record
//     (BoxGachaBulkBuyTask.buildBoxGachaResultOfBulkBuy: contained - drawn per prize), and
//     expectedBuyCount is that remainder (decideExpectedBuyCountForBulkBuy).
//   - BoxGachaReset {boxGachaId, boxNumber}: on to the next box.
//   - BoxGachaBuyRecordFetch -> {header, datas} of BoxGachaBuyRecordUserData.
//
// Client rules copied here:
//   - boxNumber = resetCount + 1 (BoxGachaBuyRecordUserData.getBoxNumber); a box's prizes are the
//     BoxGachaTable row of the gacha's group whose topBoxNumber <= box <= endBoxNumber (-1 = no end).
//   - emissionCountJson is a JSON object {"<boxGachaEmissionId>": drawn count} for the current box
//     (BoxGachaEmissionCountTable.importContentsFromJson); a reset empties it.
//   - The lineup offers the reset only when no featured prize is left
//     (EventGachaLineupTask.makeBaseButtons: featuredRemainingCount < 1).
//   - Buying needs the buyable term (BoxGachaMasterData.isBuyableTerm); price = priceAmount per draw.
//
// Guessed: a draw picks one remaining prize with probability remaining count × weight (every cached
// weight is 100, so each prize left is equally likely); prizes go straight to the inventory; a new
// instance of a rotated event starts again from box 1.

import (
	"encoding/json"
	"fmt"
	mrand "math/rand/v2"
	"sort"
	"strconv"
	"time"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrBoxGachaBuyConditionNg       = 20100
	ErrBoxGachaBuyTermNg            = 20101
	ErrBoxGachaBuyPriceShortage     = 20102
	ErrBoxGachaBulkBuyConditionNg   = 20110
	ErrBoxGachaBulkBuyTermNg        = 20111
	ErrBoxGachaBulkBuyPriceShortage = 20112
	ErrBoxGachaResetConditionNg     = 20150
	ErrBoxGachaResetTermNg          = 20151
	boxGachaBuyCountLimit           = 50
	boxGachaRecordClass             = "BoxGachaBuyRecordUserData"
	boxGachaInstance                = "instanceStart" // server-only: buyableStartTime of the record's instance
)

func init() {
	handlers["BoxGachaBuy"] = handleBoxGachaBuy
	handlers["BoxGachaBulkBuy"] = handleBoxGachaBulkBuy
	handlers["BoxGachaReset"] = handleBoxGachaReset
	handlers["BoxGachaBuyRecordFetch"] = handleBoxGachaBuyRecordFetch
}

// boxGachaRecord returns the player's record for a box gacha (created if missing), started over if
// it belongs to an earlier instance of the event.
func boxGachaRecord(u *store.User, g row) store.Record {
	id := num(g["boxGachaId"])
	r := find(u, boxGachaRecordClass, "boxGachaId", id)
	if r == nil {
		r = store.Record{"boxGachaBuyRecordUniqueId": u.NewID(boxGachaRecordClass), "ownerUniqueId": u.OwnerUniqueID,
			"boxGachaId": id, "boughtCount": 0, "lastBuyTime": float64(0), "resetCount": 0, "emissionCountJson": "{}",
			boxGachaInstance: toFloat(g["buyableStartTime"])}
		u.Add(boxGachaRecordClass, r)
	}
	boxGachaRoll(r, g)
	return r
}

func boxGachaRoll(r store.Record, g row) {
	if inst := toFloat(g["buyableStartTime"]); toFloat(r[boxGachaInstance]) != inst {
		r["boughtCount"], r["resetCount"], r["emissionCountJson"], r["lastBuyTime"] = 0, 0, "{}", float64(0)
		r[boxGachaInstance] = inst
	}
}

func boxGachaCounts(r store.Record) map[int]int {
	var raw map[string]int
	json.Unmarshal([]byte(fmt.Sprint(r["emissionCountJson"])), &raw)
	out := map[int]int{}
	for k, v := range raw {
		if id, err := strconv.Atoi(k); err == nil {
			out[id] = max(v, 0)
		}
	}
	return out
}

func setBoxGachaCounts(r store.Record, counts map[int]int) {
	raw := map[string]int{}
	for k, v := range counts {
		if v > 0 {
			raw[strconv.Itoa(k)] = v
		}
	}
	b, _ := json.Marshal(raw)
	r["emissionCountJson"] = string(b)
}

// boxPrizes returns the prizes of a box number of the gacha (BoxGachaEmissionMasterDataMap.collectEmissionsAtBox).
func (s *Server) boxPrizes(g row, box int) []row {
	for _, t := range s.where("BoxGachaTable", "boxGachaTableGroupId", num(g["boxGachaTableGroupId"])) {
		if end := num(t["endBoxNumber"]); num(t["topBoxNumber"]) <= box && (end < 0 || box <= end) {
			out := s.where("BoxGachaEmission", "boxGachaEmissionGroupId", num(t["boxGachaEmissionGroupId"]))
			sort.Slice(out, func(i, j int) bool { return num(out[i]["boxGachaEmissionId"]) < num(out[j]["boxGachaEmissionId"]) })
			return out
		}
	}
	return nil
}

// boxRemaining returns the prizes left and the featured prizes left.
func boxRemaining(prizes []row, counts map[int]int) (total, featured int) {
	for _, p := range prizes {
		left := max(num(p["containedCount"])-counts[num(p["boxGachaEmissionId"])], 0)
		total += left
		if truthy(p["featured"]) {
			featured += left
		}
	}
	return
}

// boxGachaPrep checks the common arguments and returns the gacha, the record and the current box's prizes.
func (s *Server) boxGachaPrep(c *call, u *store.User, now time.Time, condNg, termNg int) (row, store.Record, []row, int) {
	id, _ := c.int("boxGachaId")
	box, _ := c.int("boxNumber")
	g := s.byID("BoxGacha", id)
	if g == nil {
		c.note = fmt.Sprintf("box gacha %d unknown", id)
		return nil, nil, nil, condNg
	}
	if t := float64(now.Unix()); t < toFloat(g["buyableStartTime"]) || t > toFloat(g["buyableEndTime"]) {
		return nil, nil, nil, termNg
	}
	r := boxGachaRecord(u, g)
	if cur := num(r["resetCount"]) + 1; box != cur {
		c.note = fmt.Sprintf("box %d, current box is %d", box, cur)
		return nil, nil, nil, condNg
	}
	prizes := s.boxPrizes(g, box)
	if prizes == nil {
		c.note = fmt.Sprintf("box gacha %d has no box %d", id, box)
		return nil, nil, nil, condNg
	}
	return g, r, prizes, ErrNone
}

// boxDraw takes n prizes out of the box and gives them; it returns their RewardResults.
func (s *Server) boxDraw(u *store.User, r store.Record, prizes []row, n int, now time.Time) ([]any, []string) {
	counts := boxGachaCounts(r)
	rng := mrand.New(mrand.NewPCG(mrand.Uint64(), mrand.Uint64()))
	var datas []any
	var log []string
	for range n {
		total := 0
		for _, p := range prizes {
			total += max(num(p["containedCount"])-counts[num(p["boxGachaEmissionId"])], 0) * max(num(p["weight"]), 1)
		}
		if total == 0 {
			break
		}
		x := rng.IntN(total)
		for _, p := range prizes {
			eid := num(p["boxGachaEmissionId"])
			w := max(num(p["containedCount"])-counts[eid], 0) * max(num(p["weight"]), 1)
			if x >= w {
				x -= w
				continue
			}
			counts[eid]++
			kind, id, amount := num(p["rewardKind"]), num(p["rewardId"]), num(p["rewardAmount"])
			status := s.giveGachaReward(u, kind, id, amount, now.Unix())
			datas = append(datas, rewardMap(kind, id, amount, status))
			log = append(log, fmt.Sprintf("%d:%d×%d", kind, id, amount))
			break
		}
	}
	setBoxGachaCounts(r, counts)
	r["boughtCount"] = num(r["boughtCount"]) + len(datas)
	r["lastBuyTime"] = float64(now.Unix())
	return datas, log
}

func handleBoxGachaBuy(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	n, _ := c.int("buyCount")
	now := s.cfg.Now()
	var datas []any
	code = s.update(c, func() int {
		g, r, prizes, code := s.boxGachaPrep(c, u, now, ErrBoxGachaBuyConditionNg, ErrBoxGachaBuyTermNg)
		if code != ErrNone {
			return code
		}
		left, _ := boxRemaining(prizes, boxGachaCounts(r))
		if n < 1 || n > boxGachaBuyCountLimit || n > left {
			c.note = fmt.Sprintf("buy %d, %d left", n, left)
			return ErrBoxGachaBuyConditionNg
		}
		if !s.payPrice(u, num(g["priceKind"]), num(g["priceId"]), num(g["priceAmount"])*n) {
			return ErrBoxGachaBuyPriceShortage
		}
		var log []string
		datas, log = s.boxDraw(u, r, prizes, n, now)
		c.note = fmt.Sprintf("box gacha %d box %d: %d draws (%d left): %v", num(g["boxGachaId"]), num(r["resetCount"])+1,
			len(datas), left-len(datas), log)
		return ErrNone
	})
	if code != ErrNone {
		return nil, code
	}
	if datas == nil {
		datas = []any{}
	}
	return msgpack.Map{{Key: "datas", Value: datas}}, ErrNone
}

func handleBoxGachaBulkBuy(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	want, _ := c.int("expectedBuyCount")
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		g, r, prizes, code := s.boxGachaPrep(c, u, now, ErrBoxGachaBulkBuyConditionNg, ErrBoxGachaBulkBuyTermNg)
		if code != ErrNone {
			return code
		}
		left, _ := boxRemaining(prizes, boxGachaCounts(r))
		if want < 1 || want != left {
			c.note = fmt.Sprintf("expected %d, %d left", want, left)
			return ErrBoxGachaBulkBuyConditionNg
		}
		if !s.payPrice(u, num(g["priceKind"]), num(g["priceId"]), num(g["priceAmount"])*left) {
			return ErrBoxGachaBulkBuyPriceShortage
		}
		datas, log := s.boxDraw(u, r, prizes, left, now)
		c.note = fmt.Sprintf("box gacha %d box %d: all %d drawn: %v", num(g["boxGachaId"]), num(r["resetCount"])+1, len(datas), log)
		return ErrNone
	})
}

func handleBoxGachaReset(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		g, r, prizes, code := s.boxGachaPrep(c, u, now, ErrBoxGachaResetConditionNg, ErrBoxGachaResetTermNg)
		if code != ErrNone {
			return code
		}
		left, featured := boxRemaining(prizes, boxGachaCounts(r))
		if featured > 0 {
			c.note = fmt.Sprintf("%d featured prizes left", featured)
			return ErrBoxGachaResetConditionNg
		}
		r["resetCount"] = num(r["resetCount"]) + 1
		r["emissionCountJson"] = "{}"
		c.note = fmt.Sprintf("box gacha %d: box %d reset with %d prizes left, now box %d", num(g["boxGachaId"]),
			num(r["resetCount"]), left, num(r["resetCount"])+1)
		return ErrNone
	})
}

// BoxGachaBuyRecordFetch: the generic reply, after starting records of a new event instance over.
func handleBoxGachaBuyRecordFetch(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	if code := s.update(c, func() int {
		for _, r := range u.Records[boxGachaRecordClass] {
			if g := s.byID("BoxGacha", num(r["boxGachaId"])); g != nil {
				boxGachaRoll(r, g)
			}
		}
		return ErrNone
	}); code != ErrNone {
		return nil, code
	}
	m, note := s.shapeResponse(c.ep, u)
	c.note = note
	return m, ErrNone
}
