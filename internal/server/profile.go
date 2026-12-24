package server

// Profile (Phase 5, milestone 6). Each change edits OwnerUserData; the tasks refetch OwnerInfo
// (UserNameChange also OwnerRecordInfo). Every failure handler returns ErrorShowOnly.
//
// UserIconChange {userIconKind, userIconId}: the icons the client offers
// (UserIconHavingUtility 0x1da53b4..): Unit (2) = unitId of an owned unit, UnitCoreLevelMax (4)
// = unitId of an owned unit at CoreLevelBasicSettings.maxCoreLevelId, Event (6) = iconId of an
// owned EventUserIcon. AliasChange and MyPageBackgroundChange send the record's unique id;
// OwnerUserData keeps selectedAliasId (the alias id) and selectedMyPageBackgroundUniqueId.
//
// UnitCharacterRankRecalculation {characterIds}: the client sends it for the characters whose
// stored rank differs from UnitCharacterUtility.calculateCharacterRank
// (collectCharacterRankSynchronizationTarget), e.g. right after login. characterRank copies that
// function exactly.

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrMyPageBackgroundNotExists      = 21008
	ErrAliasNotExists                 = 21014
	ErrUserIconChangeConditionNg      = 26000
	ErrUserNameChangeConditionNg      = 26100
	ErrUserCommentChangeConditionNg   = 26200
	userNameLengthMax                 = 12 // OwnerConst.USER_NAME_LENGTH_MAX
	userCommentLengthMax              = 70 // OwnerConst.USER_COMMENT_LENGTH_MAX
	userIconKindUnit                  = 2
	userIconKindUnitCoreLevelMax      = 4
	userIconKindEvent                 = 6
	coreGrowthStatusCharacterRankPlus = 6 // CoreLevelGrowth.statusKind that raises the character rank
)

func init() {
	handlers["UserNameChange"] = handleUserNameChange
	handlers["UserCommentChange"] = handleUserCommentChange
	handlers["UserIconChange"] = handleUserIconChange
	handlers["AliasChange"] = handleAliasChange
	handlers["MyPageBackgroundChange"] = handleMyPageBackgroundChange
	handlers["UnitCharacterRankRecalculation"] = handleUnitCharacterRankRecalculation
}

func handleUserNameChange(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	name := strings.TrimSpace(c.str("userName"))
	if name == "" || utf8.RuneCountInString(name) > userNameLengthMax {
		c.note = fmt.Sprintf("name %q", name)
		return nil, ErrUserNameChangeConditionNg
	}
	return msgpack.Map{}, s.update(c, func() int {
		owner(u)["userName"] = name
		rec := ownerRecord(u)
		rec["userNameChangeCount"] = num(rec["userNameChangeCount"]) + 1
		c.note = fmt.Sprintf("name %q", name)
		return ErrNone
	})
}

func handleUserCommentChange(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	comment := c.str("comment")
	if utf8.RuneCountInString(comment) > userCommentLengthMax {
		return nil, ErrUserCommentChangeConditionNg
	}
	return msgpack.Map{}, s.update(c, func() int {
		owner(u)["comment"] = comment
		c.note = fmt.Sprintf("comment %q", comment)
		return ErrNone
	})
}

func handleUserIconChange(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	kind, _ := c.int("userIconKind")
	id, _ := c.int("userIconId")
	ok := false
	switch kind {
	case userIconKindUnit:
		ok = find(u, "UnitUserData", "unitId", id) != nil
	case userIconKindUnitCoreLevelMax:
		maxCore := 0
		if rs := s.rows("CoreLevelBasicSettings"); len(rs) > 0 { // getCommonData
			maxCore = num(rs[0]["maxCoreLevelId"])
		}
		unit := find(u, "UnitUserData", "unitId", id)
		ok = unit != nil && maxCore > 0 && num(unit["coreLevelId"]) >= maxCore
	case userIconKindEvent:
		ok = find(u, "EventUserIconUserData", "iconId", id) != nil
	}
	if !ok {
		c.note = fmt.Sprintf("icon %d:%d not owned", kind, id)
		return nil, ErrUserIconChangeConditionNg
	}
	return msgpack.Map{}, s.update(c, func() int {
		o := owner(u)
		o["userIconKind"], o["userIconId"] = kind, id
		c.note = fmt.Sprintf("icon %d:%d", kind, id)
		return ErrNone
	})
}

// AliasChange {aliasUniqueId}: 0 takes the alias off.
func handleAliasChange(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	uid, _ := c.int("aliasUniqueId")
	aliasID := 0
	if uid != 0 {
		r := find(u, "AliasUserData", "aliasUniqueId", uid)
		if r == nil {
			return nil, ErrAliasNotExists
		}
		aliasID = num(r["aliasId"])
	}
	return msgpack.Map{}, s.update(c, func() int {
		owner(u)["selectedAliasId"] = aliasID
		c.note = fmt.Sprintf("alias %d", aliasID)
		return ErrNone
	})
}

func handleMyPageBackgroundChange(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	uid, _ := c.int("myPageBackgroundUniqueId")
	r := find(u, "MyPageBackgroundUserData", "myPageBackgroundUniqueId", uid)
	if r == nil {
		return nil, ErrMyPageBackgroundNotExists
	}
	return msgpack.Map{}, s.update(c, func() int {
		owner(u)["selectedMyPageBackgroundUniqueId"] = uid
		c.note = fmt.Sprintf("background %d", num(r["myPageBackgroundId"]))
		return ErrNone
	})
}

func handleUnitCharacterRankRecalculation(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	v, _ := c.req.Get("characterIds")
	ids, _ := v.([]any)
	return msgpack.Map{}, s.update(c, func() int {
		var changes []string
		for _, x := range ids {
			ch := num(x)
			if r := find(u, "UnitCharacterUserData", "characterId", ch); r != nil {
				old, rank := num(r["characterRank"]), s.characterRank(u, ch)
				r["characterRank"] = rank
				changes = append(changes, fmt.Sprintf("%d:%d→%d", ch, old, rank))
			}
		}
		c.note = strings.Join(changes, " ")
		return ErrNone
	})
}

// characterRank is UnitCharacterUtility.calculateCharacterRank (0x1f5bd94): for each Unit of
// the character, the player's unit of that id adds
//   - calculateCharacterRankUpCountByOneUnitCoreLevel: Σ statusValue1 of its CoreLevelGrowth
//     rows with statusKind 6, core levels 1..coreLevelId;
//   - calculateCharacterRankUpCountByOneUnitLevel: Σ UnitLevel.characterRankPlus in table order
//     up to the first level above unitLevelId;
//
// plus calculateCharacterRankUpCountByCooking: Σ CookingLevelBonus.characterRankPlus of the
// CookingCharacter's levelBonusGroupId, cooking levels 1..cookingLevel. A fresh unit gives 0.
func (s *Server) characterRank(u *store.User, characterID int) int {
	rank := 0
	for _, um := range s.where("Unit", "characterId", characterID) {
		unit := find(u, "UnitUserData", "unitId", num(um["unitId"]))
		if unit == nil {
			continue
		}
		core := num(unit["coreLevelId"])
		for _, g := range s.where("CoreLevelGrowth", "growthGroupId", num(um["coreLevelGrowthGroupId"])) {
			if l := num(g["coreLevelId"]); l >= 1 && l <= core && num(g["statusKind"]) == coreGrowthStatusCharacterRankPlus {
				rank += num(g["statusValue1"])
			}
		}
		lv := num(unit["unitLevelId"])
		for _, l := range s.rows("UnitLevel") {
			if num(l["unitLevelId"]) > lv {
				break
			}
			rank += num(l["characterRankPlus"])
		}
	}
	if cc := s.byID("CookingCharacter", characterID); cc != nil {
		if ch := find(u, "CookingCharacterUserData", "characterId", characterID); ch != nil {
			for _, b := range s.where("CookingLevelBonus", "bonusGroupId", num(cc["levelBonusGroupId"])) {
				if l := num(b["cookingLevel"]); l >= 1 && l <= num(ch["cookingLevel"]) {
					rank += num(b["characterRankPlus"])
				}
			}
		}
	}
	return rank
}

// refreshCharacterRank stores the rank of the character a unit belongs to after that unit grew
// (the client refetches UnitCharacterList then, and would otherwise only correct it at login).
func (s *Server) refreshCharacterRank(u *store.User, unitID int) {
	um := s.byID("Unit", unitID)
	if um == nil {
		return
	}
	ch := num(um["characterId"])
	if r := find(u, "UnitCharacterUserData", "characterId", ch); r != nil {
		r["characterRank"] = s.characterRank(u, ch)
	}
}
