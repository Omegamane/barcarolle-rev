package server

// Expedition (探索, Phase 6): send up to six units on a timed errand for 探索の証 (exchange item
// 13, ExpeditionBasicSettings.currencyExchangeItemId) plus the expedition's reward. Opens with
// mission 4001 (main chapter 1, checked by the client).
//
// Records:
//   - ExpeditionPersonalUserData (one): rankId, plan renew count + its recovery time,
//     selectingPlanUniqueId, reservedCount. Created by ExpeditionEntry: the top scene sends
//     Entry while the fetched record is not enabled (primary key 0, WorkDataBase.isEnabled), so
//     ExpeditionPersonalInfoFetch must answer an all-zero record until then (the generic default
//     sets the key to the owner id and the client would skip Entry).
//   - ExpeditionPlanUserData: the offered plans, one per slot 1..6 (usingSlotNumber; slot 1 = A
//     is the level-up test). state 1 ReservedWaiting = can be reserved, 2 PromotionProgressing =
//     a level-up test is running (the plan stays until its reward is received).
//   - ExpeditionReservedUserData: the queue. The rank's reservableSlotCount bounds Waiting+Doing
//     (ExpeditionTopScene.isReserveFullCheck); they run one after the other: the first is Doing,
//     the rest Waiting, and the screen's total time is the Doing one's remaining time plus the
//     Waiting ones' requiredSeconds (checkReserveUpdate). Finished (3) ones wait for
//     ExpeditionRewardReceive.
//
// Client rules copied here:
//   - ExpeditionPlanSupplyTask.judgeSupplyDone: done once there are 6 plans, or as many as the
//     open-term expeditions of the rank's lottery allow. Supply draws, per empty slot, one
//     ExpeditionLottery row of the rank whose planSlotTargets has the slot's bit (A=1 .. F=32),
//     weighted, skipping expeditions already offered and outside openStart/EndTime
//     (ExpeditionMasterData.isOpenTerm; the 宝探し rows ended in 2022). promotedRankId comes from
//     ExpeditionPromotion (expeditions 1-4 promote to ranks 2-5).
//   - ExpeditionPlanExpireTask.judgeCleanDone: every listed plan is gone or PromotionProgressing.
//   - ExpeditionPlanSelectTask.judgeSelectingDone: personal.selectingPlanUniqueId == the plan.
//   - ExpeditionReservedDecideTask.judgeDecisionDone: a Waiting/Doing reserved record with the
//     plan's expeditionId and promotedRankId exists.
//   - ExpeditionMasterData.calculateRequiredSeconds(power): maxRequiredMinutes*60 at or below
//     minBattlePower, minRequiredMinutes*60 at or above maxBattlePower, else
//     ceil((max - (power-minBP)/(maxBP-minBP)*(max-min)) * 60).
//   - ExpeditionResultMasterDataMap.calculateTargetResultOccurrenceRate: the result is drawn with
//     the weights entry{bonusUnitCount}Weight of the two ExpeditionResult rows (0..6 bonus units:
//     0%..50% great success).
//   - ExpeditionResultUtility.getRewardAtResult: exchange item 13 × currencyAmount ×
//     currencyRate/10000 (great success doubles it), plus rewardKind/Id/Amount unchanged.
//   - ExpeditionPersonalUserData.getNowPlanRenewableCount: count + floor((now-last)/36000s),
//     capped at planRenewableCountMax.
//   - Prices: renew-count heal 100 stones per count (PaymentStoneConsumption 4, up to
//     planRenewableCountLimit), shortening 5 stones per remaining minute
//     (PaymentStoneConsumption 5 × getRemainingRequiredMinutes, UIExpeditionClearCheckUtility).
//
// Not checked: unit limitations (mana kind / unit type / total power, ExpeditionLimitation) and the
// bonus-unit count: the client sends totalBattlePower and bonusUnitCount and the server trusts them.
// Units are not exclusive: the client lets a unit join every queued reservation (seen 2026-12-06),
// and an earlier server check that refused this broke the bonus auto-select (49050).
//
// Verified on the emulator 2026-12-06: Entry, supply, level-up test (rank 1 -> 2, 探索の証 ×500 +
// ticket ×3), renew + heal (100 stones), a rank 2 queue of two (Doing + Waiting), shortening
// (51 min for 255 stones, the next one started at once) and reward receive.

import (
	"fmt"
	"maps"
	"math"
	mrand "math/rand/v2"
	"slices"
	"strconv"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrExpeditionEntryConditionNg          = 48990
	ErrExpeditionPlanSupplyConditionNg     = 49000
	ErrExpeditionPlanExpireConditionNg     = 49010
	ErrExpeditionPlanRenewConditionNg      = 49020
	ErrExpeditionPlanRenewCountShortage    = 49021
	ErrExpeditionHealConditionNg           = 49030
	ErrExpeditionHealCountOver             = 49031
	ErrExpeditionHealStoneShortage         = 49032
	ErrExpeditionPlanSelectConditionNg     = 49040
	ErrExpeditionPlanSelectExpired         = 49041
	ErrExpeditionReservedDecideConditionNg = 49050
	ErrExpeditionFinishCheckConditionNg    = 49060
	ErrExpeditionShortenConditionNg        = 49070
	ErrExpeditionShortenStoneShortage      = 49071
	ErrExpeditionRewardReceiveConditionNg  = 49080

	expPlanReservable  = 1
	expPlanPromoting   = 2
	expReservedWaiting = 1
	expReservedDoing   = 2
	expReservedDone    = 3
	expResultSucceed   = 1
	expResultGreat     = 2
	expRankInitial     = 1
	expPlanSlots       = 6
	expUnitSlots       = 6

	stoneConsumptionRenewHeal = 4
	stoneConsumptionShorten   = 5
)

func init() {
	handlers["ExpeditionPersonalInfoFetch"] = handleExpeditionPersonalInfoFetch
	handlers["ExpeditionEntry"] = handleExpeditionEntry
	handlers["ExpeditionPlanSupply"] = handleExpeditionPlanSupply
	handlers["ExpeditionPlanExpire"] = handleExpeditionPlanExpire
	handlers["ExpeditionPlanRenew"] = handleExpeditionPlanRenew
	handlers["ExpeditionPlanRenewableHeal"] = handleExpeditionPlanRenewableHeal
	handlers["ExpeditionPlanSelect"] = handleExpeditionPlanSelect
	handlers["ExpeditionReservedDecide"] = handleExpeditionReservedDecide
	handlers["ExpeditionReservedFinishCheck"] = handleExpeditionReservedFinishCheck
	handlers["ExpeditionReservedShorten"] = handleExpeditionReservedShorten
	handlers["ExpeditionRewardReceive"] = handleExpeditionRewardReceive
}

func (s *Server) expSettings() row { return s.byID("ExpeditionBasicSettings", 1) }

// expOpen is ExpeditionMasterData.isOpenTerm.
func expOpen(e row, now int64) bool {
	t := float64(now)
	return e != nil && toFloat(e["openStartTime"]) <= t && t <= toFloat(e["openEndTime"])
}

// expRequiredSeconds is ExpeditionMasterData.calculateRequiredSeconds.
func expRequiredSeconds(e row, power int) int {
	maxBP, minBP := num(e["maxBattlePower"]), num(e["minBattlePower"])
	maxM, minM := num(e["maxRequiredMinutes"]), num(e["minRequiredMinutes"])
	switch {
	case power >= maxBP:
		return minM * 60
	case power <= minBP:
		return maxM * 60
	}
	t := float64(power-minBP) / float64(maxBP-minBP)
	return int(math.Ceil((float64(maxM) - t*float64(maxM-minM)) * 60))
}

// expRenewable is getNowPlanRenewableCount; it also moves the recovery time forward by the
// recovered periods (or to now when the count is full), so count and time stay consistent.
func (s *Server) expRenewable(p store.Record, now int64) int {
	st := s.expSettings()
	maxN, period := num(st["planRenewableCountMax"]), int64(num(st["planRenewableRecoverySeconds"]))
	n := num(p["planRenewableCount"])
	last := int64(toFloat(p["planRenewableLastRecoveryTime"]))
	if n < maxN && period > 0 {
		rec := int(min(max((now-last)/period, 0), int64(maxN-n)))
		n += rec
		last += int64(rec) * period
	}
	if n >= maxN {
		last = now
	}
	p["planRenewableCount"], p["planRenewableLastRecoveryTime"] = n, float64(last)
	return n
}

func expPersonal(u *store.User) store.Record { return u.First("ExpeditionPersonalUserData") }

// expSupply fills the empty plan slots from the rank's lottery.
func (s *Server) expSupply(u *store.User, rank int, now int64, rng *mrand.Rand) (added []int) {
	used := map[int]bool{}
	offered := map[int]bool{}
	for _, p := range u.Records["ExpeditionPlanUserData"] {
		used[num(p["usingSlotNumber"])] = true
		offered[num(p["expeditionId"])] = true
	}
	lot := s.where("ExpeditionLottery", "rankId", rank)
	for slot := 1; slot <= expPlanSlots; slot++ {
		if used[slot] {
			continue
		}
		var cands []row
		total := 0
		for _, l := range lot {
			id := num(l["expeditionId"])
			if num(l["planSlotTargets"])&(1<<(slot-1)) == 0 || offered[id] || num(l["weight"]) <= 0 ||
				!expOpen(s.byID("Expedition", id), now) {
				continue
			}
			cands = append(cands, l)
			total += num(l["weight"])
		}
		if total == 0 {
			continue
		}
		pick := rng.IntN(total)
		var l row
		for _, c := range cands {
			if pick -= num(c["weight"]); pick < 0 {
				l = c
				break
			}
		}
		id := num(l["expeditionId"])
		promoted := 0
		if pr := s.where("ExpeditionPromotion", "expeditionId", id); len(pr) > 0 && num(pr[0]["promotedRankId"]) > rank {
			promoted = num(pr[0]["promotedRankId"])
		}
		u.Add("ExpeditionPlanUserData", store.Record{"planUniqueId": u.NewID("ExpeditionPlanUserData"),
			"ownerUniqueId": u.OwnerUniqueID, "state": expPlanReservable, "expeditionId": id,
			"promotedRankId": promoted, "promotionReservedUniqueId": 0, "usingSlotNumber": slot})
		offered[id] = true
		added = append(added, id)
	}
	return added
}

// expAdvance finishes the Doing expedition once its time is up, draws its result and starts the
// next Waiting one at that moment, repeatedly. It returns how many finished.
func (s *Server) expAdvance(u *store.User, now int64, rng *mrand.Rand) int {
	done := 0
	for {
		var doing store.Record
		var waiting []store.Record
		for _, r := range u.Records["ExpeditionReservedUserData"] {
			switch num(r["state"]) {
			case expReservedDoing:
				doing = r
			case expReservedWaiting:
				waiting = append(waiting, r)
			}
		}
		start := now
		if doing != nil {
			end := int64(toFloat(doing["departureTime"])) + int64(num(doing["requiredSeconds"]))
			if end > now {
				return done
			}
			doing["state"], doing["result"] = expReservedDone, s.expResult(num(doing["bonusUnitCount"]), rng)
			done++
			start = end
		}
		if len(waiting) == 0 {
			return done
		}
		next := slices.MinFunc(waiting, func(a, b store.Record) int { return num(a["reservedNumber"]) - num(b["reservedNumber"]) })
		next["state"], next["departureTime"] = expReservedDoing, float64(start)
	}
}

// expResult draws Succeed or GreatSucceed with the ExpeditionResult weights for the bonus count.
func (s *Server) expResult(bonus int, rng *mrand.Rand) int {
	key := "entry" + strconv.Itoa(min(max(bonus, 0), expUnitSlots)) + "Weight"
	rows := s.rows("ExpeditionResult")
	total := 0
	for _, r := range rows {
		total += num(r[key])
	}
	if total <= 0 {
		return expResultSucceed
	}
	pick := rng.IntN(total)
	for _, r := range rows {
		if pick -= num(r[key]); pick < 0 {
			return num(r["result"])
		}
	}
	return expResultSucceed
}

func expRng() *mrand.Rand { return mrand.New(mrand.NewPCG(mrand.Uint64(), mrand.Uint64())) }

func handleExpeditionPersonalInfoFetch(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	var p store.Record
	s.update(c, func() int {
		if p = expPersonal(u); p != nil {
			s.expRenewable(p, s.cfg.Now().Unix())
			p = maps.Clone(p) // the reply is encoded after the store lock is released
		}
		return ErrNone
	})
	if p == nil {
		p = store.Record{} // not entered yet: primary key 0, so the client sends ExpeditionEntry
		c.note = "not entered"
	}
	return msgpack.Map{{Key: "data", Value: s.schemas.Map("ExpeditionPersonalUserData", p)}}, ErrNone
}

func handleExpeditionEntry(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		if expPersonal(u) != nil {
			c.note = "already entered"
			return ErrNone
		}
		u.Add("ExpeditionPersonalUserData", store.Record{"personalUniqueId": u.NewID("ExpeditionPersonalUserData"),
			"ownerUniqueId": u.OwnerUniqueID, "rankId": expRankInitial,
			"planRenewableCount": num(s.expSettings()["planRenewableCountMax"]), "planRenewableLastRecoveryTime": float64(now),
			"selectingPlanUniqueId": 0, "reservedCount": 0})
		c.note = "entered"
		return ErrNone
	})
}

func handleExpeditionPlanSupply(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		p := expPersonal(u)
		if p == nil {
			return ErrExpeditionPlanSupplyConditionNg
		}
		added := s.expSupply(u, num(p["rankId"]), now, expRng())
		c.note = fmt.Sprintf("rank %d: supplied %v", num(p["rankId"]), added)
		return ErrNone
	})
}

func handleExpeditionPlanExpire(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	ids := c.ints("planUniqueIds")
	return msgpack.Map{}, s.update(c, func() int {
		n := 0
		remove(u, "ExpeditionPlanUserData", func(r store.Record) bool {
			drop := slices.Contains(ids, num(r["planUniqueId"])) && num(r["state"]) != expPlanPromoting
			if drop {
				n++
			}
			return drop
		})
		c.note = fmt.Sprintf("expired %d of %v", n, ids)
		return ErrNone
	})
}

func handleExpeditionPlanRenew(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		p := expPersonal(u)
		if p == nil {
			return ErrExpeditionPlanRenewConditionNg
		}
		n := s.expRenewable(p, now)
		if n < 1 {
			return ErrExpeditionPlanRenewCountShortage
		}
		p["planRenewableCount"] = n - 1
		remove(u, "ExpeditionPlanUserData", func(r store.Record) bool { return num(r["state"]) != expPlanPromoting })
		p["selectingPlanUniqueId"] = 0
		added := s.expSupply(u, num(p["rankId"]), now, expRng())
		c.note = fmt.Sprintf("renewed (%d left): %v", n-1, added)
		return ErrNone
	})
}

func handleExpeditionPlanRenewableHeal(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	exec, _ := c.int("execCount")
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		p := expPersonal(u)
		price := s.byID("PaymentStoneConsumption", stoneConsumptionRenewHeal)
		if p == nil || exec < 1 || price == nil {
			return ErrExpeditionHealConditionNg
		}
		n := s.expRenewable(p, now)
		if n+exec > num(s.expSettings()["planRenewableCountLimit"]) {
			c.note = fmt.Sprintf("count %d + %d over the limit", n, exec)
			return ErrExpeditionHealCountOver
		}
		cost := num(price["consumedCount"]) * exec
		if !s.payPrice(u, priceStone, 0, cost) {
			return ErrExpeditionHealStoneShortage
		}
		p["planRenewableCount"] = n + exec
		c.note = fmt.Sprintf("renew count %d -> %d for %d stones", n, n+exec, cost)
		return ErrNone
	})
}

func handleExpeditionPlanSelect(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("planUniqueId")
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		p := expPersonal(u)
		if p == nil {
			return ErrExpeditionPlanSelectConditionNg
		}
		if id != 0 {
			plan := find(u, "ExpeditionPlanUserData", "planUniqueId", id)
			if plan == nil {
				return ErrExpeditionPlanSelectConditionNg
			}
			if !expOpen(s.byID("Expedition", num(plan["expeditionId"])), now) {
				return ErrExpeditionPlanSelectExpired
			}
		}
		p["selectingPlanUniqueId"] = id
		return ErrNone
	})
}

func handleExpeditionReservedDecide(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	planID, _ := c.int("planUniqueId")
	units := c.ints("unitUniqueIds")
	power, _ := c.int("totalBattlePower")
	bonus, _ := c.int("bonusUnitCount")
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		p := expPersonal(u)
		plan := find(u, "ExpeditionPlanUserData", "planUniqueId", planID)
		if p == nil || plan == nil || num(plan["state"]) != expPlanReservable {
			c.note = fmt.Sprintf("plan %d not reservable", planID)
			return ErrExpeditionReservedDecideConditionNg
		}
		e := s.byID("Expedition", num(plan["expeditionId"]))
		if !expOpen(e, now) {
			c.note = fmt.Sprintf("expedition %d out of term", num(plan["expeditionId"]))
			return ErrExpeditionReservedDecideConditionNg
		}
		s.expAdvance(u, now, expRng())
		// A unit may sit in several queued reservations (they run one after the other): the party
		// select screen and its bonus auto-select don't exclude units already queued.
		queued := 0
		for _, r := range u.Records["ExpeditionReservedUserData"] {
			if st := num(r["state"]); st == expReservedWaiting || st == expReservedDoing {
				queued++
			}
		}
		if rk := s.byID("ExpeditionRank", num(p["rankId"])); rk == nil || queued >= num(rk["reservableSlotCount"]) {
			c.note = fmt.Sprintf("queue full (%d)", queued)
			return ErrExpeditionReservedDecideConditionNg
		}
		var picked []int
		for _, id := range units {
			if id == 0 {
				continue
			}
			if find(u, "UnitUserData", "unitUniqueId", id) == nil || slices.Contains(picked, id) {
				c.note = fmt.Sprintf("unit %d missing or repeated", id)
				return ErrExpeditionReservedDecideConditionNg
			}
			picked = append(picked, id)
		}
		if len(picked) == 0 || len(picked) > expUnitSlots {
			c.note = fmt.Sprintf("%d units", len(picked))
			return ErrExpeditionReservedDecideConditionNg
		}
		state, dep := expReservedWaiting, 0.0
		if queued == 0 {
			state, dep = expReservedDoing, float64(now)
		}
		number := num(p["reservedCount"]) + 1
		secs := expRequiredSeconds(e, power)
		r := store.Record{"reservedUniqueId": u.NewID("ExpeditionReservedUserData"), "ownerUniqueId": u.OwnerUniqueID,
			"state": state, "expeditionId": num(plan["expeditionId"]), "promotedRankId": num(plan["promotedRankId"]),
			"totalBattlePower": power, "bonusUnitCount": min(max(bonus, 0), expUnitSlots), "requiredSeconds": secs,
			"reservedNumber": number, "departureTime": dep, "result": 0, "greatSuccessPlusRate": 0}
		setSlots(r, "unitUniqueId", picked, expUnitSlots)
		u.Add("ExpeditionReservedUserData", r)
		p["reservedCount"] = number
		if num(p["selectingPlanUniqueId"]) == planID {
			p["selectingPlanUniqueId"] = 0
		}
		if num(plan["promotedRankId"]) != 0 {
			plan["state"], plan["promotionReservedUniqueId"] = expPlanPromoting, r["reservedUniqueId"]
		} else {
			remove(u, "ExpeditionPlanUserData", func(x store.Record) bool { return num(x["planUniqueId"]) == planID })
		}
		s.countDaily(u, "expeditionReservedCount", 1, s.cfg.Now())
		c.note = fmt.Sprintf("expedition %d with %v (power %d, %d bonus): %ds, state %d", num(plan["expeditionId"]),
			picked, power, bonus, secs, state)
		return ErrNone
	})
}

func handleExpeditionReservedFinishCheck(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		n := s.expAdvance(u, now, expRng())
		c.note = fmt.Sprintf("%d finished", n)
		return ErrNone
	})
}

func handleExpeditionReservedShorten(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("reservedUniqueId")
	minutes, _ := c.int("shortenedMinutes")
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		s.expAdvance(u, now, expRng())
		r := find(u, "ExpeditionReservedUserData", "reservedUniqueId", id)
		price := s.byID("PaymentStoneConsumption", stoneConsumptionShorten)
		if r == nil || num(r["state"]) != expReservedDoing || price == nil {
			return ErrExpeditionShortenConditionNg
		}
		dep := int64(toFloat(r["departureTime"]))
		left := int(math.Ceil(float64(dep+int64(num(r["requiredSeconds"]))-now) / 60))
		if left <= 0 {
			return ErrNone
		}
		if minutes != left {
			c.note = fmt.Sprintf("asked %d min, %d left", minutes, left)
		}
		cost := num(price["consumedCount"]) * left
		if !s.payPrice(u, priceStone, 0, cost) {
			return ErrExpeditionShortenStoneShortage
		}
		r["requiredSeconds"] = int(now - dep)
		s.expAdvance(u, now, expRng())
		c.note = fmt.Sprintf("reserved %d shortened by %d min for %d stones", id, left, cost)
		return ErrNone
	})
}

func handleExpeditionRewardReceive(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	ids := c.ints("reservedUniqueIds")
	now := s.cfg.Now().Unix()
	var got []any
	code = s.update(c, func() int {
		p := expPersonal(u)
		if p == nil {
			return ErrExpeditionRewardReceiveConditionNg
		}
		s.expAdvance(u, now, expRng())
		st := s.expSettings()
		var notes []string
		for _, id := range ids {
			r := find(u, "ExpeditionReservedUserData", "reservedUniqueId", id)
			if r == nil || num(r["state"]) != expReservedDone {
				continue
			}
			e := s.byID("Expedition", num(r["expeditionId"]))
			rate := 10000
			if res := s.byID("ExpeditionResult", num(r["result"])); res != nil {
				rate = num(res["currencyRate"])
			}
			for _, rw := range [][3]int{
				{rewardExchangeItem, num(st["currencyExchangeItemId"]), num(e["currencyAmount"]) * rate / 10000},
				{num(e["rewardKind"]), num(e["rewardId"]), num(e["rewardAmount"])},
			} {
				if rw[2] <= 0 {
					continue
				}
				d, err := s.grant(u, rw[0], rw[1], rw[2], now)
				if err != nil {
					notes = append(notes, err.Error())
					continue
				}
				notes = append(notes, d)
			}
			if pr := num(r["promotedRankId"]); pr > num(p["rankId"]) {
				p["rankId"] = pr
				notes = append(notes, fmt.Sprintf("rank -> %d", pr))
			}
			remove(u, "ExpeditionPlanUserData", func(x store.Record) bool {
				return num(x["state"]) == expPlanPromoting && num(x["promotionReservedUniqueId"]) == id
			})
			remove(u, "ExpeditionReservedUserData", func(x store.Record) bool { return num(x["reservedUniqueId"]) == id })
			got = append(got, int64(id))
		}
		c.note = fmt.Sprintf("received %v: %v", got, notes)
		return ErrNone
	})
	if got == nil {
		got = []any{}
	}
	return msgpack.Map{{Key: "reservedUniqueIds", Value: got}}, code
}
