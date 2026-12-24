package server

import (
	"fmt"
	"log"
	"strings"
	"sync"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

// OwnerConst (.cctor 0xE8D56C).
const (
	apLimit                 = 999
	apRecoveryInterval      = 300 // seconds per AP (AP_RECOVERY_INTERVAL_SECONDS)
	gameMoneyLimit          = 999_999_999_999
	freePaymentStoneLimit   = 9_999_999
	defaultBattleRuleID     = 1
	equipmentKindWeapon     = 1
	equipmentKindArmor      = 2
	mainQuestEpisodeTried   = 1 // MainQuestProgressStatus
	mainQuestEpisodeCleared = 2
)

// RewardKind values (App.RewardKind) beyond the ones in starter.go.
const (
	rewardEquipment        = 2
	rewardRune             = 5
	rewardItemPack         = 7
	rewardExchangeItem     = 11
	rewardBoostItem        = 15
	rewardAlias            = 17
	rewardEventUserIcon    = 18
	rewardGachaPoint       = 19
	rewardUnitPersonalCore = 20
)

// row is one master data row (field name -> decoded msgpack value).
type row = map[string]any

// num converts a decoded or stored number to int.
func num(v any) int {
	switch x := v.(type) {
	case bool:
		if x {
			return 1
		}
		return 0
	}
	n, _ := msgpack.Int(v)
	return int(n)
}

// gameData caches decoded master tables for the handlers.
type gameData struct {
	mu   sync.Mutex
	rows map[string][]row
	byID map[string]map[int]row
}

// rows returns a master table's rows (decoded once).
func (s *Server) rows(name string) []row {
	s.gd.mu.Lock()
	defer s.gd.mu.Unlock()
	if s.gd.rows == nil {
		s.gd.rows, s.gd.byID = map[string][]row{}, map[string]map[int]row{}
	}
	if r, ok := s.gd.rows[name]; ok {
		return r
	}
	var out []row
	if t := s.master.Get(name); t != nil {
		r, err := t.RowMaps()
		if err != nil {
			log.Printf("master %s: %v", name, err)
		}
		out = r
	} else {
		log.Printf("master table %s not loaded", name)
	}
	s.gd.rows[name] = out
	return out
}

// byID returns the row of a table whose first field (its id) is id, or nil.
func (s *Server) byID(name string, id int) row {
	rows := s.rows(name)
	s.gd.mu.Lock()
	defer s.gd.mu.Unlock()
	idx, ok := s.gd.byID[name]
	if !ok {
		idx = map[int]row{}
		if t := s.master.Get(name); t != nil {
			if f, err := t.Fields(); err == nil && len(f) > 0 {
				for _, r := range rows {
					idx[num(r[f[0]])] = r
				}
			}
		}
		s.gd.byID[name] = idx
	}
	return idx[id]
}

// where returns the rows of a table with field == v.
func (s *Server) where(name, field string, v int) []row {
	var out []row
	for _, r := range s.rows(name) {
		if num(r[field]) == v {
			out = append(out, r)
		}
	}
	return out
}

// owner returns the user's OwnerUserData record (created if missing).
func owner(u *store.User) store.Record {
	if r := u.First("OwnerUserData"); r != nil {
		return r
	}
	r := store.Record{"ownerUniqueId": u.OwnerUniqueID}
	u.Add("OwnerUserData", r)
	return r
}

// ownerRecord returns the user's OwnerRecordUserData record (created if missing).
func ownerRecord(u *store.User) store.Record {
	if r := u.First("OwnerRecordUserData"); r != nil {
		return r
	}
	r := store.Record{"ownerUniqueId": u.OwnerUniqueID}
	u.Add("OwnerRecordUserData", r)
	return r
}

// find returns the first record of class with field == v.
func find(u *store.User, class, field string, v int) store.Record {
	for _, r := range u.Records[class] {
		if num(r[field]) == v {
			return r
		}
	}
	return nil
}

// remove deletes the records of class for which drop returns true.
func remove(u *store.User, class string, drop func(store.Record) bool) {
	rs := u.Records[class][:0]
	for _, r := range u.Records[class] {
		if !drop(r) {
			rs = append(rs, r)
		}
	}
	u.Records[class] = rs
}

// maxAp is UserLevel.maxAp for the owner's level.
func (s *Server) maxAp(o store.Record) int {
	if r := s.byID("UserLevel", max(1, num(o["userLevelId"]))); r != nil {
		return num(r["maxAp"])
	}
	return 60
}

// nowAp is OwnerUserData.getNowAp (0xE93994): below the maximum, one AP per
// AP_RECOVERY_INTERVAL_SECONDS since lastApRecoveryTime, up to the maximum.
func (s *Server) nowAp(o store.Record, now int64) int {
	ap, mx := num(o["ap"]), s.maxAp(o)
	if ap >= mx {
		return ap
	}
	healed := (now - int64(num(o["lastApRecoveryTime"]))) / apRecoveryInterval
	return ap + max(0, min(mx-ap, int(healed)))
}

// setAp stores a new AP value at time now, keeping the recovery timer's progress while AP
// stays below the maximum (so the client's getNowAp agrees with ours).
func (s *Server) setAp(o store.Record, ap int, now int64) {
	mx := s.maxAp(o)
	last := int64(num(o["lastApRecoveryTime"]))
	if num(o["ap"]) >= mx || last <= 0 || last > now {
		last = now
	} else {
		last += (now - last) / apRecoveryInterval * apRecoveryInterval
	}
	o["ap"] = min(max(ap, 0), apLimit)
	o["lastApRecoveryTime"] = float64(last)
}

// addGameMoney adds (or with a negative n, takes) game money; false if it would go negative.
func addGameMoney(u *store.User, n int64) bool {
	o := owner(u)
	v := int64(num(o["gameMoneyCount"])) + n
	if v < 0 {
		return false
	}
	o["gameMoneyCount"] = min(v, gameMoneyLimit)
	return true
}

// addCount adds n to the havingCount of the class's record with idField == id (created if missing).
func addCount(u *store.User, class, pk, idField string, id, n int) store.Record {
	r := find(u, class, idField, id)
	if r == nil {
		r = store.Record{pk: u.NewID(class), "ownerUniqueId": u.OwnerUniqueID, idField: id, "havingCount": 0}
		u.Add(class, r)
	}
	r["havingCount"] = max(0, num(r["havingCount"])+n)
	return r
}

// counted maps item-like reward kinds to their UserData class, primary key and id field.
var counted = map[int][3]string{
	rewardRune:             {"RuneUserData", "runeUniqueId", "runeId"},
	rewardApPotion:         {"ApPotionUserData", "apPotionUniqueId", "apPotionId"},
	rewardGachaTicket:      {"GachaTicketUserData", "gachaTicketUniqueId", "gachaTicketId"},
	rewardExchangeItem:     {"ExchangeItemUserData", "exchangeItemUniqueId", "exchangeItemId"},
	rewardBoostItem:        {"BoostItemUserData", "boostItemUniqueId", "boostItemId"},
	rewardGachaPoint:       {"GachaPointUserData", "gachaPointUniqueId", "gachaPointId"},
	rewardUnitPersonalCore: {"UnitPersonalCoreUserData", "coreUniqueId", "unitId"},
}

// grant gives one reward to u. It returns a short description for the log, or an error for
// kinds the server doesn't know how to give.
func (s *Server) grant(u *store.User, kind, id, amount int, now int64) (string, error) {
	oid := u.OwnerUniqueID
	switch kind {
	case 0:
		return "", nil
	case rewardUnit:
		for i := 0; i < max(1, amount); i++ {
			s.giveUnit(u, id, now) // a duplicate becomes personal cores
		}
	case rewardEquipment:
		for i := 0; i < max(1, amount); i++ {
			s.addEquipment(u, id, now)
		}
	case rewardGameMoney:
		addGameMoney(u, int64(amount))
	case rewardFreePaymentStone:
		o := owner(u)
		o["freePaymentStoneCount"] = min(num(o["freePaymentStoneCount"])+amount, freePaymentStoneLimit)
	case rewardItemPack:
		pack := s.byID("ItemPack", id)
		if pack == nil {
			return "", fmt.Errorf("item pack %d unknown", id)
		}
		for i := 0; i < max(1, amount); i++ {
			for _, c := range s.where("ItemPackContents", "itemPackContentsGroupId", num(pack["itemPackContentsGroupId"])) {
				if _, err := s.grant(u, num(c["rewardKind"]), num(c["rewardId"]), num(c["rewardAmount"]), now); err != nil {
					return "", err
				}
			}
		}
	case rewardMyPageBackground:
		if find(u, "MyPageBackgroundUserData", "myPageBackgroundId", id) == nil {
			u.Add("MyPageBackgroundUserData", store.Record{"myPageBackgroundUniqueId": u.NewID("MyPageBackgroundUserData"),
				"ownerUniqueId": oid, "myPageBackgroundId": id})
		}
	case rewardAlias:
		if find(u, "AliasUserData", "aliasId", id) == nil {
			u.Add("AliasUserData", store.Record{"aliasUniqueId": u.NewID("AliasUserData"), "ownerUniqueId": oid, "aliasId": id})
		}
	case rewardEventUserIcon:
		if find(u, "EventUserIconUserData", "iconId", id) == nil {
			u.Add("EventUserIconUserData", store.Record{"iconUniqueId": u.NewID("EventUserIconUserData"),
				"ownerUniqueId": oid, "iconId": id})
		}
	default:
		c, ok := counted[kind]
		if !ok {
			return "", fmt.Errorf("reward kind %d not supported", kind)
		}
		addCount(u, c[0], c[1], c[2], id, amount)
	}
	return fmt.Sprintf("%d:%d×%d", kind, id, amount), nil
}

// addUnit gives a unit (and its character record on first copy).
func (s *Server) addUnit(u *store.User, unitID int, now int64) store.Record {
	oid := u.OwnerUniqueID
	obtained := 1
	for _, r := range u.Records["UnitUserData"] {
		if num(r["unitId"]) == unitID {
			obtained++
		}
	}
	r := store.Record{"unitUniqueId": u.NewID("UnitUserData"), "ownerUniqueId": oid, "unitId": unitID,
		"unitLevelId": 1, "experience": 0, "coreLevelId": 1, "acquiredTime": float64(now), "obtainedCount": obtained,
		"spiritGrade": 0, "levelBreakCount": 0}
	u.Add("UnitUserData", r)
	if ur := s.byID("Unit", unitID); ur != nil {
		if c := num(ur["characterId"]); c != 0 && find(u, "UnitCharacterUserData", "characterId", c) == nil {
			u.Add("UnitCharacterUserData", store.Record{"characterUniqueId": u.NewID("UnitCharacterUserData"),
				"ownerUniqueId": oid, "characterId": c, "characterRank": s.characterRank(u, c)})
		}
	}
	owner(u)["havingUnitCount"] = len(u.Records["UnitUserData"])
	return r
}

// addEquipment gives one equipment and counts it in EquipmentRecordUserData.
func (s *Server) addEquipment(u *store.User, equipmentID int, now int64) store.Record {
	oid := u.OwnerUniqueID
	rec := find(u, "EquipmentRecordUserData", "equipmentId", equipmentID)
	if rec == nil {
		rec = store.Record{"equipmentRecordUniqueId": u.NewID("EquipmentRecordUserData"), "ownerUniqueId": oid,
			"equipmentId": equipmentID, "obtainedCount": 0, "growthConsumedCountCsv": ""}
		u.Add("EquipmentRecordUserData", rec)
	}
	rec["obtainedCount"] = num(rec["obtainedCount"]) + 1
	orec := ownerRecord(u)
	orec["equipmentObtainedCount"] = num(orec["equipmentObtainedCount"]) + 1
	r := store.Record{"equipmentUniqueId": u.NewID("EquipmentUserData"), "ownerUniqueId": oid,
		"equipmentId": equipmentID, "equipmentLevelId": 1, "experience": 0, "limitBreakCount": 0,
		"acquiredTime": float64(now), "locking": false, "obtainedNumber": num(orec["equipmentObtainedCount"]),
		"forgingEnchantUniqueId": 0}
	u.Add("EquipmentUserData", r)
	return r
}

// levelFor returns the highest level of a level table (id field, needTotalExperience) reached
// with exp, capped at maxLevel (0 = no cap).
func (s *Server) levelFor(table, idField string, exp, maxLevel int) int {
	lv := 1
	for _, r := range s.rows(table) {
		id := num(r[idField])
		if maxLevel > 0 && id > maxLevel {
			continue
		}
		if num(r["needTotalExperience"]) <= exp && id > lv {
			lv = id
		}
	}
	return lv
}

// needExp returns needTotalExperience of a level (or -1).
func (s *Server) needExp(table string, level int) int {
	if r := s.byID(table, level); r != nil {
		return num(r["needTotalExperience"])
	}
	return -1
}

// addUserExp adds owner experience. On a level up AP is refilled by the new level's maxAp
// (on top of the current AP, as the game shows it). Returns the levels gained.
func (s *Server) addUserExp(u *store.User, exp int, now int64) int {
	o := owner(u)
	maxLv := len(s.rows("UserLevel"))
	total := num(o["userExperience"]) + exp
	if capExp := s.needExp("UserLevel", maxLv); capExp >= 0 && total > capExp {
		total = capExp
	}
	old := max(1, num(o["userLevelId"]))
	lv := max(old, s.levelFor("UserLevel", "userLevelId", total, 0))
	ap := s.nowAp(o, now)
	o["userExperience"] = total
	if lv > old {
		o["userLevelId"] = lv
		s.setAp(o, ap+s.maxAp(o), now)
	}
	return lv - old
}

// maxUnitLevel is UnitUserData.getCurrentMaxUnitLevelId → UnitMasterData.getMaxUnitLevelId
// (0x1ebb260): UnitRarity.maxUnitLevelId + LevelBreakBasicSettings.maxLevelOnePlus × levelBreakCount
// (100 + 10 per break, up to 150). 0 if the unit is unknown.
func (s *Server) maxUnitLevel(unit store.Record) int {
	ur := s.byID("Unit", num(unit["unitId"]))
	if ur == nil {
		return 0
	}
	rr := s.byID("UnitRarity", num(ur["unitRarityId"]))
	if rr == nil {
		return 0
	}
	plus := 0
	if lb := s.byID("LevelBreakBasicSettings", levelBreakSettingsCommon); lb != nil {
		plus = num(lb["maxLevelOnePlus"])
	}
	return num(rr["maxUnitLevelId"]) + plus*num(unit["levelBreakCount"])
}

// addUnitExp adds experience to one unit, capped at its current maximum level (maxUnitLevel), and
// updates its character's rank (some unit levels raise it).
func (s *Server) addUnitExp(u *store.User, unit store.Record, exp int) {
	maxLv := s.maxUnitLevel(unit)
	total := num(unit["experience"]) + exp
	if maxLv > 0 {
		if capExp := s.needExp("UnitLevel", maxLv); capExp >= 0 && total > capExp {
			total = capExp
		}
	}
	unit["experience"] = total
	old := num(unit["unitLevelId"])
	lv := max(old, s.levelFor("UnitLevel", "unitLevelId", total, maxLv))
	unit["unitLevelId"] = lv
	if lv > old {
		s.refreshCharacterRank(u, num(unit["unitId"]))
	}
}

// partyUnits returns the unit records in a party's six slots.
func partyUnits(u *store.User, party store.Record) []store.Record {
	var out []store.Record
	for i := 1; i <= 6; i++ {
		if uid := num(party[fmt.Sprintf("unitUniqueId%d", i)]); uid != 0 {
			if r := find(u, "UnitUserData", "unitUniqueId", uid); r != nil {
				out = append(out, r)
			}
		}
	}
	return out
}

// reqUser is the authenticated user of a call, or an error code.
func (c *call) reqUser() (*store.User, int) {
	if c.user == nil {
		return nil, ErrOwnerAuthenticationFailed
	}
	return c.user, ErrNone
}

// update runs fn under the store lock; any error becomes c.note and DbConnectFailed.
func (s *Server) update(c *call, fn func() int) int {
	code := ErrNone
	err := s.store.Update(func() error {
		code = fn()
		return nil
	})
	if err != nil {
		c.note = strings.TrimSpace(c.note + " save: " + err.Error())
		return ErrDbConnectFailed
	}
	return code
}
