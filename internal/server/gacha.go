package server

// Gacha (Phase 5, milestone 3). The Gacha table is rebuilt by tools/gen_gacha.py (the device
// cache never saved it); GachaTable and the emission tables are the originals.
//
// GachaBuy {gachaId} replies {datas, bonuses}: lists of {rewardKind, rewardId, rewardAmount,
// rewardStatus}. The client shows a unit with NewObtained (1) as new, with LimitOverRewardChanged
// (4) as UnitMasterData.getLimitOverReward (master cores), and with neither as the unit's own cores,
// both times personalCoreObtainedCount of them; giveUnit gives the same. Then GachaBuyTask
// runs RewardBuyRefreshTask and OwnerStatusUpdateTask, which refetch the changed lists.

import (
	"fmt"
	mrand "math/rand/v2"
	"time"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrGachaBuyConditionNg   = 20000
	ErrGachaBuyLimitCount    = 20001
	ErrGachaBuyTermNg        = 20002
	ErrGachaBuyPriceShortage = 20003

	gachaBuySingle   = 1
	gachaBuyTenTimes = 2
	gachaBuyAnyTimes = 3

	priceStone        = 1 // PaymentStone: paid from free stones (there are no charged stones here)
	priceGameMoney    = 2
	priceGachaTicket  = 4
	priceChargedStone = 6 // real money: never payable here
	priceExchangeItem = 7
	priceRune         = 8
	priceBoostItem    = 9
	priceGachaPoint   = 10

	rewardStatusNew       = 1
	rewardStatusLimitOver = 4

	cycleDaily, cycleWeekly, cycleMonthly = 1, 2, 3
)

// jst is the game's time zone; days start at DailyConst.DATE_BORDER_HOUR (5:00), weeks on
// Monday, months on the 1st.
var jst = time.FixedZone("JST", 9*3600)

func init() {
	handlers["GachaBuy"] = handleGachaBuy
}

// gameDay returns the start of the game day, week and month that contain t.
func gameDay(t time.Time) (day, week, month time.Time) {
	t = t.In(jst).Add(-5 * time.Hour)
	day = time.Date(t.Year(), t.Month(), t.Day(), 5, 0, 0, 0, jst)
	week = day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
	month = time.Date(t.Year(), t.Month(), 1, 5, 0, 0, 0, jst)
	return
}

// gachaRecord returns the player's GachaBuyRecordUserData for a gacha (see buyRecord).
func gachaRecord(u *store.User, gachaID int, now time.Time) store.Record {
	return buyRecord(u, "GachaBuyRecordUserData", "gachaBuyRecordUniqueId", "gachaId", gachaID, now)
}

// buyRecord returns a purchase record (GachaBuyRecord, ShopBuyRecord, ...: boughtCount,
// lastBuyTime and daily/weekly/monthly counts), created if missing, with the period counts
// reset if the period changed since the last purchase.
func buyRecord(u *store.User, class, pk, idField string, id int, now time.Time) store.Record {
	r := find(u, class, idField, id)
	if r == nil {
		r = store.Record{pk: u.NewID(class), "ownerUniqueId": u.OwnerUniqueID, idField: id, "boughtCount": 0,
			"lastBuyTime": float64(0), "dailyBoughtCount": 0, "weeklyBoughtCount": 0, "monthlyBoughtCount": 0}
		u.Add(class, r)
		return r
	}
	resetBuyCycles(r, now)
	return r
}

// resetBuyCycles zeroes a purchase record's daily, weekly and monthly counts when the game day,
// week or month changed since lastBuyTime. The client reads the stored counts as they are
// (ShopBuyRecordUserDataMap.getShopGoodsBoughtCount), so the fetches reset them too.
func resetBuyCycles(r store.Record, now time.Time) {
	last := time.Unix(int64(toFloat(r["lastBuyTime"])), 0)
	d0, w0, m0 := gameDay(last)
	d1, w1, m1 := gameDay(now)
	if !d0.Equal(d1) {
		r["dailyBoughtCount"] = 0
	}
	if !w0.Equal(w1) {
		r["weeklyBoughtCount"] = 0
	}
	if !m0.Equal(m1) {
		r["monthlyBoughtCount"] = 0
	}
}

// boughtInCycle is the count isBuyableLimitCountOk compares with the limit for a cycle kind.
func boughtInCycle(r store.Record, cycle int) int {
	switch cycle {
	case cycleDaily:
		return num(r["dailyBoughtCount"])
	case cycleWeekly:
		return num(r["weeklyBoughtCount"])
	case cycleMonthly:
		return num(r["monthlyBoughtCount"])
	}
	return num(r["boughtCount"])
}

// limitOk is BuyableCheckUtility.isBuyableLimitCountOk: a negative limit is unlimited, 0 never.
func limitOk(bought, limit, count int) bool { return limit < 0 || bought+count <= limit }

// countPurchase adds count to a purchase record's totals and sets lastBuyTime.
func countPurchase(r store.Record, count int, now time.Time) {
	for _, key := range []string{"boughtCount", "dailyBoughtCount", "weeklyBoughtCount", "monthlyBoughtCount"} {
		r[key] = num(r[key]) + count
	}
	r["lastBuyTime"] = float64(now.Unix())
}

// gachaPointPerDraw: points per drawn card (a 10-pull gives 10); pickup units cost 150 in their
// point shop, 感謝ガチャ units 100. A guess: the rule was server-side only.
const gachaPointPerDraw = 1

const gachaBonusPresentDesc = "10連ガチャのおまけです。"

func handleGachaBuy(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	gid, _ := c.int("gachaId")
	g := s.byID("Gacha", gid)
	if g == nil {
		c.note = fmt.Sprintf("gacha %d not in the Gacha table", gid)
		return nil, ErrGachaBuyConditionNg
	}
	now := s.cfg.Now()
	if t := float64(now.Unix()); num(g["buyableTermKind"]) == 1 &&
		(t < toFloat(g["buyableTermValue1"]) || t > toFloat(g["buyableTermValue2"])) {
		return nil, ErrGachaBuyTermNg
	}
	rng := s.newRng()
	var datas, bonuses []any
	var log []string
	code = s.update(c, func() int {
		rec := gachaRecord(u, gid, now)
		if !limitOk(boughtInCycle(rec, num(g["buyableCycleKind"])), num(g["buyableLimitCount"]), 1) {
			return ErrGachaBuyLimitCount
		}
		if !s.payPrice(u, num(g["priceKind"]), num(g["priceId"]), num(g["priceAmount"])) {
			return ErrGachaBuyPriceShortage
		}
		table := num(g["gachaTableId"])
		var draws []int
		switch num(g["gachaBuyKind"]) {
		case gachaBuyTenTimes:
			for range 9 {
				draws = append(draws, table)
			}
			last := num(g["tenTimesLastGachaTableId"])
			if last == 0 {
				last = table
			}
			draws = append(draws, last)
		case gachaBuyAnyTimes:
			for range max(1, num(g["buyValue1"])) {
				draws = append(draws, table)
			}
		default:
			draws = []int{table}
		}
		for _, t := range draws {
			kind, id, amount := s.drawGacha(t, rng)
			status := s.giveGachaReward(u, kind, id, amount, now.Unix())
			datas = append(datas, rewardMap(kind, id, amount, status))
			log = append(log, fmt.Sprintf("%d:%d", kind, id))
		}
		countPurchase(rec, 1, now)
		s.countDaily(u, "gachaBoughtCount", 1, now)
		// Gacha points: the banner's gachaPointId (tools/gen_gacha.py matched it to its point shop,
		// ShopGoods area 8), gachaPointPerDraw per draw. The client refetches GachaPointList
		// (GachaBuyTask); the amount per draw is a guess (no table gives it).
		if pid := num(g["gachaPointId"]); pid != 0 {
			if _, err := s.grant(u, rewardGachaPoint, pid, gachaPointPerDraw*len(draws), now.Unix()); err != nil {
				c.note += " points: " + err.Error()
			} else {
				c.note += fmt.Sprintf(" +%d points (shop %d)", gachaPointPerDraw*len(draws), pid)
			}
		}
		if bg := num(g["tenTimesGachaBonusGroupId"]); bg != 0 && num(g["gachaBuyKind"]) == gachaBuyTenTimes {
			for _, b := range s.where("GachaBonus", "gachaBonusGroupId", bg) {
				// Counted within the gacha's cycle: the once-a-day bonus gacha has its extra every day.
				if num(b["buyCount"]) == boughtInCycle(rec, num(g["buyableCycleKind"])) {
					kind, id, amount := num(b["rewardKind"]), num(b["rewardId"]), num(b["rewardAmount"])
					// The result screen says the extra is in the present box.
					sendPresent(u, kind, id, amount, gachaBonusPresentDesc, now)
					bonuses = append(bonuses, rewardMap(kind, id, amount, 0))
				}
			}
		}
		return ErrNone
	})
	if code != ErrNone {
		return nil, code
	}
	c.note = fmt.Sprintf("gacha %d (%s) %v", gid, g["name"], log) + c.note
	if datas == nil {
		datas = []any{}
	}
	if bonuses == nil {
		bonuses = []any{}
	}
	return msgpack.Map{{Key: "datas", Value: datas}, {Key: "bonuses", Value: bonuses}}, ErrNone
}

func rewardMap(kind, id, amount, status int) msgpack.Map {
	return msgpack.Map{{Key: "rewardKind", Value: kind}, {Key: "rewardId", Value: id},
		{Key: "rewardAmount", Value: amount}, {Key: "rewardStatus", Value: status}}
}

// payPrice takes a price (gacha, shop goods, ...) and reports whether the player could pay it.
// PaymentStone is paid from free stones; charged stones (PriceKind.ChargedPaymentStone) don't
// exist here, so they and unknown price kinds always fail (no real-money purchases).
func (s *Server) payPrice(u *store.User, kind, id, amount int) bool {
	return s.price(u, kind, id, amount, true)
}

// canPay reports whether payPrice would succeed, without paying.
func (s *Server) canPay(u *store.User, kind, id, amount int) bool {
	return s.price(u, kind, id, amount, false)
}

// price checks one price and, if pay is set and it can be paid, takes it.
func (s *Server) price(u *store.User, kind, id, amount int, pay bool) bool {
	if amount <= 0 && kind != 0 {
		return true
	}
	o := owner(u)
	switch kind {
	case priceStone:
		if num(o["freePaymentStoneCount"]) < amount {
			return false
		}
		if pay {
			o["freePaymentStoneCount"] = num(o["freePaymentStoneCount"]) - amount
		}
	case priceGameMoney:
		if int64(num(o["gameMoneyCount"])) < int64(amount) {
			return false
		}
		if pay {
			addGameMoney(u, -int64(amount))
		}
	case priceGachaTicket, priceExchangeItem, priceRune, priceBoostItem, priceGachaPoint:
		rk := map[int]int{priceGachaTicket: rewardGachaTicket, priceExchangeItem: rewardExchangeItem,
			priceRune: rewardRune, priceBoostItem: rewardBoostItem, priceGachaPoint: rewardGachaPoint}[kind]
		cd := counted[rk]
		if having(u, cd[0], cd[2], id) < amount {
			return false
		}
		if pay {
			addCount(u, cd[0], cd[1], cd[2], id, -amount)
		}
	default:
		return false
	}
	return true
}

// cost is one line of a multi-line price (level break, onmyo skills, ...).
type cost struct{ kind, id, amount int }

// costRows turns price rows (priceKind, priceId, priceAmount) into costs.
func costRows(rows []row) []cost {
	out := make([]cost, 0, len(rows))
	for _, r := range rows {
		out = append(out, cost{num(r["priceKind"]), num(r["priceId"]), num(r["priceAmount"])})
	}
	return out
}

// payAll pays every cost, or nothing if any of them can't be paid. Lines of the same kind and id
// are added up first. Money and stones ignore the id (PriceKind GameMoney rows carry 0 or 1).
func (s *Server) payAll(u *store.User, costs []cost) bool {
	type key struct{ kind, id int }
	sum := map[key]int{}
	var order []key
	for _, c := range costs {
		k := key{c.kind, c.id}
		if c.kind == priceGameMoney || c.kind == priceStone {
			k.id = 0
		}
		if _, ok := sum[k]; !ok {
			order = append(order, k)
		}
		sum[k] += c.amount
	}
	for _, k := range order {
		if !s.canPay(u, k.kind, k.id, sum[k]) {
			return false
		}
	}
	for _, k := range order {
		s.payPrice(u, k.kind, k.id, sum[k])
	}
	return true
}

// drawGacha draws one reward from a GachaTable. The rates are out of 10000: the unit star
// rates, then the equipment star rates, then itemEmissionRate (the per-star rates add up to
// unitEmissionRate / equipmentEmissionRate). Within a rarity, entries are weighted.
func (s *Server) drawGacha(tableID int, rng *mrand.Rand) (kind, id, amount int) {
	t := s.byID("GachaTable", tableID)
	if t == nil {
		return 0, 0, 0
	}
	type slot struct {
		rate        int
		kind, star  int
		emissionGrp string
	}
	var slots []slot
	total := 0
	for star := 1; star <= 5; star++ {
		r := num(t[fmt.Sprintf("unitStar%dEmissionRate", star)])
		slots = append(slots, slot{r, rewardUnit, star, "gachaUnitEmissionGroupId"})
		total += r
	}
	for star := 1; star <= 5; star++ {
		r := num(t[fmt.Sprintf("equipmentStar%dEmissionRate", star)])
		slots = append(slots, slot{r, rewardEquipment, star, "gachaEquipmentEmissionGroupId"})
		total += r
	}
	slots = append(slots, slot{num(t["itemEmissionRate"]), 0, 0, "gachaItemEmissionGroupId"})
	total += num(t["itemEmissionRate"])
	if total <= 0 {
		return 0, 0, 0
	}
	pick := rng.IntN(total)
	var sl slot
	for _, x := range slots {
		if pick < x.rate {
			sl = x
			break
		}
		pick -= x.rate
	}
	grp := num(t[sl.emissionGrp])
	var cands []row
	switch sl.kind {
	case rewardUnit:
		for _, e := range s.where("GachaUnitEmission", "gachaUnitEmissionGroupId", grp) {
			if ur := s.byID("Unit", num(e["unitId"])); ur != nil && num(ur["unitRarityId"]) == sl.star {
				cands = append(cands, e)
			}
		}
	case rewardEquipment:
		for _, e := range s.where("GachaEquipmentEmission", "gachaEquipmentEmissionGroupId", grp) {
			if er := s.byID("Equipment", num(e["equipmentId"])); er != nil && num(er["equipmentRarityId"]) == sl.star {
				cands = append(cands, e)
			}
		}
	default:
		cands = s.where("GachaItemEmission", "gachaItemEmissionGroupId", grp)
	}
	sum := 0
	for _, e := range cands {
		sum += num(e["weight"])
	}
	if sum <= 0 {
		return 0, 0, 0
	}
	w := rng.IntN(sum)
	for _, e := range cands {
		if w < num(e["weight"]) {
			switch sl.kind {
			case rewardUnit:
				return rewardUnit, num(e["unitId"]), 1
			case rewardEquipment:
				return rewardEquipment, num(e["equipmentId"]), 1
			}
			it := s.byID("GachaItem", num(e["gachaItemId"]))
			if it == nil {
				return 0, 0, 0
			}
			return num(it["rewardKind"]), num(it["rewardId"]), num(it["rewardAmount"])
		}
		w -= num(e["weight"])
	}
	return 0, 0, 0
}

// giveGachaReward gives one drawn reward and returns its RewardStatus.
func (s *Server) giveGachaReward(u *store.User, kind, id, amount int, now int64) int {
	switch kind {
	case rewardUnit:
		return s.giveUnit(u, id, now)
	case rewardEquipment:
		first := find(u, "EquipmentRecordUserData", "equipmentId", id) == nil
		for range max(1, amount) {
			s.addEquipment(u, id, now)
		}
		if first {
			return rewardStatusNew
		}
		return 0
	}
	if _, err := s.grant(u, kind, id, amount, now); err != nil {
		return 0
	}
	return 0
}

// giveUnit gives a unit and returns its RewardStatus. A unit the player already has counts in the
// existing record's obtainedCount and becomes Unit.personalCoreObtainedCount cores: its own below
// the maximum core level (status 0), master cores at the maximum (status 4), as the gacha notes
// page says and the result screen shows.
func (s *Server) giveUnit(u *store.User, unitID int, now int64) int {
	if r := find(u, "UnitUserData", "unitId", unitID); r != nil {
		r["obtainedCount"] = num(r["obtainedCount"]) + 1
		n := 0
		if ur := s.byID("Unit", unitID); ur != nil {
			n = num(ur["personalCoreObtainedCount"])
		}
		if maxLv, masterCore := s.coreSettings(); num(r["coreLevelId"]) >= maxLv {
			addCount(u, "ExchangeItemUserData", "exchangeItemUniqueId", "exchangeItemId", masterCore, n)
			return rewardStatusLimitOver
		}
		addCount(u, "UnitPersonalCoreUserData", "coreUniqueId", "unitId", unitID, n)
		return 0
	}
	s.addUnit(u, unitID, now)
	return rewardStatusNew
}
