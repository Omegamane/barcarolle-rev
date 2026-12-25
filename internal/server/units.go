package server

// Units and equipment (Phase 5, milestone 2). As with quests, the client ignores the replies of
// UnitBuildUp, PotentialOpen, UnitCoreLevelGrow, EquipmentSell, EquipmentLockChange and ApPotionUse
// and refetches the changed lists. EquipmentComposite/LimitBreak reply {result} and
// UnitCoreLevelRewardReceive replies {coreLevelIds}.
//
// Validation is lenient: unknown records and missing currency are rejected, ordering rules
// (potential tree links, core level steps) are trusted to the client.

import (
	"fmt"
	"maps"
	"strconv"
	"strings"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

// AppApiErrorCode values used here.
const (
	ErrEquipmentNotExists                     = 21002
	ErrApPotionNotExists                      = 21009
	ErrBoostItemNotExists                     = 21011
	ErrEquipmentCompositeConditionNg          = 23000
	ErrEquipmentCompositePriceShortage        = 23001
	ErrEquipmentLimitBreakConditionNg         = 23100
	ErrEquipmentLimitBreakPriceShortage       = 23101
	ErrEquipmentSellConditionNg               = 24000
	ErrPotentialOpenConditionNg               = 25000
	ErrPotentialOpenRuneShortage              = 25001
	ErrPotentialOpenGameMoneyShortage         = 25002
	ErrUnitLevelBreakGrowConditionNg          = 45140
	ErrUnitLevelBreakGrowPriceShortage        = 45141
	levelBreakSettingsCommon                  = 1 // LevelBreakBasicSettingsId.Common
	equipmentCompositeSucceed                 = 1 // EquipmentCompositeResult.Succeed
	equipmentLimitBreakMax                    = 4 // EquipmentConst.LIMIT_BREAK_COUNT_MAX
	equipmentMaxLevelPerLimitBreak            = 5 // EquipmentConst.MAX_LEVEL_INCREASE_PER_ONE_LIMIT_BREAK
	personalEquipmentKindShift                = 32
	personalEquipmentUniqueIDMask       int64 = 0xFFFFFFFF
)

func init() {
	for k, v := range map[string]handler{
		"UnitBuildUp":                handleUnitBuildUp,
		"PotentialOpen":              handlePotentialOpen,
		"UnitCoreLevelGrow":          handleUnitCoreLevelGrow,
		"UnitCoreLevelRewardReceive": handleUnitCoreLevelRewardReceive,
		"EquipmentComposite":         handleEquipmentComposite,
		"EquipmentLimitBreak":        handleEquipmentLimitBreak,
		"EquipmentSell":              handleEquipmentSell,
		"EquipmentLockChange":        handleEquipmentLockChange,
		"ApPotionUse":                handleApPotionUse,
		"PotentialOpenListFetch":     handlePotentialOpenListFetch,
		"UnitLevelBreakGrow":         handleUnitLevelBreakGrow,
	} {
		handlers[k] = v
	}
}

// unitRecord returns a unit by unique id and its Unit master row.
func (s *Server) unitRecord(u *store.User, uid int) (store.Record, row) {
	r := find(u, "UnitUserData", "unitUniqueId", uid)
	if r == nil {
		return nil, nil
	}
	return r, s.byID("Unit", num(r["unitId"]))
}

// having returns the havingCount of an item-like record (0 if none).
func having(u *store.User, class, idField string, id int) int {
	if r := find(u, class, idField, id); r != nil {
		return num(r["havingCount"])
	}
	return 0
}

// UnitBuildUp {unitUniqueId, boostItemIds, useAmounts}: each item gives BoostItem.obtainedUnitExperience
// (no mana-kind bonus in the client; the screen offers the unit's mana kind and the all-kind items).
func handleUnitBuildUp(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	uid, _ := c.int("unitUniqueId")
	ids, amounts := c.ints("boostItemIds"), c.ints("useAmounts")
	return msgpack.Map{}, s.update(c, func() int {
		unit, _ := s.unitRecord(u, uid)
		if unit == nil {
			return ErrUnitNotExists
		}
		exp := 0
		for i, id := range ids {
			n := 0
			if i < len(amounts) {
				n = amounts[i]
			}
			item := s.byID("BoostItem", id)
			if item == nil || n < 0 || having(u, "BoostItemUserData", "boostItemId", id) < n {
				c.note = fmt.Sprintf("boost item %d ×%d not available", id, n)
				return ErrBoostItemNotExists
			}
			exp += num(item["obtainedUnitExperience"]) * n
		}
		for i, id := range ids {
			if i < len(amounts) && amounts[i] > 0 {
				addCount(u, "BoostItemUserData", "boostItemUniqueId", "boostItemId", id, -amounts[i])
			}
		}
		old := num(unit["unitLevelId"])
		s.addUnitExp(u, unit, exp)
		c.note = fmt.Sprintf("unit %d +%d exp, level %d -> %d", uid, exp, old, num(unit["unitLevelId"]))
		return ErrNone
	})
}

// potentialCost returns the PotentialOpenCondition of a node for a potential group.
func (s *Server) potentialCost(group, node int) row {
	for _, p := range s.where("PotentialPower", "potentialGroupId", group) {
		if num(p["potentialNodeId"]) == node {
			return s.byID("PotentialOpenCondition", num(p["potentialOpenConditionId"]))
		}
	}
	return nil
}

// PotentialOpen {unitUniqueId, potentialNodeIds}: pays each node's PotentialOpenCondition (game money
// and up to three runes) and records PotentialOpenUserData (PotentialOpenListFetch serves them).
func handlePotentialOpen(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	uid, _ := c.int("unitUniqueId")
	nodes := c.ints("potentialNodeIds")
	return msgpack.Map{}, s.update(c, func() int {
		unit, um := s.unitRecord(u, uid)
		if unit == nil || um == nil {
			return ErrUnitNotExists
		}
		group := num(um["potentialGroupId"])
		money, runes := 0, map[int]int{}
		var todo []int
		for _, n := range nodes {
			if isPotentialOpen(u, uid, n) {
				continue
			}
			cond := s.potentialCost(group, n)
			if cond == nil {
				if pg := s.byID("PotentialGroup", group); pg == nil || num(pg["rootPotentialNodeId"]) != n {
					c.note = fmt.Sprintf("node %d not in potential group %d", n, group)
					return ErrPotentialOpenConditionNg
				}
			} else {
				money += num(cond["needGameMoneyCount"])
				for i := 1; i <= 3; i++ {
					if id := num(cond[fmt.Sprintf("needRuneId%d", i)]); id != 0 {
						runes[id] += num(cond[fmt.Sprintf("needRuneCount%d", i)])
					}
				}
			}
			todo = append(todo, n)
		}
		for id, n := range runes {
			if having(u, "RuneUserData", "runeId", id) < n {
				c.note = fmt.Sprintf("rune %d: need %d", id, n)
				return ErrPotentialOpenRuneShortage
			}
		}
		if !addGameMoney(u, -int64(money)) {
			return ErrPotentialOpenGameMoneyShortage
		}
		for id, n := range runes {
			addCount(u, "RuneUserData", "runeUniqueId", "runeId", id, -n)
		}
		for _, n := range todo {
			u.Add("PotentialOpenUserData", store.Record{"potentialOpenUniqueId": u.NewID("PotentialOpenUserData"),
				"unitUniqueId": uid, "potentialNodeId": n})
		}
		c.note = fmt.Sprintf("unit %d nodes %v: money -%d, runes %v", uid, todo, money, runes)
		return ErrNone
	})
}

func isPotentialOpen(u *store.User, uid, node int) bool {
	for _, r := range u.Records["PotentialOpenUserData"] {
		if num(r["unitUniqueId"]) == uid && num(r["potentialNodeId"]) == node {
			return true
		}
	}
	return false
}

// generalCoreCost is the master cores needed to stand in for n personal cores, given how many were
// converted before (CoreLevelGeneralCoreRate bands by conversion number, endConvertNumber -1 = open).
func (s *Server) generalCoreCost(rateGroup, converted, n int) int {
	total := 0
	bands := s.where("CoreLevelGeneralCoreRate", "rateGroupId", rateGroup)
	for i := 1; i <= n; i++ {
		k := converted + i
		cost := 0
		for _, b := range bands {
			if k >= num(b["topConvertNumber"]) && (num(b["endConvertNumber"]) < 0 || k <= num(b["endConvertNumber"])) {
				cost = num(b["consumedCount"])
			}
		}
		if cost == 0 && len(bands) > 0 {
			cost = num(bands[len(bands)-1]["consumedCount"])
		}
		total += cost
	}
	return total
}

// coreSettings returns the maximum core level and the exchange item id of the master (general) core.
func (s *Server) coreSettings() (maxLv, generalItem int) {
	if rs := s.rows("CoreLevelBasicSettings"); len(rs) > 0 {
		return num(rs[0]["maxCoreLevelId"]), num(rs[0]["generalCoreItemId"])
	}
	return 20, 15
}

// UnitCoreLevelGrow {unitUniqueId, newCoreLevelId, generalCoreUsable}: pays CoreLevelMaterial
// personal cores for every level up to the new one; with generalCoreUsable, missing personal cores
// are paid with the general core item (CoreLevelBasicSettings.generalCoreItemId, an exchange item).
func handleUnitCoreLevelGrow(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	uid, _ := c.int("unitUniqueId")
	newLv, _ := c.int("newCoreLevelId")
	general, _ := c.req.Get("generalCoreUsable")
	return msgpack.Map{}, s.update(c, func() int {
		unit, um := s.unitRecord(u, uid)
		if unit == nil || um == nil {
			return ErrUnitNotExists
		}
		maxLv, generalItem := s.coreSettings()
		cur := max(1, num(unit["coreLevelId"]))
		if newLv <= cur || newLv > maxLv {
			c.note = fmt.Sprintf("core level %d -> %d", cur, newLv)
			return ErrUnitNotExists
		}
		need := 0
		for _, m := range s.where("CoreLevelMaterial", "materialGroupId", num(um["coreLevelMaterialGroupId"])) {
			if lv := num(m["coreLevelId"]); lv > cur && lv <= newLv {
				need += num(m["needPersonalCoreCount"])
			}
		}
		unitID := num(unit["unitId"])
		have := having(u, "UnitPersonalCoreUserData", "unitId", unitID)
		usePersonal, missing := min(have, need), max(0, need-have)
		masterCores := 0
		var rec store.Record
		if missing > 0 {
			if general != true {
				c.note = fmt.Sprintf("personal cores %d < %d", have, need)
				return ErrUnitNotExists
			}
			rec = find(u, "CoreLevelGeneralCoreRecordUserData", "unitId", unitID)
			converted := 0
			if rec != nil {
				converted = num(rec["convertCount"])
			}
			masterCores = s.generalCoreCost(num(um["generalCoreRateGroupId"]), converted, missing)
			if having(u, "ExchangeItemUserData", "exchangeItemId", generalItem) < masterCores {
				c.note = fmt.Sprintf("master cores < %d", masterCores)
				return ErrUnitNotExists
			}
			if rec == nil {
				rec = store.Record{"recordUniqueId": u.NewID("CoreLevelGeneralCoreRecordUserData"),
					"ownerUniqueId": u.OwnerUniqueID, "unitId": unitID, "convertCount": 0}
				u.Add("CoreLevelGeneralCoreRecordUserData", rec)
			}
			rec["convertCount"] = converted + missing
			addCount(u, "ExchangeItemUserData", "exchangeItemUniqueId", "exchangeItemId", generalItem, -masterCores)
		}
		addCount(u, "UnitPersonalCoreUserData", "coreUniqueId", "unitId", unitID, -usePersonal)
		unit["coreLevelId"] = newLv
		s.refreshCharacterRank(u, unitID)
		c.note = fmt.Sprintf("unit %d core %d -> %d: personal -%d, master -%d", uid, cur, newLv, usePersonal, masterCores)
		return ErrNone
	})
}

// UnitCoreLevelRewardReceive {unitId, coreLevelIds}: sends CoreLevelGrowth rewards of those levels
// to the present box (the client refetches PresentList and UnitCoreLevelProgress, not the wallet),
// once (UnitCoreLevelProgressUserData.rewardReceivedCoreLevelIdCsv). Reply {coreLevelIds}: the
// levels whose rewards were given.
func handleUnitCoreLevelRewardReceive(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	unitID, _ := c.int("unitId")
	levels := c.ints("coreLevelIds")
	now := s.cfg.Now()
	got := []any{}
	code = s.update(c, func() int {
		um := s.byID("Unit", unitID)
		if um == nil {
			return ErrUnitNotExists
		}
		prog := find(u, "UnitCoreLevelProgressUserData", "unitId", unitID)
		if prog == nil {
			prog = store.Record{"progressUniqueId": u.NewID("UnitCoreLevelProgressUserData"), "ownerUniqueId": u.OwnerUniqueID,
				"unitId": unitID, "rewardReceivedCoreLevelIdCsv": ""}
			u.Add("UnitCoreLevelProgressUserData", prog)
		}
		csv, _ := prog["rewardReceivedCoreLevelIdCsv"].(string)
		done := map[int]bool{}
		for _, f := range strings.Split(csv, ",") {
			if n, err := strconv.Atoi(f); err == nil {
				done[n] = true
			}
		}
		var newly []int
		for _, lv := range levels {
			if done[lv] {
				continue
			}
			for _, g := range s.where("CoreLevelGrowth", "growthGroupId", num(um["coreLevelGrowthGroupId"])) {
				if num(g["coreLevelId"]) == lv && num(g["rewardAmount"]) > 0 {
					sendPresent(u, num(g["rewardKind"]), num(g["rewardId"]), num(g["rewardAmount"]), fmt.Sprintf("コアLv%dの報酬です。", lv), now)
				}
			}
			newly = append(newly, lv)
			got = append(got, lv)
		}
		prog["rewardReceivedCoreLevelIdCsv"] = addCsv(csv, newly)
		c.note = fmt.Sprintf("unit %d core rewards %v", unitID, newly)
		return ErrNone
	})
	return msgpack.Map{{Key: "coreLevelIds", Value: got}}, code
}

// equipmentByPID resolves a PersonalEquipmentId ((kind & 3) << 32 | equipmentUniqueId,
// PersonalEquipmentIdExtensions.packToId 0x112B2C4) to the record and its master row.
func (s *Server) equipmentByPID(u *store.User, pid int64) (store.Record, row) {
	uid := int(pid & personalEquipmentUniqueIDMask)
	r := find(u, "EquipmentUserData", "equipmentUniqueId", uid)
	if r == nil {
		return nil, nil
	}
	return r, s.byID("Equipment", num(r["equipmentId"]))
}

// pids reads a PersonalEquipmentId array.
func (c *call) pids(key string) []int64 {
	v, _ := c.req.Get(key)
	arr, _ := v.([]any)
	out := make([]int64, len(arr))
	for i, x := range arr {
		out[i], _ = msgpack.Int(x)
	}
	return out
}

// equipmentMaxLevel is EquipmentRarity.maxEquipmentLevelId + 5 per limit break.
func (s *Server) equipmentMaxLevel(eq store.Record, em row) int {
	r := s.byID("EquipmentRarity", num(em["equipmentRarityId"]))
	if r == nil {
		return 1
	}
	return num(r["maxEquipmentLevelId"]) + equipmentMaxLevelPerLimitBreak*num(eq["limitBreakCount"])
}

// addEquipmentExp adds experience, capped at the current max level.
func (s *Server) addEquipmentExp(eq store.Record, em row, exp int) {
	maxLv := s.equipmentMaxLevel(eq, em)
	total := num(eq["experience"]) + exp
	if capExp := s.needExp("EquipmentLevel", maxLv); capExp >= 0 && total > capExp {
		total = capExp
	}
	eq["experience"] = total
	eq["equipmentLevelId"] = max(num(eq["equipmentLevelId"]), s.levelFor("EquipmentLevel", "equipmentLevelId", total, maxLv))
}

// equipmentMaterials resolves and checks material equipment (not the base, not locked, not in a party).
func (s *Server) equipmentMaterials(u *store.User, base store.Record, pids []int64) ([]store.Record, []row, bool) {
	var recs []store.Record
	var rows []row
	for _, p := range pids {
		m, mm := s.equipmentByPID(u, p)
		if m == nil || mm == nil || num(m["equipmentUniqueId"]) == num(base["equipmentUniqueId"]) || m["locking"] == true ||
			equipped(u, num(m["equipmentUniqueId"])) {
			return nil, nil, false
		}
		recs, rows = append(recs, m), append(rows, mm)
	}
	return recs, rows, true
}

// equipped reports whether an equipment is in any party slot.
func equipped(u *store.User, euid int) bool {
	for _, p := range u.Records["PartyUserData"] {
		for i := 1; i <= 6; i++ {
			if num(p["weaponEquipmentUniqueId"+strconv.Itoa(i)]) == euid || num(p["armorEquipmentUniqueId"+strconv.Itoa(i)]) == euid {
				return true
			}
		}
	}
	return false
}

func removeEquipment(u *store.User, recs []store.Record) {
	gone := map[int]bool{}
	for _, r := range recs {
		gone[num(r["equipmentUniqueId"])] = true
	}
	enchants := map[int]bool{}
	for _, r := range recs {
		if e := num(r["forgingEnchantUniqueId"]); e != 0 {
			enchants[e] = true
		}
	}
	remove(u, "EquipmentUserData", func(r store.Record) bool { return gone[num(r["equipmentUniqueId"])] })
	remove(u, "EquipmentForgingEnchantUserData", func(r store.Record) bool { return enchants[num(r["enchantUniqueId"])] })
}

// compositeExp is what materials give: EquipmentRarity.compositeObtainedExperiecne × the Succeed
// result's experienceRate / 10000 (EquipmentUserData.predictCompositeResult 0x12A62BC).
func (s *Server) compositeExp(mats []row) (exp, money int) {
	rate := 10000
	if r := s.byID("EquipmentCompositeResult", equipmentCompositeSucceed); r != nil {
		rate = num(r["experienceRate"])
	}
	for _, mm := range mats {
		if r := s.byID("EquipmentRarity", num(mm["equipmentRarityId"])); r != nil {
			exp += num(r["compositeObtainedExperiecne"]) * rate / 10000
			money += num(r["compositeConsumedGameMoneyCount"])
		}
	}
	return
}

// EquipmentComposite {basePersonalEquipmentId, materialPersonalEquipmentIds}: materials are consumed
// for experience. Reply {result: EquipmentCompositeResult} (always Succeed; GreatSucceed has rate 0).
func handleEquipmentComposite(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	basePID, _ := msgpack.Int(func() any { v, _ := c.req.Get("basePersonalEquipmentId"); return v }())
	matPIDs := c.pids("materialPersonalEquipmentIds")
	code = s.update(c, func() int {
		base, bm := s.equipmentByPID(u, basePID)
		if base == nil || bm == nil {
			return ErrEquipmentNotExists
		}
		mats, mrows, ok := s.equipmentMaterials(u, base, matPIDs)
		if !ok || len(mats) == 0 {
			return ErrEquipmentCompositeConditionNg
		}
		exp, money := s.compositeExp(mrows)
		if !addGameMoney(u, -int64(money)) {
			return ErrEquipmentCompositePriceShortage
		}
		removeEquipment(u, mats)
		old := num(base["equipmentLevelId"])
		s.addEquipmentExp(base, bm, exp)
		c.note = fmt.Sprintf("equipment %d +%d exp (level %d -> %d), %d materials, money -%d",
			num(base["equipmentUniqueId"]), exp, old, num(base["equipmentLevelId"]), len(mats), money)
		s.countDaily(u, "equipmentEnhancementCount", 1, s.cfg.Now())
		return ErrNone
	})
	if code != ErrNone {
		return nil, code
	}
	return msgpack.Map{{Key: "result", Value: equipmentCompositeSucceed}}, ErrNone
}

// EquipmentLimitBreak {basePersonalEquipmentId, materialPersonalEquipmentIds}: same-equipment
// materials add one limit break each (max 4, +5 max level each) and their composite experience;
// costs the base rarity's limitBreakNeedGameMoneyCount per material.
func handleEquipmentLimitBreak(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	basePID, _ := msgpack.Int(func() any { v, _ := c.req.Get("basePersonalEquipmentId"); return v }())
	matPIDs := c.pids("materialPersonalEquipmentIds")
	code = s.update(c, func() int {
		base, bm := s.equipmentByPID(u, basePID)
		if base == nil || bm == nil {
			return ErrEquipmentNotExists
		}
		mats, mrows, ok := s.equipmentMaterials(u, base, matPIDs)
		if !ok || len(mats) == 0 {
			return ErrEquipmentLimitBreakConditionNg
		}
		for _, m := range mats {
			if num(m["equipmentId"]) != num(base["equipmentId"]) {
				return ErrEquipmentLimitBreakConditionNg
			}
		}
		money := 0
		if r := s.byID("EquipmentRarity", num(bm["equipmentRarityId"])); r != nil {
			money = num(r["limitBreakNeedGameMoneyCount"]) * len(mats)
		}
		if !addGameMoney(u, -int64(money)) {
			return ErrEquipmentLimitBreakPriceShortage
		}
		exp, _ := s.compositeExp(mrows)
		removeEquipment(u, mats)
		old := num(base["limitBreakCount"])
		base["limitBreakCount"] = min(equipmentLimitBreakMax, old+len(mats))
		s.addEquipmentExp(base, bm, exp)
		c.note = fmt.Sprintf("equipment %d limit break %d -> %d, +%d exp, money -%d",
			num(base["equipmentUniqueId"]), old, num(base["limitBreakCount"]), exp, money)
		s.countDaily(u, "equipmentEnhancementCount", 1, s.cfg.Now())
		return ErrNone
	})
	if code != ErrNone {
		return nil, code
	}
	return msgpack.Map{{Key: "result", Value: equipmentCompositeSucceed}}, ErrNone
}

// EquipmentSell {personalEquipmentIds}: EquipmentSale.obtainedGameMoneyCount by the rarity's sale
// group and the limit break count.
func handleEquipmentSell(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	pids := c.pids("personalEquipmentIds")
	return msgpack.Map{}, s.update(c, func() int {
		var recs []store.Record
		money := 0
		for _, p := range pids {
			r, em := s.equipmentByPID(u, p)
			if r == nil || em == nil || r["locking"] == true || equipped(u, num(r["equipmentUniqueId"])) {
				return ErrEquipmentSellConditionNg
			}
			if rr := s.byID("EquipmentRarity", num(em["equipmentRarityId"])); rr != nil {
				for _, sale := range s.where("EquipmentSale", "equipmentSaleGroupId", num(rr["equipmentSaleGroupId"])) {
					if num(sale["limitBreakCount"]) == num(r["limitBreakCount"]) {
						money += num(sale["obtainedGameMoneyCount"])
					}
				}
			}
			recs = append(recs, r)
		}
		removeEquipment(u, recs)
		addGameMoney(u, int64(money))
		c.note = fmt.Sprintf("sold %d, money +%d", len(recs), money)
		return ErrNone
	})
}

// EquipmentLockChange {personalEquipmentId, locking}.
func handleEquipmentLockChange(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	v, _ := c.req.Get("personalEquipmentId")
	pid, _ := msgpack.Int(v)
	lock, _ := c.req.Get("locking")
	return msgpack.Map{}, s.update(c, func() int {
		r, _ := s.equipmentByPID(u, pid)
		if r == nil {
			return ErrEquipmentNotExists
		}
		r["locking"] = lock == true
		return ErrNone
	})
}

// ApPotionUse {apPotionId, useCount}: ApPotion.recoveryAp each; may go over the maximum (as the
// item text says), up to AP_LIMIT.
func handleApPotionUse(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("apPotionId")
	n, ok := c.int("useCount")
	if !ok || n <= 0 {
		n = 1
	}
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		p := s.byID("ApPotion", id)
		if p == nil || having(u, "ApPotionUserData", "apPotionId", id) < n {
			return ErrApPotionNotExists
		}
		addCount(u, "ApPotionUserData", "apPotionUniqueId", "apPotionId", id, -n)
		o := owner(u)
		ap := s.nowAp(o, now)
		s.setAp(o, ap+num(p["recoveryAp"])*n, now)
		c.note = fmt.Sprintf("AP %d -> %d", ap, num(o["ap"]))
		return ErrNone
	})
}

// handlePotentialOpenListFetch serves the opened potential nodes of the requested units.
// The client sends it with the built-in token and no loginSessionToken: the original server
// had globally unique unitUniqueIds, ours are per owner, so unitOwner picks the owner.
func handlePotentialOpenListFetch(s *Server, c *call) (any, int) {
	ids := c.ints("unitUniqueIds")
	u := c.user
	if u == nil {
		u = s.unitOwner(c, ids)
	}
	want := map[int]bool{}
	for _, id := range ids {
		want[id] = true
	}
	rows := []any{}
	if u != nil {
		for _, r := range u.Records["PotentialOpenUserData"] {
			if want[num(r["unitUniqueId"])] {
				rows = append(rows, s.schemas.Row("PotentialOpenUserData", r))
			}
		}
		c.note = fmt.Sprintf("owner %d, %d nodes", u.OwnerUniqueID, len(rows))
	} else {
		c.note = "no owner holds all of these units"
	}
	return msgpack.Map{{Key: "header", Value: s.schemas.Header("PotentialOpenUserData")},
		{Key: "datas", Value: rows}}, ErrNone
}

// callerOf guesses who sent a call without a session: the owner of the latest signed-in call from the
// same address, else of the latest one at all (nil: none yet).
func (s *Server) callerOf(c *call) *store.User {
	if c.user != nil {
		return c.user
	}
	if u, ok := s.lastByIP.Load(clientIP(c.r)); ok {
		return u.(*store.User)
	}
	return s.lastUser.Load()
}

// otherRow is owner's row r (id field key) for a reply that shows other players' data. The client keeps such
// rows together with the player's own by that id alone, and ours count from 1 for every account: unchanged,
// another player's row would replace the player's own. The caller's own rows keep their id.
func otherRow(caller, owner *store.User, r store.Record, key string) store.Record {
	if owner == caller {
		return r
	}
	r = maps.Clone(r)
	r[key] = owner.OwnerUniqueID*1000 + num(r[key])
	return r
}

// unitOwner finds the owner of unitUniqueIds for an unauthenticated call: among the owners
// holding every id, the likely caller (callerOf), else the only candidate.
func (s *Server) unitOwner(c *call, ids []int) *store.User {
	var cands []*store.User
	for _, u := range s.store.Users() {
		have := map[int]bool{}
		for _, r := range u.Records["UnitUserData"] {
			have[num(r["unitUniqueId"])] = true
		}
		ok := true
		for _, id := range ids {
			ok = ok && have[id]
		}
		if ok {
			cands = append(cands, u)
		}
	}
	last := s.callerOf(c)
	for _, u := range cands {
		if u == last {
			return u
		}
	}
	if len(cands) == 1 {
		return cands[0]
	}
	return nil
}

// UnitLevelBreakGrow {unitUniqueId, newLevelBreakCount} (v1.23.0): raises the unit's level cap by
// LevelBreakBasicSettings.maxLevelOnePlus per break (maxUnitLevel). The client allows a break while
// levelBreakCount < breakCountMax (UnitScene.setSelectUnitParam; no level requirement), and the
// select popup can do several at once: the price is every LevelBreakPrice row of the unit's
// levelBreakPriceGroupId with old < breakCount <= new (getDatasInRange). The task refetches the
// unit list and the price kinds' lists, then waits for levelBreakCount >= new (judgeGrowthDone).
func handleUnitLevelBreakGrow(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	uid, _ := c.int("unitUniqueId")
	want, _ := c.int("newLevelBreakCount")
	return msgpack.Map{}, s.update(c, func() int {
		unit, um := s.unitRecord(u, uid)
		if unit == nil || um == nil {
			return ErrUnitNotExists
		}
		old, maxCount := num(unit["levelBreakCount"]), 0
		if lb := s.byID("LevelBreakBasicSettings", levelBreakSettingsCommon); lb != nil {
			maxCount = num(lb["breakCountMax"])
		}
		if want <= old || want > maxCount {
			c.note = fmt.Sprintf("level break %d -> %d (max %d)", old, want, maxCount)
			return ErrUnitLevelBreakGrowConditionNg
		}
		var rows []row
		for _, p := range s.where("LevelBreakPrice", "breakPriceGroupId", num(um["levelBreakPriceGroupId"])) {
			if bc := num(p["breakCount"]); bc > old && bc <= want {
				rows = append(rows, p)
			}
		}
		if !s.payAll(u, costRows(rows)) {
			return ErrUnitLevelBreakGrowPriceShortage
		}
		unit["levelBreakCount"] = want
		c.note = fmt.Sprintf("unit %d level break %d -> %d, max level %d", uid, old, want, s.maxUnitLevel(unit))
		return ErrNone
	})
}
