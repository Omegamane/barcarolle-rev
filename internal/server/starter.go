package server

import (
	"time"

	"log"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

// TutorialStep.Completed.
const (
	tutorialInitial   = 0     // TutorialStep.Initial
	tutorialAdv4      = 600   // TutorialStep.TutorialAdv4: sent after the last prologue scene (adventure 94)
	tutorialCompleted = 10000 // TutorialStep.Completed
)

// RewardKind values used by InitialReward.
const (
	rewardUnit             = 1
	rewardGameMoney        = 3
	rewardApPotion         = 8
	rewardGachaTicket      = 10
	rewardFreePaymentStone = 13
	rewardMyPageBackground = 14
)

// Defaults when the master data doesn't say.
const (
	starterName       = "Guest"
	starterFreeStones = 6000 // the pre-registration present (InitialReward group 1)
)

// userSearchID is the ID shown on the profile. The client writes it with "{0:D8}" and has room for 8 digits.
func userSearchID(oid int) int { return 10_000_000 + oid }

// UpgradeAccounts brings accounts made by older versions up to date and returns how many it changed: until
// v0.1.0-rc.9 the profile ID had 9 digits (100000000 + owner id), and the client cut off the last one.
func (s *Server) UpgradeAccounts() (int, error) {
	n := 0
	users := s.store.Users()
	old := func(u *store.User) store.Record {
		if o := u.First("OwnerUserData"); o != nil && num(o["userSearchId"]) == 100_000_000+u.OwnerUniqueID {
			return o
		}
		return nil
	}
	s.store.View(func() {
		for _, u := range users {
			if old(u) != nil {
				n++
			}
		}
	})
	if n == 0 {
		return 0, nil // nothing to save
	}
	return n, s.store.Update(func() error {
		for _, u := range users {
			if o := old(u); o != nil {
				o["userSearchId"] = userSearchID(u.OwnerUniqueID)
			}
		}
		return nil
	})
}

// seedStarter fills a new guest from the master data: the InitialSupplies reward group (units,
// game money, AP potions) and background, level 1 with full AP, 10 parties per PartyCategory with
// the starter units, and the tutorial at its start (OwnerRecordUserData.tutorialStep 0: the client
// plays the prologue, adventures 91-94, and reports 10000 at the end; see TutorialProgressUpdate),
// or already done with Config.SkipTutorial.
func (s *Server) seedStarter(u *store.User, now int64) {
	oid := u.OwnerUniqueID
	nowF := float64(now)
	rows := func(name string) []map[string]any {
		t := s.master.Get(name)
		if t == nil {
			log.Printf("starter: master table %s missing", name)
			return nil
		}
		r, err := t.RowMaps()
		if err != nil {
			log.Printf("starter: %s: %v", name, err)
		}
		return r
	}
	num := func(v any) int { n, _ := msgpack.Int(v); return int(n) }

	supplyGroup, background := 0, 0
	if sup := rows("InitialSupplies"); len(sup) > 0 {
		supplyGroup, background = num(sup[0]["initialRewardGroupId"]), num(sup[0]["myPageBackgroundId"])
	}
	unitChar := map[int]int{}
	for _, r := range rows("Unit") {
		unitChar[num(r["unitId"])] = num(r["characterId"])
	}
	maxAp := 60
	for _, r := range rows("UserLevel") {
		if num(r["userLevelId"]) == 1 {
			maxAp = num(r["maxAp"])
		}
	}

	money, stones := int64(0), starterFreeStones
	var unitIDs []int
	for _, r := range rows("InitialReward") {
		if num(r["initialRewardGroupId"]) != supplyGroup {
			continue
		}
		id, amount := num(r["rewardId"]), num(r["rewardAmount"])
		switch num(r["rewardKind"]) {
		case rewardUnit:
			for i := 0; i < max(1, amount); i++ {
				unitIDs = append(unitIDs, id)
			}
		case rewardGameMoney:
			money += int64(amount)
		case rewardFreePaymentStone:
			stones += amount
		case rewardApPotion:
			u.Add("ApPotionUserData", store.Record{"apPotionUniqueId": u.NewID("ApPotionUserData"),
				"ownerUniqueId": oid, "apPotionId": id, "havingCount": amount})
		case rewardGachaTicket:
			u.Add("GachaTicketUserData", store.Record{"gachaTicketUniqueId": u.NewID("GachaTicketUserData"),
				"ownerUniqueId": oid, "gachaTicketId": id, "havingCount": amount})
		case rewardMyPageBackground:
			if background == 0 {
				background = id
			}
		default:
			log.Printf("starter: InitialReward kind %v not granted", r["rewardKind"])
		}
	}

	var unitUIDs []int
	chars := map[int]bool{}
	for _, id := range unitIDs {
		uid := u.NewID("UnitUserData")
		unitUIDs = append(unitUIDs, uid)
		u.Add("UnitUserData", store.Record{"unitUniqueId": uid, "ownerUniqueId": oid, "unitId": id,
			"unitLevelId": 1, "experience": 0, "coreLevelId": 1, "acquiredTime": nowF, "obtainedCount": 1,
			"spiritGrade": 0})
		if c := unitChar[id]; c != 0 && !chars[c] {
			chars[c] = true
			u.Add("UnitCharacterUserData", store.Record{"characterUniqueId": u.NewID("UnitCharacterUserData"),
				"ownerUniqueId": oid, "characterId": c, "characterRank": s.characterRank(u, c)})
		}
	}

	slot := func(r store.Record, prefix string) {
		for i, uid := range unitUIDs {
			if i >= 6 {
				break
			}
			r[prefix+string(rune('1'+i))] = uid
		}
	}
	ensureParties(u, unitUIDs)
	firstParty := num(u.Records["PartyUserData"][0]["partyUniqueId"])
	mp := store.Record{"myPagePartyUniqueId": oid, "ownerUniqueId": oid}
	slot(mp, "unitUniqueId")
	u.Add("MyPagePartyUserData", mp)

	bgUID := 0
	if background != 0 {
		bgUID = u.NewID("MyPageBackgroundUserData")
		u.Add("MyPageBackgroundUserData", store.Record{"myPageBackgroundUniqueId": bgUID, "ownerUniqueId": oid,
			"myPageBackgroundId": background})
	}

	iconID := 0
	if len(unitIDs) > 0 {
		iconID = unitIDs[0]
	}
	u.Add("OwnerUserData", store.Record{
		"ownerUniqueId": oid, "userName": starterName, "userSearchId": userSearchID(oid),
		"userIconKind": 2, "userIconId": iconID, "comment": "", // UserIconKind.Unit
		"userLevelId": 1, "userExperience": 0, "ap": maxAp, "lastApRecoveryTime": nowF,
		"freePaymentStoneCount": stones, "gameMoneyCount": money,
		"accountCreatedTime": nowF, "lastPlayTime": nowF, "lastUsedPartyUniqueId": firstParty,
		"birthday": 0, "selectedMyPageBackgroundUniqueId": bgUID, "havingUnitCount": len(unitUIDs),
		"selectedAliasId": 0,
	})
	step, doneAt := tutorialInitial, 0.0
	if s.cfg.SkipTutorial {
		step, doneAt = tutorialCompleted, nowF
	}
	u.Add("OwnerRecordUserData", store.Record{
		"ownerUniqueId": oid, "tutorialStep": step, "tutorialCompletedTime": doneAt,
		"totalLoginDays": 1, "continuousLoginDays": 1, "bestContinuousLoginDays": 1,
		"userNameChangeCount": 1, "ownerStatus": 0,
	})
	day, _, _ := gameDay(time.Unix(now, 0))
	ownerRecord(u)["lastLoginDay"] = float64(day.Unix()) // the creation day is login day 1 (countLogin)
	u.Add("SettingsUserData", store.Record{
		"settingsUniqueId": oid, "ownerUniqueId": oid, "soundEnabled": true,
		"bgmVolume": 1.0, "seVolume": 1.0, "voiceVolume": 1.0, "battleSpeed": 1,
		"autoBattleEnabled": false, "cutinPlayEnabled": true, "potentialMultiOpenEnabled": false,
		"weaponAutoSaleTarget": 0, "armorAutoSaleTarget": 0,
	})
	for _, c := range []string{"DailyUserData", "WeeklyUserData", "MonthlyUserData"} {
		pk := map[string]string{"DailyUserData": "dailyUniqueId", "WeeklyUserData": "weeklyUniqueId",
			"MonthlyUserData": "monthlyUniqueId"}[c]
		u.Add(c, store.Record{pk: oid, "ownerUniqueId": oid, "lastUpdateTime": nowF})
	}
}
