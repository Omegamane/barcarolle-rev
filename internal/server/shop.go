package server

// Shop and items (Phase 5, milestone 5).
//
// ShopGoodsBuy {shopGoodsId, buyCount} → {data: {rewardKind, rewardId, rewardAmount, rewardStatus}}
// (extractShopGoodsBuyApiResponseContents 0x9e4af0). ShopGoodsBuyTask then runs
// RewardBuyRefreshTask, which refetches the lists the reward and the price touched, so the
// handler only edits records. Every failure is ErrorShowOnly (onShopGoodsBuyApiFailed 0x1fda060).
//
// The checks are the client's own (BuyableCheckUtility 0xb43624..): isBuyableConditionOk,
// isBuyableLimitCountOk (negative limit = unlimited) against the cycle's count in
// ShopBuyRecordUserData, and isBuyableTermOk (Absolute, or RelativeAfterTutorialCompleted).
//
// ExShop (v1.23.0, ShopAreaKind 10): ShopExShopScene always starts ExShopEntryTask, which skips
// the call when ExShopPersonalUserData exists, then ExShopLineupDecide while lineupDecided is
// false. makeShopItemList shows lineupItemId1..8 → ExShopItem → ShopGoods (61 goods for free
// stones, each once a day). ExShopLineupRenew {renewalRunNumber}: the client sends
// dailyLineupRenewalCount + 1 and prices it with ExShopLineupRenewal.getDataAtRunNumber
// (UIStoneRecoveryCheckTask.createTaskForExShop 0x1f1cdb8). The lineup rules are lost; see
// exShopDraw for ours.
//
// Real money: every PaymentItem's term ended in 2022–23 and all are notBuyableShowWay Hidden,
// so the gem purchase popup lists nothing and ShopPaymentFlowTask (age check, then the DMM SDK
// in PaymentDmmAndroidTask) can't start. Goods priced in charged stones fail with
// ShopGoodsBuyFailedAtPriceShortage. The payment endpoints answer with the codes their
// ...ApiFailed handlers show once instead of retrying.

import (
	"fmt"
	mrand "math/rand/v2"
	"slices"
	"time"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrShopGoodsBuyConditionNg   = 20500
	ErrShopGoodsBuyLimitCount    = 20501
	ErrShopGoodsBuyTermNg        = 20502
	ErrShopGoodsBuyPriceShortage = 20503

	ErrExShopLineupDecideConditionNg    = 50200
	ErrExShopLineupRenewConditionNg     = 50210
	ErrExShopLineupRenewStoneShortage   = 50211
	ErrSettlementReceiptInvalidated     = 39001 // PaymentItemSettlementApply: ShowOnly (39000/39001), else retry
	ErrSettlementStateReferTokenMissing = 39101 // PaymentItemSettlementStateRefer: ErrorIgnore
	ErrPaymentItemLiquidateConditionNg  = 40000 // only code without a retry
	ErrPaymentItemPaidDecideConditionNg = 40100 // only code without a retry

	shopAreaExShop    = 10
	exShopLineupSlots = 8 // ExShopConst.LINEUP_SLOT_COUNT_MAX

	// BuyableCondition
	condMainQuestClear      = 1
	condUserLevelAndOver    = 2
	condGachaBuyCount       = 3
	condShopGoodsBuyCount   = 4
	condPaymentItemBuyCount = 5

	// BuyableTermKind
	termAbsolute              = 1
	termAfterTutorialComplete = 2
)

func init() {
	handlers["ShopGoodsBuy"] = handleShopGoodsBuy
	handlers["ExShopEntry"] = handleExShopEntry
	handlers["ExShopPersonalInfoFetch"] = handleExShopPersonalInfoFetch
	handlers["ExShopLineupDecide"] = handleExShopLineupDecide
	handlers["ExShopLineupRenew"] = handleExShopLineupRenew
	for ep, class := range map[string]string{"ShopBuyRecordFetch": "ShopBuyRecordUserData",
		"GachaBuyRecordFetch": "GachaBuyRecordUserData", "PaymentItemBuyRecordFetch": "PaymentItemBuyRecordUserData"} {
		handlers[ep] = buyRecordFetch(class)
	}
	for ep, code := range map[string]int{"PaymentItemSettlementApply": ErrSettlementReceiptInvalidated,
		"PaymentItemSettlementStateRefer": ErrSettlementStateReferTokenMissing,
		"PaymentItemPaidDecide":           ErrPaymentItemPaidDecideConditionNg,
		"PaymentItemLiquidate":            ErrPaymentItemLiquidateConditionNg} {
		handlers[ep] = refusePayment(code)
	}
}

// refusePayment answers a real-money endpoint with an error code its task shows once.
func refusePayment(code int) handler {
	return func(s *Server, c *call) (any, int) {
		c.note = "real-money payment refused"
		return nil, code
	}
}

// buyRecordFetch is the generic reply after resetting the period counts of every record of
// the class (the client reads them as stored; DailyCheck refetches these lists).
func buyRecordFetch(class string) handler {
	return func(s *Server, c *call) (any, int) {
		u, code := c.reqUser()
		if code != ErrNone {
			return nil, code
		}
		now := s.cfg.Now()
		if code := s.update(c, func() int {
			for _, r := range u.Records[class] {
				resetBuyCycles(r, now)
				if class == "ShopBuyRecordUserData" {
					s.resetShopGoodsRun(r)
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
}

// resetShopGoodsRun zeroes a purchase record bought before its goods' current sale term: the
// goods' Absolute term follows the event rotation, so that purchase was in an earlier run (and the
// limit, e.g. one ★5ユニット交換券 per エンドエルピス period, applies afresh).
func (s *Server) resetShopGoodsRun(r store.Record) {
	g := s.byID("ShopGoods", num(r["shopGoodsId"]))
	if g == nil || num(g["buyableTermKind"]) != termAbsolute {
		return
	}
	if last := toFloat(r["lastBuyTime"]); last != 0 && last < toFloat(g["buyableTermValue1"]) {
		r["boughtCount"], r["dailyBoughtCount"], r["weeklyBoughtCount"], r["monthlyBoughtCount"] = 0, 0, 0, 0
	}
}

// buyableConditionOk is BuyableCheckUtility.isBuyableConditionOk (0xb43624).
func (s *Server) buyableConditionOk(u *store.User, cond, v1, v2 int, now time.Time) bool {
	switch cond {
	case condMainQuestClear: // episode v1 cleared (MainQuestProgressStatus.isEnabled(Cleared))
		p := find(u, "MainQuestEpisodeProgressUserData", "mainQuestEpisodeId", v1)
		return p != nil && num(p["mainQuestProgressStatus"]) >= mainQuestEpisodeCleared
	case condUserLevelAndOver:
		return num(owner(u)["userLevelId"]) >= v1
	case condGachaBuyCount: // getOneGachaBoughtCount(v1, that gacha's cycle) >= v2
		g := s.byID("Gacha", v1)
		r := find(u, "GachaBuyRecordUserData", "gachaId", v1)
		if g == nil || r == nil {
			return v2 <= 0
		}
		resetBuyCycles(r, now)
		return boughtInCycle(r, num(g["buyableCycleKind"])) >= v2
	case condShopGoodsBuyCount: // getShopGoodsBoughtCount(v1, None) >= v2
		r := find(u, "ShopBuyRecordUserData", "shopGoodsId", v1)
		return v2 <= 0 || (r != nil && num(r["boughtCount"]) >= v2)
	case condPaymentItemBuyCount:
		return v2 <= 0 // nothing is ever bought with real money
	}
	return true // None and unknown kinds pass
}

// buyableTermOk is isBuyableTermOk with getBuyableTerm (0xb43998): Absolute = [v1, v2];
// RelativeAfterTutorialCompleted = [tutorialCompletedTime, +v1] (v1 < 0: no end); None: always.
func buyableTermOk(u *store.User, kind int, v1, v2 float64, now time.Time) bool {
	t := float64(now.Unix())
	switch kind {
	case termAbsolute:
		return v1 <= t && t <= v2
	case termAfterTutorialComplete:
		start := toFloat(ownerRecord(u)["tutorialCompletedTime"])
		if start == 0 {
			return true
		}
		return start <= t && (v1 < 0 || t <= start+v1)
	}
	return true
}

func handleShopGoodsBuy(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	gid, _ := c.int("shopGoodsId")
	count, ok := c.int("buyCount")
	if !ok || count < 1 {
		count = 1
	}
	g := s.byID("ShopGoods", gid)
	if g == nil {
		c.note = fmt.Sprintf("goods %d not in ShopGoods", gid)
		return nil, ErrShopGoodsBuyConditionNg
	}
	now := s.cfg.Now()
	kind, id, amount := num(g["rewardKind"]), num(g["rewardId"]), num(g["rewardAmount"])
	status := 0
	code = s.update(c, func() int {
		if !buyableTermOk(u, num(g["buyableTermKind"]), toFloat(g["buyableTermValue1"]), toFloat(g["buyableTermValue2"]), now) {
			return ErrShopGoodsBuyTermNg
		}
		if !s.buyableConditionOk(u, num(g["buyableCondition"]), num(g["buyableConditionValue1"]), num(g["buyableConditionValue2"]), now) {
			return ErrShopGoodsBuyConditionNg
		}
		if num(g["shopAreaKind"]) == shopAreaExShop && !s.inExShopLineup(u, gid, now) {
			c.note = "not in today's ExShop lineup"
			return ErrShopGoodsBuyConditionNg
		}
		rec := buyRecord(u, "ShopBuyRecordUserData", "shopBuyRecordUniqueId", "shopGoodsId", gid, now)
		s.resetShopGoodsRun(rec)
		if !limitOk(boughtInCycle(rec, num(g["buyableCycleKind"])), num(g["buyableLimitCount"]), count) {
			return ErrShopGoodsBuyLimitCount
		}
		if !s.payPrice(u, num(g["priceKind"]), num(g["priceId"]), num(g["priceAmount"])*count) {
			if num(g["priceKind"]) == priceChargedStone {
				c.note = "charged stones (real money) don't exist here"
			}
			return ErrShopGoodsBuyPriceShortage
		}
		switch kind {
		case rewardUnit, rewardEquipment: // a unit the player has becomes personal cores (status 4)
			for range count {
				status |= s.giveGachaReward(u, kind, id, amount, now.Unix())
			}
		default:
			if _, err := s.grant(u, kind, id, amount*count, now.Unix()); err != nil {
				c.note = err.Error()
				return ErrShopGoodsBuyConditionNg
			}
		}
		countPurchase(rec, count, now)
		return ErrNone
	})
	if code != ErrNone {
		return nil, code
	}
	c.note = fmt.Sprintf("goods %d (%s) ×%d → %d:%d×%d", gid, g["name"], count, kind, id, amount*count)
	return msgpack.Map{{Key: "data", Value: rewardMap(kind, id, amount*count, status)}}, ErrNone
}

// ---- ExShop

// exShopPersonal returns the ExShopPersonalUserData record, created if missing and reset at
// the game day border: no lineup (the client then calls ExShopLineupDecide), no selected items,
// no renewals. The day of the lineup is kept as an extra field "lineupDay".
func exShopPersonal(u *store.User, now time.Time) store.Record {
	day, _, _ := gameDay(now)
	r := u.First("ExShopPersonalUserData")
	if r == nil {
		r = store.Record{"personalUniqueId": u.OwnerUniqueID, "ownerUniqueId": u.OwnerUniqueID}
		u.Add("ExShopPersonalUserData", r)
	}
	if int64(toFloat(r["lineupDay"])) != day.Unix() {
		setLineup(r, nil)
		r["lineupDecided"], r["selectedItemIdCsv"], r["dailyLineupRenewalCount"] = false, "", 0
		r["lineupDay"] = float64(day.Unix())
	}
	return r
}

func setLineup(r store.Record, items []int) {
	for i := range exShopLineupSlots {
		id := 0
		if i < len(items) {
			id = items[i]
		}
		r[fmt.Sprintf("lineupItemId%d", i+1)] = id
	}
}

// inExShopLineup reports whether a goods id is in the player's current lineup.
func (s *Server) inExShopLineup(u *store.User, goodsID int, now time.Time) bool {
	r := exShopPersonal(u, now)
	if !truthy(r["lineupDecided"]) {
		return false
	}
	for i := 1; i <= exShopLineupSlots; i++ {
		if it := s.byID("ExShopItem", num(r[fmt.Sprintf("lineupItemId%d", i)])); it != nil && num(it["shopGoodsId"]) == goodsID {
			return true
		}
	}
	return false
}

// exShopDraw picks a new lineup (our rule; the original is lost): 8 different ExShopItems in
// their open term, by weight, preferring items not yet shown today (selectedItemIdCsv, the
// client's ExShopItemSelectedRecordTable) so a renewal brings new goods. The shown items are
// appended to selectedItemIdCsv.
func (s *Server) exShopDraw(r store.Record, now time.Time) []int {
	t := float64(now.Unix())
	seen := csvInts(r["selectedItemIdCsv"])
	var fresh, old []row
	for _, it := range s.rows("ExShopItem") {
		if num(it["weight"]) <= 0 || t < toFloat(it["openStartTime"]) || t > toFloat(it["openEndTime"]) {
			continue
		}
		if slices.Contains(seen, num(it["itemId"])) {
			old = append(old, it)
		} else {
			fresh = append(fresh, it)
		}
	}
	rng := mrand.New(mrand.NewPCG(mrand.Uint64(), mrand.Uint64()))
	var picked []int
	for _, pool := range [][]row{fresh, old} {
		for len(picked) < exShopLineupSlots && len(pool) > 0 {
			sum := 0
			for _, it := range pool {
				sum += num(it["weight"])
			}
			w := rng.IntN(sum)
			for i, it := range pool {
				if w < num(it["weight"]) {
					picked = append(picked, num(it["itemId"]))
					pool = slices.Delete(pool, i, i+1)
					break
				}
				w -= num(it["weight"])
			}
		}
	}
	for _, id := range picked {
		if !slices.Contains(seen, id) {
			r["selectedItemIdCsv"] = csvAppend(r["selectedItemIdCsv"], id)
		}
	}
	setLineup(r, picked)
	r["lineupDecided"] = true
	return picked
}

func handleExShopEntry(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	return msgpack.Map{}, s.update(c, func() int {
		exShopPersonal(u, s.cfg.Now())
		return ErrNone
	})
}

// ExShopPersonalInfoFetch: the generic reply after creating / resetting the record (the
// generic default record would also pass the entry check, with an empty lineup).
func handleExShopPersonalInfoFetch(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	if code := s.update(c, func() int {
		exShopPersonal(u, s.cfg.Now())
		return ErrNone
	}); code != ErrNone {
		return nil, code
	}
	m, note := s.shapeResponse(c.ep, u)
	c.note = note
	return m, ErrNone
}

func handleExShopLineupDecide(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		r := exShopPersonal(u, now)
		if truthy(r["lineupDecided"]) {
			return ErrExShopLineupDecideConditionNg
		}
		c.note = fmt.Sprintf("lineup %v", s.exShopDraw(r, now))
		return ErrNone
	})
}

func handleExShopLineupRenew(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	run, _ := c.int("renewalRunNumber")
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		r := exShopPersonal(u, now)
		if !truthy(r["lineupDecided"]) || run != num(r["dailyLineupRenewalCount"])+1 {
			c.note = fmt.Sprintf("run %d, renewals today %d", run, num(r["dailyLineupRenewalCount"]))
			return ErrExShopLineupRenewConditionNg
		}
		var ren row // ExShopLineupRenewalMasterDataMap.getDataAtRunNumber; endRunNumber -1 = no end
		for _, x := range s.rows("ExShopLineupRenewal") {
			if run >= num(x["topRunNumber"]) && (num(x["endRunNumber"]) < 0 || run <= num(x["endRunNumber"])) {
				ren = x
				break
			}
		}
		if ren == nil {
			return ErrExShopLineupRenewConditionNg
		}
		cost := num(ren["stoneConsumedCount"])
		if !s.payPrice(u, priceStone, 0, cost) {
			return ErrExShopLineupRenewStoneShortage
		}
		r["dailyLineupRenewalCount"] = run
		c.note = fmt.Sprintf("run %d (%d stones): lineup %v", run, cost, s.exShopDraw(r, now))
		return ErrNone
	})
}
