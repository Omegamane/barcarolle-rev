package server

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

// Cooking (v1.23.0 only). Entering the cooking screen runs CookingEntryTask: it sends
// CookingPersonalEntry unless CookingPersonalUserDataMap.getSelfData exists, then
// CookingCharacterEntry {characterIds} for every playable character without a
// CookingCharacterUserData record, refetches, and stays on the home screen if any is still
// missing.
//
// One play (the server's rules are lost; formulas from the client's CookingCalculationUtility,
// which only the server called, and from what each scene reads):
//
//	CookingMaterialCollect {characterId, placeId}: PlayWaiting -> MaterialSelecting, one play used.
//	    Picked 1..4 from the place's drop groups (main, sub, flavor, then any of the three) at the
//	    character's cooking level + [0, pickedMaterialLevelRange), each high quality at
//	    pickedMaterialHighQualityRate %. Market 1..6: other owners' unexpired listings within
//	    CookingLevelPower.marketMaterialLevelRange of the level, filled up with generated ones sold
//	    by the heroines (cookingSellers): the client leaves out a listing without a seller, and
//	    shows the seller's name, title and icon from OtherOwnerInfoFetch.
//	CookingMenuDecide {main,sub,flavorMaterialSlot}: -> CookingProgressing. CP += income of the unused
//	    picked materials - cost of the used market ones (calculateIncomeCp / calculateCostCp; the
//	    food select screen shows the same sums). Unused picked materials become the owner's market
//	    listings for marketMaterialKeepMinutes; a bought listing leaves its seller's market.
//	CookingMenuComplete: -> ResultShowing. Menu = CookingMenuMasterDataMap.lookUpCompletionMenu
//	    (the character's special menu for the combination, else the common one); experience from
//	    calculateObtainedExperience (first bonus = the character hadn't made the menu yet); level
//	    from CookingLevelGrowth; learned / discovered menus; level bonus characterRankPlus is added
//	    to UnitCharacterUserData.characterRank (the client refetches UnitCharacterList here).
//	CookingLevelUpNotify / CookingDiscoveryBonusNotify: -> LevelUpNotified / DiscoveryBonusNotified.
//	CookingPlayFinish: -> PlayWaiting, slots cleared, doneCount / dailyDoneCount + 1.
//	Cooking{Level,MenuDiscovery}BonusRewardReceive: rewards to the present box (the client refetches it).

// App.AppApiErrorCode (v1.23.0).
const (
	errCookingCharacterEntry        = 50010 // CookingCharacterEntryFailedAtConditionNg
	errCookingMaterialCollect       = 50020
	errCookingMenuDecide            = 50030
	errCookingMenuComplete          = 50040
	errCookingLevelBonusReceive     = 50050
	errCookingDiscoveryBonusReceive = 50060
	errCookingLevelUpNotify         = 50070
	errCookingDiscoveryBonusNotify  = 50080
	errCookingPlayFinish            = 50090
	errCookingMarketMaterialClean   = 50100
	errCookingCharacterSelect       = 50110 // CookingCharacterSelectFailedAtConditionNg
)

// CookingMaterialSlot: Picked1..4 = 1..4, Market1..6 = 101..106. CookingMaterialGenre: 1..3.
const (
	cookingPickedSlots = 4
	cookingMarketSlots = 6
	cookingMarketSlot0 = 100
)

// cookingSellers sell the generated market materials: characterId -> their first unit (icon) and
// their cooking title (Alias). The character id is the seller's ownerUniqueId; players' start at 100001.
var cookingSellers = map[int]struct{ unitID, aliasID int }{
	1: {1, 256}, // Yumiko
	2: {3, 258}, // Amane
	3: {6, 260}, // Michiru
	4: {4, 262}, // Makina
	5: {2, 264}, // Sachi
	6: {5, 266}, // Kazuki
}

// cookingSeller is the OwnerUserData the client shows for a seller of generated materials.
func (s *Server) cookingSeller(id int) store.Record {
	seller, ok := cookingSellers[id]
	ch := s.byID("UnitCharacter", id)
	if !ok || ch == nil {
		return nil
	}
	return store.Record{"ownerUniqueId": id, "userName": ch["shortName"], "userIconKind": userIconKindUnit,
		"userIconId": seller.unitID, "userLevelId": 1, "selectedAliasId": seller.aliasID, "comment": ""}
}

// CookingPlayState: PlayWaiting -> MaterialSelecting -> CookingProgressing -> ResultShowing
// -> LevelUpNotified -> DiscoveryBonusNotified -> (PlayFinish) PlayWaiting.
const (
	cookingNone = iota
	cookingPlayWaiting
	cookingMaterialSelecting
	cookingProgressing
	cookingResultShowing
	cookingLevelUpNotified
	cookingDiscoveryBonusNotified
)

func init() {
	handlers["CookingPersonalEntry"] = handleCookingPersonalEntry
	handlers["CookingPersonalInfoFetch"] = handleCookingPersonalInfoFetch
	handlers["CookingCharacterEntry"] = handleCookingCharacterEntry
	handlers["CookingCharacterSelect"] = handleCookingCharacterSelect
	handlers["CookingMaterialCollect"] = handleCookingMaterialCollect
	handlers["CookingMenuDecide"] = handleCookingMenuDecide
	handlers["CookingMenuComplete"] = handleCookingMenuComplete
	handlers["CookingLevelUpNotify"] = cookingStep(cookingLevelUpNotified, errCookingLevelUpNotify, cookingResultShowing)
	handlers["CookingDiscoveryBonusNotify"] = cookingStep(cookingDiscoveryBonusNotified, errCookingDiscoveryBonusNotify,
		cookingResultShowing, cookingLevelUpNotified)
	handlers["CookingPlayFinish"] = handleCookingPlayFinish
	handlers["CookingMarketMaterialClean"] = handleCookingMarketMaterialClean
	handlers["CookingLevelBonusRewardReceive"] = handleCookingLevelBonusRewardReceive
	handlers["CookingMenuDiscoveryBonusRewardReceive"] = handleCookingMenuDiscoveryBonusRewardReceive
	handlers["OtherOwnerInfoFetch"] = handleOtherOwnerInfoFetch
	handlers["UnitCharacterOtherListFetch"] = handleUnitCharacterOtherListFetch
}

// cookingPersonal returns the user's CookingPersonalUserData, created with
// CookingBasicSettings.initialCp and dailyPlayableCount, and refilled once per game day.
// The last refill day is kept under "lastPlayableDay" (not a client field).
func (s *Server) cookingPersonal(u *store.User, now time.Time) store.Record {
	set := s.byID("CookingBasicSettings", 1)
	day, _, _ := gameDay(now)
	r := u.First("CookingPersonalUserData")
	if r == nil {
		r = store.Record{"personalUniqueId": u.NewID("CookingPersonalUserData"), "ownerUniqueId": u.OwnerUniqueID,
			"cp": num(set["initialCp"]), "discoveryMenuIdCsv": "", "receivedMenuDiscoveryBonusIdCsv": ""}
		u.Add("CookingPersonalUserData", r)
	}
	// CookingTopScene.createView shows "resume cooking" unless playState is PlayWaiting (1): that is
	// the idle state, None (0) leaves the client with a resume button that has nothing to resume.
	if num(r["playState"]) == cookingNone {
		r["playState"] = cookingPlayWaiting
	}
	if int64(toFloat(r["lastPlayableDay"])) != day.Unix() {
		r["playableCount"], r["dailyDoneCount"] = num(set["dailyPlayableCount"]), 0
		r["lastPlayableDay"] = float64(day.Unix())
	}
	return r
}

func handleCookingPersonalEntry(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	return msgpack.Map{}, s.update(c, func() int {
		s.cookingPersonal(u, s.cfg.Now())
		return ErrNone
	})
}

// CookingPersonalInfoFetch: the generic reply, after making sure the record exists (the
// generic default record would pass the client's entry check with 0 CP and 0 plays).
func handleCookingPersonalInfoFetch(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	if code := s.update(c, func() int {
		s.cookingPersonal(u, s.cfg.Now())
		return ErrNone
	}); code != ErrNone {
		return nil, code
	}
	m, note := s.shapeResponse(c.ep, u)
	c.note = note
	return m, ErrNone
}

// CookingCharacterEntry {characterIds}: a level-1 CookingCharacterUserData per CookingCharacter id.
func handleCookingCharacterEntry(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	ids := c.ints("characterIds")
	return msgpack.Map{}, s.update(c, func() int {
		for _, id := range ids {
			if s.byID("CookingCharacter", id) == nil {
				return errCookingCharacterEntry
			}
		}
		for _, id := range ids {
			if find(u, "CookingCharacterUserData", "characterId", id) != nil {
				continue
			}
			u.Add("CookingCharacterUserData", store.Record{
				"characterUniqueId": u.NewID("CookingCharacterUserData"), "ownerUniqueId": u.OwnerUniqueID,
				"characterId": id, "cookingLevel": 1, "cookingExperience": 0,
				"learnedMenuIdCsv": "", "receivedLevelBonusIdCsv": ""})
		}
		return ErrNone
	})
}

// CookingCharacterSelect {characterId}: sets CookingPersonalUserData.playCharacterId (the client
// refetches only CookingPersonalInfo afterwards). Refused while a play is in progress.
func handleCookingCharacterSelect(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	id, _ := c.int("characterId")
	return msgpack.Map{}, s.update(c, func() int {
		p := s.cookingPersonal(u, s.cfg.Now())
		if find(u, "CookingCharacterUserData", "characterId", id) == nil || num(p["playState"]) != cookingPlayWaiting {
			return errCookingCharacterSelect
		}
		p["playCharacterId"] = id
		return ErrNone
	})
}

// ---- one play

// cookingMat is a material in a slot.
type cookingMat struct {
	id, level, owner, listing int // listing: the seller's materialUniqueId (market slots of real owners)
	hq                        bool
}

func (s *Server) cookingCost(m cookingMat, income bool) int {
	set := s.byID("CookingBasicSettings", 1)
	base, rate, hq := num(set["costCpBasicValue"]), num(set["costCpLevelRate"]), num(set["costCpHighQualityRate"])
	if income {
		base, rate, hq = num(set["incomeCpBasicValue"]), num(set["incomeCpLevelRate"]), num(set["incomeCpHighQualityRate"])
	}
	// CookingCalculationUtility.calculateCostCp / calculateIncomeCp
	v := (float64(m.level)*float64(rate)/100 + float64(base))
	if m.hq {
		v *= float64(hq) / 100
	}
	return int(v) // floor (v >= 0)
}

// slotMat reads the material in a CookingMaterialSlot (ok false: empty or invalid slot).
func slotMat(p store.Record, slot int) (cookingMat, bool) {
	var m cookingMat
	switch {
	case slot >= 1 && slot <= cookingPickedSlots:
		k := strconv.Itoa(slot)
		m = cookingMat{id: num(p["pickedMaterialId"+k]), level: num(p["pickedMaterialLevel"+k]),
			owner: num(p["ownerUniqueId"]), hq: num(p["pickedMaterialExtraFlag"])&(1<<(slot-1)) != 0}
	case slot > cookingMarketSlot0 && slot <= cookingMarketSlot0+cookingMarketSlots:
		i := slot - cookingMarketSlot0
		k := strconv.Itoa(i)
		m = cookingMat{id: num(p["marketMaterialId"+k]), level: num(p["marketMaterialLevel"+k]),
			owner: num(p["marketOwnerUniqueId"+k]), listing: num(p["marketListing"+k]),
			hq: num(p["marketMaterialExtraFlag"])&(1<<(i-1)) != 0}
	default:
		return m, false
	}
	return m, m.id != 0
}

func (s *Server) cookingGenre(materialID int) int {
	return num(s.byID("CookingMaterial", materialID)["genre"])
}

func (s *Server) cookingCharacter(u *store.User, id int) (store.Record, row) {
	return find(u, "CookingCharacterUserData", "characterId", id), s.byID("CookingCharacter", id)
}

// cookingLevel is the CookingLevelGrowth level for a total experience (capped at maxCookingLevel).
func (s *Server) cookingLevel(growthGroup, exp int) int {
	maxLv := num(s.byID("CookingBasicSettings", 1)["maxCookingLevel"])
	lv := 1
	for _, g := range s.where("CookingLevelGrowth", "growthGroupId", growthGroup) {
		if l := num(g["cookingLevel"]); l > lv && l <= maxLv && exp >= num(g["needTotalExperience"]) {
			lv = l
		}
	}
	return lv
}

func csvInts(v any) []int {
	var out []int
	for _, f := range strings.Split(strings.TrimSpace(str(v)), ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(f)); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func csvAppend(v any, ids ...int) string {
	cur := csvInts(v)
	for _, id := range ids {
		if !slices.Contains(cur, id) {
			cur = append(cur, id)
		}
	}
	parts := make([]string, len(cur))
	for i, n := range cur {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// handleCookingMaterialCollect {characterId, placeId}.
func handleCookingMaterialCollect(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	charID, _ := c.int("characterId")
	placeID, _ := c.int("placeId")
	now := s.cfg.Now()
	others := s.store.Users() // before the lock: listings of other owners
	rng := s.newRng()
	return msgpack.Map{}, s.update(c, func() int {
		p := s.cookingPersonal(u, now)
		ch, _ := s.cookingCharacter(u, charID)
		place := s.byID("CookingPlace", placeID)
		if ch == nil || place == nil || num(p["playState"]) != cookingPlayWaiting || num(p["playableCount"]) < 1 {
			return errCookingMaterialCollect
		}
		set := s.byID("CookingBasicSettings", 1)
		lv, maxMat := num(ch["cookingLevel"]), num(set["maxMaterialLevel"])
		hqRate := num(set["pickedMaterialHighQualityRate"])
		groups := []int{num(place["mainMaterialDropGroupId"]), num(place["subMaterialDropGroupId"]), num(place["flavorMaterialDropGroupId"])}
		drop := func(group int) int {
			ds := s.where("CookingMaterialDrop", "dropGroupId", group)
			total := 0
			for _, d := range ds {
				total += num(d["weight"])
			}
			if total <= 0 {
				return 0
			}
			x := rng.IntN(total)
			for _, d := range ds {
				if x -= num(d["weight"]); x < 0 {
					return num(d["materialId"])
				}
			}
			return 0
		}
		flags := 0
		for i := 1; i <= cookingPickedSlots; i++ {
			g := groups[min(i-1, 2)]
			if i == cookingPickedSlots {
				g = groups[rng.IntN(len(groups))]
			}
			k := strconv.Itoa(i)
			p["pickedMaterialId"+k] = drop(g)
			p["pickedMaterialLevel"+k] = min(maxMat, lv+rng.IntN(max(1, num(set["pickedMaterialLevelRange"]))))
			if rng.IntN(100) < hqRate {
				flags |= 1 << (i - 1)
			}
		}
		p["pickedMaterialExtraFlag"] = flags

		// Market: other owners' listings near the level, then generated ones (2 per genre).
		rangeLv := num(s.byID("CookingLevelPower", lv)["marketMaterialLevelRange"])
		var market []cookingMat
		for _, o := range others {
			if o == u {
				continue
			}
			for _, l := range o.Records["CookingMarketMaterialUserData"] {
				if toFloat(l["expiredTime"]) > float64(now.Unix()) && abs(num(l["materialLevel"])-lv) <= rangeLv {
					market = append(market, cookingMat{id: num(l["materialId"]), level: num(l["materialLevel"]),
						owner: o.OwnerUniqueID, listing: num(l["materialUniqueId"]), hq: truthy(l["highQuality"])})
				}
			}
		}
		rng.Shuffle(len(market), func(i, j int) { market[i], market[j] = market[j], market[i] })
		market = market[:min(len(market), cookingMarketSlots)]
		var byGenre [4][]int
		for _, m := range s.rows("CookingMaterial") {
			if g := num(m["genre"]); g >= 1 && g <= 3 {
				byGenre[g] = append(byGenre[g], num(m["materialId"]))
			}
		}
		sellers := rng.Perm(len(cookingSellers))
		for i := len(market); i < cookingMarketSlots; i++ {
			ids := byGenre[1+i%3]
			if len(ids) == 0 {
				break
			}
			market = append(market, cookingMat{id: ids[rng.IntN(len(ids))],
				level: max(1, min(maxMat, lv-rangeLv+rng.IntN(2*rangeLv+1))), hq: rng.IntN(100) < hqRate,
				owner: 1 + sellers[i%len(sellers)]})
		}
		flags = 0
		for i := 1; i <= cookingMarketSlots; i++ {
			k := strconv.Itoa(i)
			m := cookingMat{}
			if i <= len(market) {
				m = market[i-1]
			}
			p["marketMaterialId"+k], p["marketMaterialLevel"+k], p["marketOwnerUniqueId"+k] = m.id, m.level, m.owner
			p["marketListing"+k] = m.listing
			if m.hq {
				flags |= 1 << (i - 1)
			}
		}
		p["marketMaterialExtraFlag"] = flags
		p["mainMaterialSlot"], p["subMaterialSlot"], p["flavorMaterialSlot"] = 0, 0, 0
		p["playCharacterId"] = charID
		p["playableCount"] = num(p["playableCount"]) - 1
		p["playState"] = cookingMaterialSelecting
		return ErrNone
	})
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// handleCookingMenuDecide {mainMaterialSlot, subMaterialSlot, flavorMaterialSlot}.
func handleCookingMenuDecide(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	slots := [3]int{}
	for i, k := range []string{"mainMaterialSlot", "subMaterialSlot", "flavorMaterialSlot"} {
		slots[i], _ = c.int(k)
	}
	now := s.cfg.Now()
	users := s.store.Users()
	return msgpack.Map{}, s.update(c, func() int {
		p := s.cookingPersonal(u, now)
		if num(p["playState"]) != cookingMaterialSelecting || slots[0] == slots[1] || slots[1] == slots[2] || slots[0] == slots[2] {
			return errCookingMenuDecide
		}
		cost := 0
		var bought []cookingMat
		for i, sl := range slots {
			m, ok := slotMat(p, sl)
			if !ok || s.cookingGenre(m.id) != i+1 {
				return errCookingMenuDecide
			}
			if sl > cookingMarketSlot0 {
				cost += s.cookingCost(m, false)
				bought = append(bought, m)
			}
		}
		income := 0
		var unused []cookingMat
		for sl := 1; sl <= cookingPickedSlots; sl++ {
			if m, ok := slotMat(p, sl); ok && !slices.Contains(slots[:], sl) {
				income += s.cookingCost(m, true)
				unused = append(unused, m)
			}
		}
		cp := num(p["cp"]) + income - cost
		if cp < 0 {
			return errCookingMenuDecide
		}
		p["cp"] = cp
		keep := time.Duration(num(s.byID("CookingBasicSettings", 1)["marketMaterialKeepMinutes"])) * time.Minute
		for _, m := range unused {
			u.Add("CookingMarketMaterialUserData", store.Record{"materialUniqueId": u.NewID("CookingMarketMaterialUserData"),
				"ownerUniqueId": u.OwnerUniqueID, "materialId": m.id, "materialLevel": m.level, "highQuality": m.hq,
				"expiredTime": float64(now.Add(keep).Unix())})
		}
		for _, m := range bought { // a real owner's listing is sold out
			for _, o := range users {
				if m.listing != 0 && o.OwnerUniqueID == m.owner {
					remove(o, "CookingMarketMaterialUserData", func(r store.Record) bool { return num(r["materialUniqueId"]) == m.listing })
				}
			}
		}
		p["mainMaterialSlot"], p["subMaterialSlot"], p["flavorMaterialSlot"] = slots[0], slots[1], slots[2]
		p["playState"] = cookingProgressing
		return ErrNone
	})
}

// cookingMenu is CookingMenuMasterDataMap.lookUpCompletionMenu: the character's special menu for
// the combination, else the common one (specialCharacterId 0).
func (s *Server) cookingMenu(charID, main, sub, flavor int) row {
	var common row
	for _, m := range s.rows("CookingMenu") {
		if num(m["mainMaterialId"]) != main || num(m["subMaterialId"]) != sub || num(m["flavorMaterialId"]) != flavor {
			continue
		}
		switch num(m["specialCharacterId"]) {
		case charID:
			return m
		case 0:
			common = m
		}
	}
	return common
}

func handleCookingMenuComplete(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		p := s.cookingPersonal(u, now)
		charID := num(p["playCharacterId"])
		ch, cm := s.cookingCharacter(u, charID)
		if num(p["playState"]) != cookingProgressing || ch == nil || cm == nil {
			return errCookingMenuComplete
		}
		var mats [3]cookingMat
		totalLv, hqCount := 0, 0
		for i, k := range []string{"mainMaterialSlot", "subMaterialSlot", "flavorMaterialSlot"} {
			m, ok := slotMat(p, num(p[k]))
			if !ok {
				return errCookingMenuComplete
			}
			mats[i] = m
			totalLv += m.level
			if m.hq {
				hqCount++
			}
		}
		menu := s.cookingMenu(charID, mats[0].id, mats[1].id, mats[2].id)
		if menu == nil {
			return errCookingMenuComplete
		}
		menuID := num(menu["menuId"])
		first := !slices.Contains(csvInts(ch["learnedMenuIdCsv"]), menuID)

		// CookingCalculationUtility.calculateObtainedExperience
		set := s.byID("CookingBasicSettings", 1)
		lvPart := float64(num(set["experienceMaterialLevelRate"])) / 100 * float64(totalLv)
		hqPart := float64(num(set["experienceHighQualityBonusRate"])*hqCount) / 100
		firstExp := 0
		if first {
			firstExp = num(set["experienceFirstBonusValue"])
		}
		hqExp := int(lvPart * hqPart)
		exp := int(lvPart*(1+hqPart) + float64(num(set["experienceBasicValue"])) + float64(firstExp))

		oldLv, oldExp := num(ch["cookingLevel"]), num(ch["cookingExperience"])
		group := num(cm["levelGrowthGroupId"])
		maxLv := num(set["maxCookingLevel"])
		newExp := oldExp + exp
		for _, g := range s.where("CookingLevelGrowth", "growthGroupId", group) { // no experience past the max level
			if num(g["cookingLevel"]) == maxLv {
				newExp = min(newExp, num(g["needTotalExperience"]))
			}
		}
		newLv := s.cookingLevel(group, newExp)
		ch["cookingExperience"], ch["cookingLevel"] = newExp, newLv
		ch["learnedMenuIdCsv"] = csvAppend(ch["learnedMenuIdCsv"], menuID)
		if newLv > oldLv { // level bonus character rank
			plus := 0
			for _, b := range s.where("CookingLevelBonus", "bonusGroupId", num(cm["levelBonusGroupId"])) {
				if l := num(b["cookingLevel"]); l > oldLv && l <= newLv {
					plus += num(b["characterRankPlus"])
				}
			}
			if uc := find(u, "UnitCharacterUserData", "characterId", charID); uc != nil && plus > 0 {
				uc["characterRank"] = num(uc["characterRank"]) + plus
			}
		}

		oldDisc := num(p["menuDiscoveryCount"])
		discovered := !slices.Contains(csvInts(p["discoveryMenuIdCsv"]), menuID)
		if discovered {
			p["discoveryMenuIdCsv"] = csvAppend(p["discoveryMenuIdCsv"], menuID)
			p["menuDiscoveryCount"] = oldDisc + 1
		}
		p["oldCookingLevel"], p["oldCookingExperience"] = oldLv, oldExp
		p["obtainedExperience"], p["firstBonusExperience"], p["highQualityBonusExperience"] = exp, firstExp, hqExp
		p["oldMenuDiscoveryCount"], p["newMenuDiscovered"] = oldDisc, discovered
		p["playState"] = cookingResultShowing
		return ErrNone
	})
}

// cookingStep moves playState to next if it is one of from.
func cookingStep(next, errCode int, from ...int) handler {
	return func(s *Server, c *call) (any, int) {
		u, code := c.reqUser()
		if code != ErrNone {
			return nil, code
		}
		return msgpack.Map{}, s.update(c, func() int {
			p := s.cookingPersonal(u, s.cfg.Now())
			if !slices.Contains(from, num(p["playState"])) {
				return errCode
			}
			p["playState"] = next
			return ErrNone
		})
	}
}

func handleCookingPlayFinish(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	return msgpack.Map{}, s.update(c, func() int {
		p := s.cookingPersonal(u, s.cfg.Now())
		if st := num(p["playState"]); st < cookingResultShowing || st > cookingDiscoveryBonusNotified {
			return errCookingPlayFinish
		}
		for i := 1; i <= cookingPickedSlots; i++ {
			k := strconv.Itoa(i)
			p["pickedMaterialId"+k], p["pickedMaterialLevel"+k] = 0, 0
		}
		for i := 1; i <= cookingMarketSlots; i++ {
			k := strconv.Itoa(i)
			p["marketMaterialId"+k], p["marketMaterialLevel"+k], p["marketOwnerUniqueId"+k], p["marketListing"+k] = 0, 0, 0, 0
		}
		p["pickedMaterialExtraFlag"], p["marketMaterialExtraFlag"] = 0, 0
		p["mainMaterialSlot"], p["subMaterialSlot"], p["flavorMaterialSlot"] = 0, 0, 0
		p["doneCount"], p["dailyDoneCount"] = num(p["doneCount"])+1, num(p["dailyDoneCount"])+1
		p["playState"] = cookingPlayWaiting
		return ErrNone
	})
}

// CookingMarketMaterialClean {materialUniqueId}: withdraws one of the owner's listings.
func handleCookingMarketMaterialClean(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	id, _ := c.int("materialUniqueId")
	return msgpack.Map{}, s.update(c, func() int {
		if find(u, "CookingMarketMaterialUserData", "materialUniqueId", id) == nil {
			return errCookingMarketMaterialClean
		}
		remove(u, "CookingMarketMaterialUserData", func(r store.Record) bool { return num(r["materialUniqueId"]) == id })
		return ErrNone
	})
}

// CookingLevelBonusRewardReceive {characterId, bonusIds} -> {bonusIds}.
func handleCookingLevelBonusRewardReceive(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	charID, _ := c.int("characterId")
	ids := c.ints("bonusIds")
	now := s.cfg.Now()
	code = s.update(c, func() int {
		ch, cm := s.cookingCharacter(u, charID)
		if ch == nil || cm == nil {
			return errCookingLevelBonusReceive
		}
		got := csvInts(ch["receivedLevelBonusIdCsv"])
		for _, id := range ids {
			b := s.byID("CookingLevelBonus", id)
			if b == nil || num(b["bonusGroupId"]) != num(cm["levelBonusGroupId"]) || num(b["cookingLevel"]) > num(ch["cookingLevel"]) ||
				slices.Contains(got, id) {
				return errCookingLevelBonusReceive
			}
		}
		for _, id := range ids {
			b := s.byID("CookingLevelBonus", id)
			if k := num(b["rewardKind"]); k != 0 {
				sendPresent(u, k, num(b["rewardId"]), num(b["rewardAmount"]),
					"料理Lv"+strconv.Itoa(num(b["cookingLevel"]))+"の報酬です。", now)
			}
		}
		ch["receivedLevelBonusIdCsv"] = csvAppend(ch["receivedLevelBonusIdCsv"], ids...)
		return ErrNone
	})
	if code != ErrNone {
		return nil, code
	}
	return msgpack.Map{{Key: "bonusIds", Value: intsAny(ids)}}, ErrNone
}

// CookingMenuDiscoveryBonusRewardReceive {bonusIds} -> {bonusIds}.
func handleCookingMenuDiscoveryBonusRewardReceive(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	ids := c.ints("bonusIds")
	now := s.cfg.Now()
	code = s.update(c, func() int {
		p := s.cookingPersonal(u, now)
		got := csvInts(p["receivedMenuDiscoveryBonusIdCsv"])
		for _, id := range ids {
			b := s.byID("CookingMenuDiscoveryBonus", id)
			if b == nil || num(b["discoveryCount"]) > num(p["menuDiscoveryCount"]) || slices.Contains(got, id) {
				return errCookingDiscoveryBonusReceive
			}
		}
		for _, id := range ids {
			b := s.byID("CookingMenuDiscoveryBonus", id)
			sendPresent(u, num(b["rewardKind"]), num(b["rewardId"]), num(b["rewardAmount"]),
				"料理図鑑"+strconv.Itoa(num(b["discoveryCount"]))+"種達成の報酬です。", now)
		}
		p["receivedMenuDiscoveryBonusIdCsv"] = csvAppend(p["receivedMenuDiscoveryBonusIdCsv"], ids...)
		return ErrNone
	})
	if code != ErrNone {
		return nil, code
	}
	return msgpack.Map{{Key: "bonusIds", Value: intsAny(ids)}}, ErrNone
}

func intsAny(ids []int) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// OtherOwnerInfoFetch {ownerUniqueIds} -> {header, datas} of OwnerUserData (market sellers'
// profiles); the generic reply would return the caller's own record.
func handleOtherOwnerInfoFetch(s *Server, c *call) (any, int) {
	var rows []any
	for _, id := range c.lookupIDs("ownerUniqueIds") {
		if o := s.store.ByOwner(id); o != nil {
			if r := o.First("OwnerUserData"); r != nil {
				rows = append(rows, s.schemas.Row("OwnerUserData", r))
			}
		} else if r := s.cookingSeller(id); r != nil {
			rows = append(rows, s.schemas.Row("OwnerUserData", r))
		}
	}
	if rows == nil {
		rows = []any{}
	}
	return msgpack.Map{{Key: "header", Value: s.schemas.Header("OwnerUserData")}, {Key: "datas", Value: rows}}, ErrNone
}

// UnitCharacterOtherListFetch {ownerUniqueIds} (no session) -> {header, datas} of UnitCharacterUserData: the
// character ranks on another player's profile (ids: otherRow).
func handleUnitCharacterOtherListFetch(s *Server, c *call) (any, int) {
	const cls = "UnitCharacterUserData"
	caller := s.callerOf(c)
	var owners []*store.User
	for _, id := range c.lookupIDs("ownerUniqueIds") {
		if o := s.store.ByOwner(id); o != nil {
			owners = append(owners, o)
		}
	}
	rows := []any{}
	s.store.View(func() {
		for _, o := range owners {
			for _, r := range o.Records[cls] {
				rows = append(rows, s.schemas.Row(cls, otherRow(caller, o, r, "characterUniqueId")))
			}
		}
	})
	c.note = fmt.Sprintf("%d characters", len(rows))
	return msgpack.Map{{Key: "header", Value: s.schemas.Header(cls)}, {Key: "datas", Value: rows}}, ErrNone
}
