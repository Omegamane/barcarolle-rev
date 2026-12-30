package server

// Character stories (Phase 6). HaremBrowse {haremId, browseNumber} is sent after a harem
// episode's scenario (ScenarioRead comes first) and refetches HaremBrowseList and
// GeneralPresentList: the HaremBrowseUserData record (browseCount) clears the "new" mark, and the
// first read sends the episode's HaremBrowseReward (50 free stones for every episode) to the
// present box. browseNumber is the client's count of this read (browseCount + 1).
//
// Harem rows: haremId, unitId, haremEpisodeId (1–3), adventureId, haremBrowseRewardId. An episode
// opens at HaremEpisode.star{3,4,5}OpenUnitLevelId for the unit's rarity (0 = always open).
// Error: 43000 HaremBrowseFailedAtConditionNg.

import (
	"fmt"
	"sort"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrHaremBrowseConditionNg = 43000
	haremPresentDesc          = "ハーレムエピソード閲覧報酬"
)

func init() {
	handlers["HaremBrowse"] = handleHaremBrowse
}

// haremOpenLevel is the unit level a harem episode needs (0 = none).
func (s *Server) haremOpenLevel(h row) int {
	ep := s.byID("HaremEpisode", num(h["haremEpisodeId"]))
	unit := s.byID("Unit", num(h["unitId"]))
	if ep == nil || unit == nil {
		return 0
	}
	switch r := num(unit["unitRarityId"]); {
	case r >= 5:
		return num(ep["star5OpenUnitLevelId"])
	case r == 4:
		return num(ep["star4OpenUnitLevelId"])
	case r == 3:
		return num(ep["star3OpenUnitLevelId"])
	}
	return 0
}

func handleHaremBrowse(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("haremId")
	n, _ := c.int("browseNumber")
	h := s.byID("Harem", id)
	if h == nil {
		c.note = fmt.Sprintf("harem %d unknown", id)
		return nil, ErrHaremBrowseConditionNg
	}
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		unit := find(u, "UnitUserData", "unitId", num(h["unitId"]))
		if unit == nil {
			c.note = fmt.Sprintf("unit %d not owned", num(h["unitId"]))
			return ErrHaremBrowseConditionNg
		}
		if need := s.haremOpenLevel(h); num(unit["unitLevelId"]) < need {
			c.note = fmt.Sprintf("unit %d level %d < %d", num(h["unitId"]), num(unit["unitLevelId"]), need)
			return ErrHaremBrowseConditionNg
		}
		r := find(u, "HaremBrowseUserData", "haremId", id)
		if r == nil {
			r = store.Record{"haremBrowseUniqueId": u.NewID("HaremBrowseUserData"), "ownerUniqueId": u.OwnerUniqueID,
				"haremId": id, "browseCount": 0}
			u.Add("HaremBrowseUserData", r)
		}
		first := num(r["browseCount"]) == 0
		r["browseCount"] = num(r["browseCount"]) + 1
		c.note = fmt.Sprintf("harem %d (unit %d episode %d) read %d times (client says %d)",
			id, num(h["unitId"]), num(h["haremEpisodeId"]), num(r["browseCount"]), n)
		if first {
			if rw := s.byID("HaremBrowseReward", num(h["haremBrowseRewardId"])); rw != nil {
				sendPresent(u, num(rw["rewardKind"]), num(rw["rewardId"]), num(rw["rewardAmount"]), haremPresentDesc, now)
				c.note += fmt.Sprintf(", reward %d:%d×%d to presents", num(rw["rewardKind"]), num(rw["rewardId"]), num(rw["rewardAmount"]))
			}
		}
		return ErrNone
	})
}

// ---- memories (思い出): past raid event stories
//
// MemoriesEventScenarioOpen {raidEventId} → refetch RaidEventStoryProgress, ExchangeItemList.
// The Memories screen (MemoriesProgressUtility.collectEventScenarioRead 0xe5c3e4) lists the
// adventure chapters (raidEventPartKind 2) of the event and its reopens
// (RaidEventMasterDataMap.resolveToEventIdsWithReopen) and counts one as read when its
// RaidEventStoryProgressUserData has clearCount >= 1. Opening costs
// MemoriesBasicSettings.openExchangeItemAmount (1) of openExchangeItemId (思い出の鍵, item 14, sold
// in the tower shop) per locked scenario (distinct openingAdventureId: event 1 has 5 chapters but
// 4 scenarios). Guessed: opening clears every story of the locked scenarios.
// Errors: 49200 condition, 49201 item shortage.

const (
	ErrMemoriesOpenConditionNg  = 49200
	ErrMemoriesOpenItemShortage = 49201
	raidEventPartKindAdventure  = 2
)

func init() {
	handlers["MemoriesEventScenarioOpen"] = handleMemoriesEventScenarioOpen
}

// raidEventIDsWithReopen is the event, its origin (for a reopen) and every reopen of the origin.
func (s *Server) raidEventIDsWithReopen(id int) map[int]bool {
	origin := id
	if e := s.byID("RaidEvent", id); e != nil && num(e["reopenOriginRaidEventId"]) != 0 {
		origin = num(e["reopenOriginRaidEventId"])
	}
	ids := map[int]bool{id: true, origin: true}
	for _, e := range s.rows("RaidEvent") {
		if num(e["reopenOriginRaidEventId"]) == origin {
			ids[num(e["raidEventId"])] = true
		}
	}
	return ids
}

func handleMemoriesEventScenarioOpen(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("raidEventId")
	if s.byID("RaidEvent", id) == nil {
		c.note = fmt.Sprintf("raid event %d unknown", id)
		return nil, ErrMemoriesOpenConditionNg
	}
	itemID, amount := 14, 1
	if st := s.rows("MemoriesBasicSettings"); len(st) > 0 {
		itemID, amount = num(st[0]["openExchangeItemId"]), num(st[0]["openExchangeItemAmount"])
	}
	events := s.raidEventIDsWithReopen(id)
	return msgpack.Map{}, s.update(c, func() int {
		// Scenarios are counted per openingAdventureId (MemoriesEventScenarioReadTable); one is
		// read when any of its source stories has a clear.
		stories := map[int][]int{} // adventure -> source story ids
		read := map[int]bool{}
		for _, st := range s.rows("RaidEventStory") {
			if !events[num(st["raidEventId"])] || num(st["raidEventPartKind"]) != raidEventPartKindAdventure {
				continue
			}
			adv, sid := num(st["openingAdventureId"]), num(st["raidEventStoryId"])
			stories[adv] = append(stories[adv], sid)
			if r := find(u, "RaidEventStoryProgressUserData", "raidEventStoryId", sid); r != nil && num(r["clearCount"]) >= 1 {
				read[adv] = true
			}
		}
		var todo []int
		for adv, ids := range stories {
			if !read[adv] {
				todo = append(todo, ids...)
			}
		}
		locked := len(stories) - len(read)
		if locked == 0 {
			c.note = fmt.Sprintf("raid event %d: nothing to open", id)
			return ErrMemoriesOpenConditionNg
		}
		cost := amount * locked // MemoriesTopScene.updateStoryReleaseNeedItemNum 0xe65274
		if have := having(u, "ExchangeItemUserData", "exchangeItemId", itemID); have < cost {
			c.note = fmt.Sprintf("needs exchange item %d ×%d, has %d", itemID, cost, have)
			return ErrMemoriesOpenItemShortage
		}
		addCount(u, "ExchangeItemUserData", "exchangeItemUniqueId", "exchangeItemId", itemID, -cost)
		sort.Ints(todo)
		for _, sid := range todo {
			if r := find(u, "RaidEventStoryProgressUserData", "raidEventStoryId", sid); r != nil {
				r["clearCount"] = 1
			} else {
				u.Add("RaidEventStoryProgressUserData", store.Record{
					"raidEventStoryProgressUniqueId": u.NewID("RaidEventStoryProgressUserData"),
					"ownerUniqueId":                  u.OwnerUniqueID, "raidEventStoryId": sid, "clearCount": 1})
			}
		}
		amount = cost
		c.note = fmt.Sprintf("raid event %d memories opened: stories %v, -%d item %d", id, todo, amount, itemID)
		return ErrNone
	})
}
