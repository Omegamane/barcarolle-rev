package server

import (
	"fmt"
	"maps"
	"slices"
	"sort"
)

// DevGrant gives a test pack to an existing guest (cmd/server -dev-grant <ownerId>), for trying
// the unit and equipment screens without grinding. Never applied automatically. The client
// fetches everything again at its next launch, so restart the app afterwards.
func (s *Server) DevGrant(ownerID int) (string, error) {
	u := s.store.ByOwner(ownerID)
	if u == nil {
		return "", fmt.Errorf("owner %d not found", ownerID)
	}
	now := s.cfg.Now().Unix()
	var summary string
	err := s.store.Update(func() error {
		give := func(kind, id, n int) {
			if _, err := s.grant(u, kind, id, n, now); err != nil {
				summary += " (" + err.Error() + ")"
			}
		}
		give(rewardGameMoney, 0, 5_000_000)
		for _, r := range s.rows("BoostItem") {
			give(rewardBoostItem, num(r["boostItemId"]), 99)
		}
		for _, r := range s.rows("Rune") {
			give(rewardRune, num(r["runeId"]), 300)
		}
		for _, r := range s.rows("ApPotion") {
			give(rewardApPotion, num(r["apPotionId"]), 20)
		}
		if st := s.rows("CoreLevelBasicSettings"); len(st) > 0 {
			give(rewardExchangeItem, num(st[0]["generalCoreItemId"]), 500)
		}
		units := map[int]bool{}
		for _, r := range u.Records["UnitUserData"] {
			units[num(r["unitId"])] = true
		}
		for _, id := range slices.Sorted(maps.Keys(units)) { // sorted: replays compare the order
			give(rewardUnitPersonalCore, id, 100)
		}
		// Equipment: 4 more of each piece owned (limit break), plus low-rarity composite material.
		owned := map[int]bool{}
		for _, r := range u.Records["EquipmentUserData"] {
			owned[num(r["equipmentId"])] = true
		}
		for _, id := range slices.Sorted(maps.Keys(owned)) {
			give(rewardEquipment, id, 4)
		}
		var low []int
		for _, r := range s.rows("Equipment") {
			if rar := num(r["equipmentRarityId"]); rar >= 1 && rar <= 2 {
				low = append(low, num(r["equipmentId"]))
			}
		}
		sort.Ints(low)
		for i, id := range low {
			if i >= 6 {
				break
			}
			give(rewardEquipment, id, 2)
		}
		// Shop and profile (M5/M6): stones, exchange tickets and medals, aliases, event icons, backgrounds.
		give(rewardFreePaymentStone, 0, 3000)
		for _, id := range []int{1, 2, 3} { // ★5 unit / A memory / D memory tickets (印籠 shops 1, 3, 4)
			give(rewardExchangeItem, id, 2)
		}
		give(rewardExchangeItem, 12, 300) // 防衛ポイント (tower shop)
		give(rewardExchangeItem, 13, 300) // 探索マイル (expedition shop)
		give(rewardExchangeItem, 14, 8)   // 思い出の鍵 (4 per event) (opens a past event's stories in Memories)
		for id := 1; id <= 5; id++ {
			give(rewardAlias, id, 1)
		}
		for _, id := range []int{1001, 1002, 1003} {
			give(rewardEventUserIcon, id, 1)
		}
		for _, id := range []int{2, 10, 101} {
			give(rewardMyPageBackground, id, 1)
		}
		summary = fmt.Sprintf("owner %d: +5,000,000 money, boost items ×99, runes ×300, AP potions ×20, "+
			"master cores ×500, personal cores ×100 for %d units, equipment ×4 of %d owned + low-rarity material %v, "+
			"+3,000 stones, exchange tickets 1–3 ×2, medals 12/13 ×300, memory keys ×8, aliases 1–5, event icons 1001–1003, backgrounds 2/10/101",
			ownerID, len(units), len(owned), low[:min(6, len(low))]) + summary
		return nil
	})
	return summary, err
}
