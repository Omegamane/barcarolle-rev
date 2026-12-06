package server

// Onmyo skills (Phase 6): party-wide passive skills, opened and levelled with 月の証 (exchange
// item 4), the element spheres (5–9), runes and money. Parties hold up to three
// (PartyOrganize onmyoSkillUniqueIds); battles read them from the party record because the battle
// session's partyOnmyoSkillEntryJson stays empty (BattleSessionUserData.getPartyOnmyoSkillSlotInfos).
//
// OnmyoSkillOpen {onmyoSkillId} and OnmyoSkillGrow {onmyoSkillUniqueId, newLevelId} have empty
// success handlers. Each task refetches a fixed list, then the price kinds' lists, and waits for
// the record (open: OnmyoSkillUserData of that skill exists; grow: levelId >= newLevelId).
// OnmyoSkillListFetch is generic (OnmyoSkillUserData).
//
// Client rules copied here:
//   - OnmyoSkillGrowthMasterDataMap.collectUserInfoRefreshTargetsAtGrowth (0x1100874): growing
//     from level a to b pays the OnmyoBoostPrice group (OnmyoSkillGrowth.priceGroupId) of every
//     level a+1..b, so a grow can skip levels and pays for each. Opening is a growth from 0 to the
//     new record's level (collectUserInfoRefreshTargetsAtOpen); the screen offers it when level 1's
//     price is affordable (UIOnmyoUtility.isSkillLevelUp with level 1), so a skill opens at level 1.
//   - OnmyoSkillEnhanceScene.updateOnmyoSkillCardOptionParameter (0x10f8aec): a closed skill is
//     locked while OnmyoSkillRank.requiredOpenCount (of OnmyoSkill.rankId) > the number of opened
//     skills (OnmyoSkillUserDataMap.getOpenCount = the owner's records).
//   - Max level: the highest OnmyoSkillGrowth.levelId of the skill (getMaxLevel): 10 for rank 1,
//     25 for rank 2.
//
// Not checked: UIOnmyoUtility.isOnmyoEnhanceOpen (the screen opens once a 月の証 record exists);
// level 1 costs a 月の証 anyway.

import (
	"fmt"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrOnmyoSkillNotExists         = 21013
	ErrOnmyoSkillOpenConditionNg   = 47000
	ErrOnmyoSkillOpenPriceShortage = 47001
	ErrOnmyoSkillGrowConditionNg   = 47100
	ErrOnmyoSkillGrowPriceShortage = 47101
	onmyoSkillOpenLevel            = 1
)

func init() {
	handlers["OnmyoSkillOpen"] = handleOnmyoSkillOpen
	handlers["OnmyoSkillGrow"] = handleOnmyoSkillGrow
}

// onmyoGrowth returns the OnmyoSkillGrowth row of a skill at a level.
func (s *Server) onmyoGrowth(skillID, level int) row {
	for _, g := range s.where("OnmyoSkillGrowth", "onmyoSkillId", skillID) {
		if num(g["levelId"]) == level {
			return g
		}
	}
	return nil
}

// onmyoMaxLevel is OnmyoSkillGrowthMasterDataMap.getMaxLevel.
func (s *Server) onmyoMaxLevel(skillID int) int {
	m := 0
	for _, g := range s.where("OnmyoSkillGrowth", "onmyoSkillId", skillID) {
		m = max(m, num(g["levelId"]))
	}
	return m
}

// onmyoCost is the price of growing a skill from level from to level to (from+1..to). ok is
// false if a level in between has no growth row.
func (s *Server) onmyoCost(skillID, from, to int) (costs []cost, ok bool) {
	for lv := from + 1; lv <= to; lv++ {
		g := s.onmyoGrowth(skillID, lv)
		if g == nil {
			return nil, false
		}
		costs = append(costs, costRows(s.where("OnmyoBoostPrice", "onmyoBoostPriceGroupId", num(g["priceGroupId"])))...)
	}
	return costs, true
}

func handleOnmyoSkillOpen(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("onmyoSkillId")
	return msgpack.Map{}, s.update(c, func() int {
		sk := s.byID("OnmyoSkill", id)
		if sk == nil || find(u, "OnmyoSkillUserData", "onmyoSkillId", id) != nil {
			c.note = fmt.Sprintf("onmyo skill %d unknown or already open", id)
			return ErrOnmyoSkillOpenConditionNg
		}
		opened := len(u.Records["OnmyoSkillUserData"])
		if rk := s.byID("OnmyoSkillRank", num(sk["rankId"])); rk == nil || num(rk["requiredOpenCount"]) > opened {
			c.note = fmt.Sprintf("onmyo skill %d: rank %d locked with %d open", id, num(sk["rankId"]), opened)
			return ErrOnmyoSkillOpenConditionNg
		}
		costs, ok := s.onmyoCost(id, 0, onmyoSkillOpenLevel)
		if !ok {
			return ErrOnmyoSkillOpenConditionNg
		}
		if !s.payAll(u, costs) {
			return ErrOnmyoSkillOpenPriceShortage
		}
		u.Add("OnmyoSkillUserData", store.Record{"onmyoSkillUniqueId": u.NewID("OnmyoSkillUserData"),
			"ownerUniqueId": u.OwnerUniqueID, "onmyoSkillId": id, "levelId": onmyoSkillOpenLevel})
		c.note = fmt.Sprintf("onmyo skill %d opened (%d open)", id, opened+1)
		return ErrNone
	})
}

func handleOnmyoSkillGrow(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	uid, _ := c.int("onmyoSkillUniqueId")
	want, _ := c.int("newLevelId")
	return msgpack.Map{}, s.update(c, func() int {
		r := find(u, "OnmyoSkillUserData", "onmyoSkillUniqueId", uid)
		if r == nil {
			return ErrOnmyoSkillNotExists
		}
		id, old := num(r["onmyoSkillId"]), num(r["levelId"])
		if want <= old || want > s.onmyoMaxLevel(id) {
			c.note = fmt.Sprintf("onmyo skill %d level %d -> %d (max %d)", id, old, want, s.onmyoMaxLevel(id))
			return ErrOnmyoSkillGrowConditionNg
		}
		costs, ok := s.onmyoCost(id, old, want)
		if !ok {
			return ErrOnmyoSkillGrowConditionNg
		}
		if !s.payAll(u, costs) {
			return ErrOnmyoSkillGrowPriceShortage
		}
		r["levelId"] = want
		c.note = fmt.Sprintf("onmyo skill %d level %d -> %d", id, old, want)
		return ErrNone
	})
}
