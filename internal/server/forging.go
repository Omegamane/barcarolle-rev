package server

// Forging (鍛造/tanzo, Phase 6): analyze data chips into recipes, then enchant a recipe's skills
// onto a weapon or armor. Opens with mission 4001 (main chapter 1, checked by the client).
//
// Records:
//   - ForgingPersonalUserData (one): skillEnchantedCount, recipeObtainedCount. Created by
//     ForgingEntry, which the client sends while the fetched record is not enabled (primary key 0;
//     ForgingEntryTask.judgeEntryDone), so ForgingPersonalInfoFetch answers an all-zero record
//     until then (same trap as expedition: the generic default would have a key).
//   - ForgingRecipeUserData: rarityId, skillId1..3, enchantableTarget (1 weapon, 2 armor),
//     remainingUseableCount, originSlateId, acquiredTime, locking, obtainedNumber.
//   - EquipmentForgingEnchantUserData + EquipmentUserData.forgingEnchantUniqueId: the skills on a
//     piece of equipment (served by EquipmentListFetch's enchant lists, misc.go).
//
// Endpoints and what the client waits for:
//   - ForgingSlateAnalyze {slateIds} -> {recipeUniqueIds}: one recipe per entry (a slate id repeats
//     to analyze several chips of a kind); each costs one ForgingSlate.linkedExchangeItemId (the
//     未解析データチップ 1001-1005). Refetches ExchangeItemList, ForgingPersonalInfo, ForgingRecipeList.
//   - ForgingSkillEnchant {personalEquipmentId, recipeUniqueId}: done when the recipe's
//     remainingUseableCount dropped (judgeEnchantDone; a used-up recipe is deleted). Refetches
//     EquipmentList, ForgingRecipeList, ForgingPersonalInfo.
//   - ForgingRecipeSell {recipeUniqueIds}: done when the recipes are gone; ForgingRecipeSale money.
//   - ForgingRecipeLockChange {recipeUniqueId, locking}: done when locking matches.
//
// Recipe draw (server-side in the original, rebuilt from the tables): rarity by the slate's
// ForgingSlateAnalysisTable star1..5 weights; skill count by the rarity's
// ForgingSkillSlotLotteryTable skillCount1..3 weights; skills by ForgingSkillLottery of the rarity's
// skillLotteryGroupId (weighted, no repeats: an assumption); target by
// ForgingEnchantableTargetLottery; uses between ForgingBasicSettings.useableCountMin..Max (1..1).
// Enchant needs the equipment kind to match the target and limitBreakCount >=
// ForgingRecipeRarity.requiredLimitBreakCount (0..4 for ★1..★5); it replaces earlier skills.

import (
	"fmt"
	"maps"
	mrand "math/rand/v2"
	"slices"
	"strconv"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrForgingSlateAnalyzeConditionNg = 49100
	ErrForgingRecipeHavingLimit       = 49101
	ErrForgingSlateShortage           = 49102
	ErrForgingSkillEnchantConditionNg = 49110
	ErrForgingRecipeSellConditionNg   = 49120
	ErrForgingRecipeLockConditionNg   = 49130

	forgingSkillSlots = 3
)

func init() {
	handlers["ForgingPersonalInfoFetch"] = handleForgingPersonalInfoFetch
	handlers["ForgingEntry"] = handleForgingEntry
	handlers["ForgingSlateAnalyze"] = handleForgingSlateAnalyze
	handlers["ForgingSkillEnchant"] = handleForgingSkillEnchant
	handlers["ForgingRecipeSell"] = handleForgingRecipeSell
	handlers["ForgingRecipeLockChange"] = handleForgingRecipeLockChange
}

func forgingPersonal(u *store.User) store.Record { return u.First("ForgingPersonalUserData") }

// forgingEnter creates the personal record if it is missing. The actions call it too: a client
// whose cache still holds a record from before this server (the generic reply gave the key the
// owner id) never sends ForgingEntry, and analyzing failed with 49100 (seen 2026-12-06).
func forgingEnter(u *store.User) (store.Record, bool) {
	if p := forgingPersonal(u); p != nil {
		return p, false
	}
	p := store.Record{"personalUniqueId": u.NewID("ForgingPersonalUserData"), "ownerUniqueId": u.OwnerUniqueID,
		"skillEnchantedCount": 0, "recipeObtainedCount": 0}
	u.Add("ForgingPersonalUserData", p)
	return p, true
}

// weighted picks an index by weight (-1 if every weight is 0).
func weighted(rng *mrand.Rand, weights []int) int {
	total := 0
	for _, w := range weights {
		total += max(w, 0)
	}
	if total == 0 {
		return -1
	}
	pick := rng.IntN(total)
	for i, w := range weights {
		if pick -= max(w, 0); pick < 0 {
			return i
		}
	}
	return -1
}

// forgingRecipe draws one recipe from a slate (nil if the tables don't allow one).
func (s *Server) forgingRecipe(u *store.User, slate row, now int64, rng *mrand.Rand) store.Record {
	at := s.byID("ForgingSlateAnalysisTable", num(slate["analysisTableId"]))
	if at == nil {
		return nil
	}
	var ws []int
	for i := 1; i <= 5; i++ {
		ws = append(ws, num(at["star"+strconv.Itoa(i)+"RecipeWeight"]))
	}
	rarity := weighted(rng, ws) + 1
	rr := s.byID("ForgingRecipeRarity", rarity)
	if rr == nil {
		return nil
	}
	count := 1
	if st := s.byID("ForgingSkillSlotLotteryTable", num(rr["skillSlotLotteryTableId"])); st != nil {
		ws = ws[:0]
		for i := 1; i <= forgingSkillSlots; i++ {
			ws = append(ws, num(st["skillCount"+strconv.Itoa(i)+"Weight"]))
		}
		count = max(weighted(rng, ws)+1, 1)
	}
	pool := slices.Clone(s.where("ForgingSkillLottery", "lotteryGroupId", num(rr["skillLotteryGroupId"])))
	var skills []int
	for len(skills) < count && len(pool) > 0 {
		ws = ws[:0]
		for _, l := range pool {
			ws = append(ws, num(l["weight"]))
		}
		i := weighted(rng, ws)
		if i < 0 {
			break
		}
		skills = append(skills, num(pool[i]["skillId"]))
		pool = slices.Delete(pool, i, i+1)
	}
	if len(skills) == 0 {
		return nil
	}
	target := equipmentKindWeapon
	if tl := s.rows("ForgingEnchantableTargetLottery"); len(tl) > 0 {
		ws = ws[:0]
		for _, l := range tl {
			ws = append(ws, num(l["weight"]))
		}
		if i := weighted(rng, ws); i >= 0 {
			target = num(tl[i]["enchantableTarget"])
		}
	}
	bs := s.byID("ForgingBasicSettings", 1)
	lo, hi := max(num(bs["useableCountMin"]), 1), max(num(bs["useableCountMax"]), 1)
	uses := lo + rng.IntN(max(hi-lo, 0)+1)
	p := forgingPersonal(u)
	number := num(p["recipeObtainedCount"]) + 1
	p["recipeObtainedCount"] = number
	r := store.Record{"recipeUniqueId": u.NewID("ForgingRecipeUserData"), "ownerUniqueId": u.OwnerUniqueID,
		"rarityId": rarity, "enchantableTarget": target, "remainingUseableCount": uses,
		"originSlateId": num(slate["slateId"]), "acquiredTime": float64(now), "locking": false, "obtainedNumber": number}
	setSlots(r, "skillId", skills, forgingSkillSlots)
	u.Add("ForgingRecipeUserData", r)
	return r
}

func handleForgingPersonalInfoFetch(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	p := store.Record{} // not entered yet: primary key 0, so the client sends ForgingEntry
	s.update(c, func() int {
		if r := forgingPersonal(u); r != nil {
			p = maps.Clone(r) // the reply is encoded after the store lock is released
		}
		return ErrNone
	})
	if len(p) == 0 {
		c.note = "not entered"
	}
	return msgpack.Map{{Key: "data", Value: s.schemas.Map("ForgingPersonalUserData", p)}}, ErrNone
}

func handleForgingEntry(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	return msgpack.Map{}, s.update(c, func() int {
		if _, created := forgingEnter(u); created {
			c.note = "entered"
		} else {
			c.note = "already entered"
		}
		return ErrNone
	})
}

func handleForgingSlateAnalyze(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	ids := c.ints("slateIds")
	now := s.cfg.Now().Unix()
	var got []any
	code = s.update(c, func() int {
		if len(ids) == 0 {
			return ErrForgingSlateAnalyzeConditionNg
		}
		if _, created := forgingEnter(u); created {
			c.note = "entered (no ForgingEntry); "
		}
		limit := num(s.byID("ForgingBasicSettings", 1)["recipeHavingCountLimit"])
		if limit > 0 && len(u.Records["ForgingRecipeUserData"])+len(ids) > limit {
			c.note = fmt.Sprintf("%d recipes + %d over %d", len(u.Records["ForgingRecipeUserData"]), len(ids), limit)
			return ErrForgingRecipeHavingLimit
		}
		var costs []cost
		for _, id := range ids {
			sl := s.byID("ForgingSlate", id)
			if sl == nil {
				return ErrForgingSlateAnalyzeConditionNg
			}
			costs = append(costs, cost{priceExchangeItem, num(sl["linkedExchangeItemId"]), 1})
		}
		if !s.payAll(u, costs) {
			return ErrForgingSlateShortage
		}
		rng := mrand.New(mrand.NewPCG(mrand.Uint64(), mrand.Uint64()))
		var notes []string
		for _, id := range ids {
			r := s.forgingRecipe(u, s.byID("ForgingSlate", id), now, rng)
			if r == nil {
				continue
			}
			got = append(got, int64(num(r["recipeUniqueId"])))
			notes = append(notes, fmt.Sprintf("★%d t%d %v", num(r["rarityId"]), num(r["enchantableTarget"]),
				[]int{num(r["skillId1"]), num(r["skillId2"]), num(r["skillId3"])}))
		}
		c.note += fmt.Sprintf("slates %v: %v", ids, notes)
		return ErrNone
	})
	if got == nil {
		got = []any{}
	}
	return msgpack.Map{{Key: "recipeUniqueIds", Value: got}}, code
}

func handleForgingSkillEnchant(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	v, _ := c.req.Get("personalEquipmentId")
	pid, _ := msgpack.Int(v)
	rid, _ := c.int("recipeUniqueId")
	return msgpack.Map{}, s.update(c, func() int {
		p, _ := forgingEnter(u)
		rec := find(u, "ForgingRecipeUserData", "recipeUniqueId", rid)
		eq, em := s.equipmentByPID(u, pid)
		if rec == nil || eq == nil || em == nil || num(rec["remainingUseableCount"]) < 1 {
			c.note = fmt.Sprintf("recipe %d / equipment %d missing", rid, pid)
			return ErrForgingSkillEnchantConditionNg
		}
		rr := s.byID("ForgingRecipeRarity", num(rec["rarityId"]))
		if num(em["equipmentKind"]) != num(rec["enchantableTarget"]) || rr == nil ||
			num(eq["limitBreakCount"]) < num(rr["requiredLimitBreakCount"]) {
			c.note = fmt.Sprintf("equipment kind %d / limit break %d does not fit recipe target %d ★%d",
				num(em["equipmentKind"]), num(eq["limitBreakCount"]), num(rec["enchantableTarget"]), num(rec["rarityId"]))
			return ErrForgingSkillEnchantConditionNg
		}
		en := find(u, "EquipmentForgingEnchantUserData", "enchantUniqueId", num(eq["forgingEnchantUniqueId"]))
		if en == nil || num(eq["forgingEnchantUniqueId"]) == 0 {
			en = store.Record{"enchantUniqueId": u.NewID("EquipmentForgingEnchantUserData"), "ownerUniqueId": u.OwnerUniqueID}
			u.Add("EquipmentForgingEnchantUserData", en)
			eq["forgingEnchantUniqueId"] = en["enchantUniqueId"]
		}
		en["recipeRarityId"], en["enchantableTarget"] = num(rec["rarityId"]), num(rec["enchantableTarget"])
		for i := 1; i <= forgingSkillSlots; i++ {
			k := "skillId" + strconv.Itoa(i)
			en[k] = num(rec[k])
		}
		left := num(rec["remainingUseableCount"]) - 1
		rec["remainingUseableCount"] = left
		if left <= 0 {
			remove(u, "ForgingRecipeUserData", func(r store.Record) bool { return num(r["recipeUniqueId"]) == rid })
		}
		p["skillEnchantedCount"] = num(p["skillEnchantedCount"]) + 1
		c.note = fmt.Sprintf("equipment %d (%d) enchanted ★%d %v", num(eq["equipmentUniqueId"]), num(eq["equipmentId"]),
			num(en["recipeRarityId"]), []int{num(en["skillId1"]), num(en["skillId2"]), num(en["skillId3"])})
		return ErrNone
	})
}

func handleForgingRecipeSell(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	ids := c.ints("recipeUniqueIds")
	return msgpack.Map{}, s.update(c, func() int {
		money := 0
		for _, id := range ids {
			r := find(u, "ForgingRecipeUserData", "recipeUniqueId", id)
			if r == nil || r["locking"] == true {
				return ErrForgingRecipeSellConditionNg
			}
			if rr := s.byID("ForgingRecipeRarity", num(r["rarityId"])); rr != nil {
				for _, sale := range s.where("ForgingRecipeSale", "saleGroupId", num(rr["saleGroupId"])) {
					if num(sale["enchantableTarget"]) == num(r["enchantableTarget"]) {
						money += num(sale["gameMoneyAmount"])
					}
				}
			}
		}
		remove(u, "ForgingRecipeUserData", func(r store.Record) bool { return slices.Contains(ids, num(r["recipeUniqueId"])) })
		addGameMoney(u, int64(money))
		c.note = fmt.Sprintf("sold %d recipes, money +%d", len(ids), money)
		return ErrNone
	})
}

func handleForgingRecipeLockChange(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("recipeUniqueId")
	lock, _ := c.req.Get("locking")
	return msgpack.Map{}, s.update(c, func() int {
		r := find(u, "ForgingRecipeUserData", "recipeUniqueId", id)
		if r == nil {
			return ErrForgingRecipeLockConditionNg
		}
		r["locking"] = lock == true
		return ErrNone
	})
}
