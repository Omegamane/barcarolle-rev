package server

// Raid events (レイドイベント, Phase 6): a player summons a raid boss from the event map
// (RaidEventStory battle nodes), fights it in 70-second rounds until its HP is gone, and is
// rewarded by their share of the damage. Other players join through relief requests. The original
// ran this across all players; here every local player of this server can join, and a solo player
// simply beats the boss alone (contribution SS). RaidEvent/RaidEventStory rows follow the event
// rotation (internal/master/rotation.go).
//
//   - RaidEventStoryRead {raidEventStoryId} -> OwnerInfo, RaidEventStoryProgress,
//     GeneralPresentList: adventure parts; the first read sends the node's first reward to the
//     presents. Nodes open by openRequiredStoryId (read) and openRequiredBossId/DefeatedCount.
//   - RaidQuestBossRegister {raidQuestKind, raidQuestBossId, raidQuestDifficulty,
//     appearanceNumber, raidEventStoryId} -> RaidQuestBossRecordList + the kind's boss list: the
//     client (RaidQuestFightableBossSelectTask) summons a boss when it has none to fight, and finds
//     the new one as the boss missing from its previous list. Daily entry limit per difficulty
//     (-1 = none).
//   - RaidQuestStart / RaidQuestReliefStart {raidQuestKind, raidQuestBossUniqueId, partyUniqueId,
//     freeChallengeRequired} -> BattleSession (+ RaidQuestBossRecordList).
//   - RaidQuestFinish {battleSessionToken, damageValue?, partyRecordBinary, freeChallengeRequired}
//     -> OwnerInfo, UnitList, UnitCharacterList, BattleSession, RaidQuestBossRecordList, DailyInfo,
//     RaidEventStoryProgress.
//   - RaidQuestRewardReceive {raidQuestKind, raidQuestBossUniqueId, dropBonusBinary} -> {datas:
//     [rewardKind, rewardId, rewardAmount, treasureBoxId]}; refetch RaidQuestBossRecordList,
//     RaidEventStoryProgress.
//   - RaidQuestBossListFetch {raidQuestKind} -> {header, datas} of RaidQuestBossUserData.
//   - RaidQuestReliefRequest {raidQuestKind, raidQuestBossUniqueId, bossFilterId},
//     RaidQuestReliefRequestLotteryDraw {...} -> {header, datas} of RaidQuestReliefRequestUserData,
//     RaidQuestReliefRecordUpdate {raidQuestKind, bossUniqueIdCsv} (OwnerRecordUserData
//     .reliefRaidEventBossUniqueIdCsv), RaidQuestBossUnregister, RaidQuestBossRecordClean.
//
// Client rules copied here:
//   - Boss max HP = Enemy.hp of the difficulty's wave boss (RaidQuestBossMasterData
//     .getBossEnemyData: wave → WaveBoss group, BOSS_INDEX 0 → WaveEnemy → Enemy).
//   - Contribution rate = trunc(damage × 10000 / maxHp); level = the highest
//     RaidQuestContributionLevel whose needContributionRate it reaches (C 0, B 500, A 1000,
//     S 2000, SS 3000), D without damage (RaidQuestContributionUtility).
//   - A boss is fightable while Appearing (1) with remainingHp ≥ 1 and not escaped; its own
//     player fights it, others by relief; rewards are receivable once Defeated (2) or Escaped (3) by
//     players in its damage log who aren't in its reward log (RaidQuestBossUserData.is*).
//   - A free challenge is used while the day's challenge count of the boss (all difficulties,
//     RaidQuestBossRecordUserDataMap.calculateDailyChallengeCount) is below
//     dailyFreeChallengeableCount; otherwise a fight costs the common RaidQuestBattleSettings AP.
//   - Logs (damageLogBinary, rewardReceiveLogBinary, defeatAccumulationLogBinary) are hex text of
//     entries [u16 LE length][msgpack array]: damage [s32 owner, s64 damage, float64 time], the
//     others [s32 owner] (RaidQuest*LogUtility).
//
// Guessed: AP is charged at the finish (as in other quests), a challenge counts at the start; the
// reward is the contribution level's RaidQuestReward group (plus the entry group), each row by its
// appearanceRate, straight to the inventory, for an escaped boss too (the client has one claim path for
// both), which doesn't count as a defeat; the battle node's clearCount and the boss record's
// defeatedCount (which opens the episodes) count when a player receives a defeated boss's reward;
// bosses are dropped a day after they are defeated or escaped or the event ends; a new instance of
// a rotated raid starts the boss records over (not the story progress, which Memories reads).

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrRaidQuestBossNotExists                = 21006
	ErrRaidQuestBossRegisterConditionNg      = 32000
	ErrRaidQuestBossRegisterTermNg           = 32001
	ErrRaidQuestBossRegisterLimitCount       = 32002
	ErrRaidQuestBossUnregisterConditionNg    = 32050
	ErrRaidQuestStartConditionNg             = 32100
	ErrRaidQuestStartApShortage              = 32101
	ErrRaidQuestStartTermNg                  = 32102
	ErrRaidQuestStartBossNotExists           = 32103
	ErrRaidQuestFinishConditionNg            = 32350
	ErrRaidQuestFinishApShortage             = 32351
	ErrRaidQuestFinishFightExpired           = 32354
	ErrRaidQuestReliefRequestConditionNg     = 32400
	ErrRaidQuestReliefStartConditionNg       = 32500
	ErrRaidQuestReliefStartApShortage        = 32501
	ErrRaidQuestReliefStartTermNg            = 32502
	ErrRaidQuestReliefStartBossNotExists     = 32503
	ErrRaidQuestRewardReceiveConditionNg     = 32600
	ErrRaidQuestRewardReceiveAlreadyReceived = 32601
	ErrRaidQuestBossRecordCleanConditionNg   = 32610
	ErrRaidEventStoryReadConditionNg         = 30700

	raidBossAppearing = 1
	raidBossDefeated  = 2
	raidBossEscaped   = 3

	raidBossClass    = "RaidQuestBossUserData"
	raidRecordClass  = "RaidQuestBossRecordUserData"
	raidStoryClass   = "RaidEventStoryProgressUserData"
	raidReliefClass  = "RaidQuestReliefRequestUserData"
	raidCleanDelay   = 86400 // RaidQuestConst DEFEATED/ESCAPED/EVENT_END_CLEAN_DELAY_SECONDS
	raidFightSlack   = 600   // a finish later than the time limit + this is refused
	raidStoryPresent = "レイドイベント 初回報酬"

	// server-only fields
	raidKindField     = "raidQuestKind"
	raidDefeatTime    = "defeatTime"
	raidDamageLog     = "damageLogJson"     // [[owner, damage, time]...]
	raidRewardLog     = "rewardLogJson"     // [owner...]
	raidDefeatLog     = "defeatLogJson"     // [owner...]
	raidSessionFree   = "raidFreeChallenge" // in the battle session
	raidInstanceField = "instanceStart"     // RaidEvent openStartTime of a record's instance
)

func init() {
	handlers["RaidEventStoryRead"] = handleRaidEventStoryRead
	handlers["RaidEventStoryProgressFetch"] = handleRaidRollThenGeneric
	handlers["RaidQuestBossRecordListFetch"] = handleRaidRollThenGeneric
	handlers["RaidQuestBossRegister"] = handleRaidQuestBossRegister
	handlers["RaidQuestBossUnregister"] = handleRaidQuestBossUnregister
	handlers["RaidQuestBossListFetch"] = handleRaidQuestBossListFetch
	handlers["RaidQuestStart"] = handleRaidQuestStart
	handlers["RaidQuestReliefStart"] = handleRaidQuestStart
	handlers["RaidQuestFinish"] = handleRaidQuestFinish
	handlers["RaidQuestRewardReceive"] = handleRaidQuestRewardReceive
	handlers["RaidQuestReliefRequest"] = handleRaidQuestReliefRequest
	handlers["RaidQuestReliefRequestLotteryDraw"] = handleRaidQuestReliefRequestLotteryDraw
	handlers["RaidQuestReliefRecordUpdate"] = handleRaidQuestReliefRecordUpdate
	handlers["RaidQuestBossRecordClean"] = handleRaidQuestBossRecordClean
	handlers["TargetRaidQuestBossInfoFetch"] = handleTargetRaidQuestBossInfoFetch
}

// ---- master data helpers

// raidDiffField picks a RaidQuestBoss field by difficulty: beginner / intermediate / advanced.
func raidDiffField(boss row, diff int, suffix string) any {
	prefix := map[int]string{1: "beginner", 2: "intermediate", 3: "advanced"}[diff]
	if prefix == "" {
		return nil
	}
	return boss[prefix+suffix]
}

func (s *Server) raidBossMaxHp(boss row, diff int) int64 {
	wave := s.byID("Wave", num(raidDiffField(boss, diff, "WaveId")))
	if wave == nil {
		return 0
	}
	bosses := s.where("WaveBoss", "bossGroupId", num(wave["bossGroupId"]))
	if len(bosses) == 0 {
		return 0
	}
	slices.SortFunc(bosses, func(a, b row) int { return num(a["bossId"]) - num(b["bossId"]) })
	we := s.byID("WaveEnemy", num(bosses[0]["waveEnemyId"]))
	if we == nil {
		return 0
	}
	if e := s.byID("Enemy", num(we["enemyId"])); e != nil {
		return int64(toFloat(e["hp"]))
	}
	return 0
}

// raidContributionLevel is RaidQuestContributionUtility.judgeContributionLevel (1 = D ... 6 = SS).
func (s *Server) raidContributionLevel(damage, maxHp int64) int {
	if damage <= 0 || maxHp <= 0 {
		return 1
	}
	rate := int(math.Trunc(float64(damage) * 10000 / float64(maxHp)))
	level := 1
	for _, r := range s.rows("RaidQuestContributionLevel") {
		if rate >= num(r["needContributionRate"]) && num(r["raidQuestContributionLevelId"]) > level {
			level = num(r["raidQuestContributionLevelId"])
		}
	}
	return level
}

func (s *Server) raidEventOf(boss row) row { return s.byID("RaidEvent", num(boss["raidEventId"])) }

func (s *Server) raidBattleAp() int {
	if r := s.byID("RaidQuestBattleSettings", 1); r != nil {
		return num(r["consumedAp"])
	}
	return 20
}

// ---- logs

func raidEntry(vals ...any) []byte {
	m := []byte{0x90 | byte(len(vals))}
	for _, v := range vals {
		switch x := v.(type) {
		case int32:
			m = append(m, 0xd2)
			m = binary.BigEndian.AppendUint32(m, uint32(x))
		case int64:
			m = append(m, 0xd3)
			m = binary.BigEndian.AppendUint64(m, uint64(x))
		case float64:
			m = append(m, 0xcb)
			m = binary.BigEndian.AppendUint64(m, math.Float64bits(x))
		}
	}
	return append(binary.LittleEndian.AppendUint16(nil, uint16(len(m))), m...)
}

// raidLogBinary encodes log entries as the stored value of a byte[] field: hex (store) of the hex
// text the client decodes.
func raidLogBinary(entries [][]byte) string {
	var b []byte
	for _, e := range entries {
		b = append(b, e...)
	}
	return hex.EncodeToString([]byte(strings.ToUpper(hex.EncodeToString(b))))
}

type raidDamage struct {
	Owner  int     `json:"o"`
	Damage int64   `json:"d"`
	Time   float64 `json:"t"`
}

func raidDamages(b store.Record) []raidDamage {
	var out []raidDamage
	json.Unmarshal([]byte(fmt.Sprint(b[raidDamageLog])), &out)
	return out
}

func raidOwners(b store.Record, field string) []int {
	var out []int
	json.Unmarshal([]byte(fmt.Sprint(b[field])), &out)
	return out
}

// raidSetLogs writes the server-side logs and their client binaries.
func raidSetLogs(b store.Record, damages []raidDamage, rewarded, defeated []int) {
	j, _ := json.Marshal(damages)
	b[raidDamageLog] = string(j)
	var es [][]byte
	for _, d := range damages {
		es = append(es, raidEntry(int32(d.Owner), d.Damage, d.Time))
	}
	b["damageLogBinary"] = raidLogBinary(es)
	for _, l := range []struct {
		field, bin string
		owners     []int
	}{{raidRewardLog, "rewardReceiveLogBinary", rewarded}, {raidDefeatLog, "defeatAccumulationLogBinary", defeated}} {
		j, _ := json.Marshal(l.owners)
		b[l.field] = string(j)
		es = nil
		for _, o := range l.owners {
			es = append(es, raidEntry(int32(o)))
		}
		b[l.bin] = raidLogBinary(es)
	}
}

func raidDamageBy(damages []raidDamage, owner int) int64 {
	var t int64
	for _, d := range damages {
		if d.Owner == owner {
			t += d.Damage
		}
	}
	return t
}

// ---- state

// raidRollBoss marks an appearing boss escaped once its escape time has passed.
func raidRollBoss(b store.Record, now int64) {
	if num(b["raidQuestBossState"]) == raidBossAppearing && float64(now) >= toFloat(b["escapeTime"]) {
		b["raidQuestBossState"] = raidBossEscaped
	}
}

func raidFightable(b store.Record, now int64) bool {
	raidRollBoss(b, now)
	return num(b["raidQuestBossState"]) == raidBossAppearing && num(b["remainingHp"]) >= 1
}

// raidPrune drops a player's bosses a day after they were defeated, escaped, or their event ended.
func (s *Server) raidPrune(u *store.User, now int64) {
	remove(u, raidBossClass, func(b store.Record) bool {
		raidRollBoss(b, now)
		switch num(b["raidQuestBossState"]) {
		case raidBossDefeated:
			if toFloat(b[raidDefeatTime])+raidCleanDelay < float64(now) {
				return true
			}
		case raidBossEscaped:
			if toFloat(b["escapeTime"])+raidCleanDelay < float64(now) {
				return true
			}
		}
		if boss := s.byID("RaidQuestBoss", num(b["raidQuestBossId"])); boss != nil {
			if ev := s.raidEventOf(boss); ev == nil || toFloat(ev["openStartTime"]) > toFloat(b["appearanceTime"]) ||
				toFloat(ev["buyableEndTime"])+raidCleanDelay < float64(now) {
				return true // event over, or the boss is from an earlier instance
			}
		}
		return false
	})
	remove(u, raidReliefClass, func(r store.Record) bool { return toFloat(r["expiredTime"]) < float64(now) })
}

// raidRollRecords starts boss records over for a new instance of their event, and applies the
// 05:00 daily reset. Story progress is kept: it is also what the Memories screen reads (a story read
// once stays read), and its first rewards are paid once ever.
func (s *Server) raidRollRecords(u *store.User, now time.Time) {
	s.counters(u, now) // daily reset (resetRaidDaily)
	for _, r := range u.Records[raidRecordClass] {
		if boss := s.byID("RaidQuestBoss", num(r["raidQuestBossId"])); boss != nil {
			if ev := s.raidEventOf(boss); ev != nil && toFloat(r[raidInstanceField]) != toFloat(ev["openStartTime"]) {
				for _, k := range []string{"appearanceCount", "defeatedCount", "dailyEntryCount", "oneFightDefeatedCount", "dailyChallengeCount"} {
					r[k] = 0
				}
				r[raidInstanceField] = toFloat(ev["openStartTime"])
			}
		}
	}
	s.raidPrune(u, now.Unix())
}

// resetRaidDaily clears the raid daily counts (called at the 05:00 day change).
func resetRaidDaily(u *store.User) {
	for _, r := range u.Records[raidRecordClass] {
		r["dailyEntryCount"], r["dailyChallengeCount"] = 0, 0
	}
}

func (s *Server) raidRecord(u *store.User, bossID, diff int) store.Record {
	for _, r := range u.Records[raidRecordClass] {
		if num(r["raidQuestBossId"]) == bossID && num(r["raidQuestDifficulty"]) == diff {
			return r
		}
	}
	inst := 0.0
	if boss := s.byID("RaidQuestBoss", bossID); boss != nil {
		if ev := s.raidEventOf(boss); ev != nil {
			inst = toFloat(ev["openStartTime"])
		}
	}
	r := store.Record{"raidQuestBossRecordUniqueId": u.NewID(raidRecordClass), "ownerUniqueId": u.OwnerUniqueID,
		"raidQuestBossId": bossID, "raidQuestDifficulty": diff, "appearanceCount": 0, "defeatedCount": 0,
		"dailyEntryCount": 0, "oneFightDefeatedCount": 0, "dailyChallengeCount": 0, raidInstanceField: inst}
	u.Add(raidRecordClass, r)
	return r
}

func raidDailyChallenges(u *store.User, bossID int) int {
	n := 0
	for _, r := range u.Records[raidRecordClass] {
		if num(r["raidQuestBossId"]) == bossID {
			n += num(r["dailyChallengeCount"])
		}
	}
	return n
}

func raidDefeated(u *store.User, bossID int) int {
	n := 0
	for _, r := range u.Records[raidRecordClass] {
		if num(r["raidQuestBossId"]) == bossID {
			n += num(r["defeatedCount"])
		}
	}
	return n
}

func (s *Server) raidStory(u *store.User, storyID int) store.Record {
	if p := find(u, raidStoryClass, "raidEventStoryId", storyID); p != nil {
		return p
	}
	p := store.Record{"raidEventStoryProgressUniqueId": u.NewID(raidStoryClass), "ownerUniqueId": u.OwnerUniqueID,
		"raidEventStoryId": storyID, "clearCount": 0}
	u.Add(raidStoryClass, p)
	return p
}

// raidStoryOpen: the node's open term and requirements (RaidEventStoryMasterData).
func (s *Server) raidStoryOpen(u *store.User, st row, now int64) (bool, string) {
	t := float64(now)
	if t < toFloat(st["openStartTime"]) || t > toFloat(st["openEndTime"]) {
		return false, "out of term"
	}
	if req := num(st["openRequiredStoryId"]); req != 0 {
		if p := find(u, raidStoryClass, "raidEventStoryId", req); p == nil || num(p["clearCount"]) < 1 {
			return false, fmt.Sprintf("needs story %d", req)
		}
	}
	if b := num(st["openRequiredBossId"]); b != 0 && raidDefeated(u, b) < num(st["openRequiredDefeatedCount"]) {
		return false, fmt.Sprintf("needs %d defeats of boss %d (%d)", num(st["openRequiredDefeatedCount"]), b, raidDefeated(u, b))
	}
	return true, ""
}

// raidFindBoss finds a boss among the local players (users read before the lock).
func raidFindBoss(users []*store.User, uid int) (*store.User, store.Record) {
	for _, u := range users {
		if r := find(u, raidBossClass, "raidQuestBossUniqueId", uid); r != nil {
			return u, r
		}
	}
	return nil, nil
}

// ---- handlers

func handleRaidRollThenGeneric(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	now := s.cfg.Now()
	if code := s.update(c, func() int { s.raidRollRecords(u, now); return ErrNone }); code != ErrNone {
		return nil, code
	}
	m, note := s.shapeResponse(c.ep, u)
	c.note = note
	return m, ErrNone
}

func handleRaidEventStoryRead(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("raidEventStoryId")
	st := s.byID("RaidEventStory", id)
	if st == nil {
		return nil, ErrRaidEventStoryReadConditionNg
	}
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		s.raidRollRecords(u, now)
		if ok, why := s.raidStoryOpen(u, st, now.Unix()); !ok {
			c.note = fmt.Sprintf("raid story %d: %s", id, why)
			return ErrRaidEventStoryReadConditionNg
		}
		p := s.raidStory(u, id)
		p["clearCount"] = num(p["clearCount"]) + 1
		first := ""
		if k := num(st["firstRewardKind"]); k != 0 && num(p["clearCount"]) == 1 {
			sendPresent(u, k, num(st["firstRewardId"]), num(st["firstRewardAmount"]), raidStoryPresent, now)
			first = fmt.Sprintf(", first reward %d:%d×%d to the presents", k, num(st["firstRewardId"]), num(st["firstRewardAmount"]))
		}
		c.note = fmt.Sprintf("raid story %d (%v) read %d times%s", id, st["name"], num(p["clearCount"]), first)
		return ErrNone
	})
}

func handleRaidQuestBossRegister(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	kind, _ := c.int("raidQuestKind")
	bossID, _ := c.int("raidQuestBossId")
	diff, _ := c.int("raidQuestDifficulty")
	appearance, _ := c.int("appearanceNumber")
	storyID, _ := c.int("raidEventStoryId")
	boss, st := s.byID("RaidQuestBoss", bossID), s.byID("RaidEventStory", storyID)
	if boss == nil || st == nil || num(st["raidQuestBossId"]) != bossID || num(st["raidQuestDifficulty"]) != diff {
		c.note = fmt.Sprintf("boss %d difficulty %d not on story %d", bossID, diff, storyID)
		return nil, ErrRaidQuestBossRegisterConditionNg
	}
	maxHp := s.raidBossMaxHp(boss, diff)
	if maxHp <= 0 {
		c.note = "no boss HP"
		return nil, ErrRaidQuestBossRegisterConditionNg
	}
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		s.raidRollRecords(u, now)
		if ok, why := s.raidStoryOpen(u, st, now.Unix()); !ok {
			c.note = why
			if why == "out of term" {
				return ErrRaidQuestBossRegisterTermNg
			}
			return ErrRaidQuestBossRegisterConditionNg
		}
		rec := s.raidRecord(u, bossID, diff)
		if limit := num(raidDiffField(boss, diff, "DailyEntryLimitCount")); limit >= 0 && num(rec["dailyEntryCount"]) >= limit {
			return ErrRaidQuestBossRegisterLimitCount
		}
		rec["appearanceCount"] = num(rec["appearanceCount"]) + 1
		rec["dailyEntryCount"] = num(rec["dailyEntryCount"]) + 1
		uid := u.OwnerUniqueID*10000 + u.NewID(raidBossClass)%10000
		b := store.Record{"raidQuestBossUniqueId": uid, "originOwnerUniqueId": u.OwnerUniqueID, "raidQuestBossId": bossID,
			"raidQuestDifficulty": diff, "raidQuestBossState": raidBossAppearing, "appearanceTime": float64(now.Unix()),
			"remainingHp": maxHp, "escapeTime": float64(now.Unix() + int64(num(boss["escapeSeconds"]))),
			"appearedRaidEventStoryId": storyID, "reliefRequestCount": 0, "lastReliefRequestTime": float64(0),
			raidKindField: kind}
		raidSetLogs(b, nil, nil, nil)
		u.Add(raidBossClass, b)
		c.note = fmt.Sprintf("raid boss %d (difficulty %d, HP %d) summoned as %d, appearance %d (client said %d)",
			bossID, diff, maxHp, uid, num(rec["appearanceCount"]), appearance)
		return ErrNone
	})
}

func handleRaidQuestBossUnregister(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	uid, _ := c.int("raidQuestBossUniqueId")
	return msgpack.Map{}, s.update(c, func() int {
		if find(u, raidBossClass, "raidQuestBossUniqueId", uid) == nil {
			return ErrRaidQuestBossUnregisterConditionNg
		}
		remove(u, raidBossClass, func(r store.Record) bool { return num(r["raidQuestBossUniqueId"]) == uid })
		c.note = fmt.Sprintf("raid boss %d removed", uid)
		return ErrNone
	})
}

// RaidQuestBossListFetch: the player's own bosses of the kind and the bosses they have fought by relief.
func handleRaidQuestBossListFetch(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	kind, _ := c.int("raidQuestKind")
	now := s.cfg.Now()
	users := s.store.Users()
	datas := []any{}
	s.update(c, func() int {
		s.raidRollRecords(u, now)
		for _, o := range users {
			for _, b := range o.Records[raidBossClass] {
				raidRollBoss(b, now.Unix())
				if num(b[raidKindField]) != kind {
					continue
				}
				if o == u || raidDamageBy(raidDamages(b), u.OwnerUniqueID) > 0 {
					datas = append(datas, s.schemas.Row(raidBossClass, b))
				}
			}
		}
		return ErrNone
	})
	c.note = fmt.Sprintf("%d bosses", len(datas))
	return msgpack.Map{{Key: "header", Value: s.schemas.Header(raidBossClass)}, {Key: "datas", Value: datas}}, ErrNone
}

func handleRaidQuestStart(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	relief := c.ep == "RaidQuestReliefStart"
	errCond, errAp, errTerm, errBoss := ErrRaidQuestStartConditionNg, ErrRaidQuestStartApShortage, ErrRaidQuestStartTermNg, ErrRaidQuestStartBossNotExists
	if relief {
		errCond, errAp, errTerm, errBoss = ErrRaidQuestReliefStartConditionNg, ErrRaidQuestReliefStartApShortage, ErrRaidQuestReliefStartTermNg, ErrRaidQuestReliefStartBossNotExists
	}
	kind, _ := c.int("raidQuestKind")
	uid, _ := c.int("raidQuestBossUniqueId")
	partyID, _ := c.int("partyUniqueId")
	wantFree := false
	if v, ok := c.req.Get("freeChallengeRequired"); ok {
		wantFree = truthy(v)
	}
	now := s.cfg.Now()
	users := s.store.Users()
	return msgpack.Map{}, s.update(c, func() int {
		s.raidRollRecords(u, now)
		origin, b := raidFindBoss(users, uid)
		if b == nil || !raidFightable(b, now.Unix()) {
			c.note = fmt.Sprintf("boss %d not fightable", uid)
			return errBoss
		}
		if (origin == u) == relief {
			c.note = "own boss by relief, or another player's boss directly"
			return errCond
		}
		bossID, diff := num(b["raidQuestBossId"]), num(b["raidQuestDifficulty"])
		boss := s.byID("RaidQuestBoss", bossID)
		ev := s.raidEventOf(boss)
		if boss == nil || ev == nil {
			return errCond
		}
		if t := float64(now.Unix()); t < toFloat(ev["openStartTime"]) || t > toFloat(ev["openEndTime"]) {
			return errTerm
		}
		if find(u, "PartyUserData", "partyUniqueId", partyID) == nil {
			return ErrPartyNotExists
		}
		free := wantFree && raidDailyChallenges(u, bossID) < num(boss["dailyFreeChallengeableCount"])
		if !free {
			if ap := s.nowAp(owner(u), now.Unix()); ap < s.raidBattleAp() {
				c.note = fmt.Sprintf("AP %d < %d", ap, s.raidBattleAp())
				return errAp
			}
		}
		rec := s.raidRecord(u, bossID, diff)
		rec["dailyChallengeCount"] = num(rec["dailyChallengeCount"]) + 1
		waveID := num(raidDiffField(boss, diff, "WaveId"))
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		u.Add("BattleSessionUserData", store.Record{
			"battleSessionUniqueId": u.NewID("BattleSessionUserData"), "ownerUniqueId": u.OwnerUniqueID,
			"battleSessionToken": s.randToken(), "waveId": waveID, "battleRuleId": defaultBattleRuleID,
			"partyUniqueId": partyID, "partyEntryJson": "", "partyOnmyoSkillEntryJson": "",
			"raidQuestBossUniqueId": uid, "raidQuestKind": kind, "dropResultJson": "{}",
			"sessionStartTime": float64(now.Unix()), raidSessionFree: free,
		})
		c.note = fmt.Sprintf("raid boss %d (%d difficulty %d, HP %d) wave %d, free %v (fights today, all difficulties: %d)",
			uid, bossID, diff, num(b["remainingHp"]), waveID, free, raidDailyChallenges(u, bossID))
		return ErrNone
	})
}

func handleRaidQuestFinish(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	token := c.str("battleSessionToken")
	var damage int64
	if v, ok := c.req.Get("damageValue"); ok && v != nil {
		damage, _ = msgpack.Int(v)
	}
	now := s.cfg.Now()
	users := s.store.Users()
	return msgpack.Map{}, s.update(c, func() int {
		sess := session(u, token)
		if sess == nil || num(sess["raidQuestBossUniqueId"]) == 0 {
			c.note = "no raid session with this token"
			return ErrRaidQuestFinishConditionNg
		}
		uid := num(sess["raidQuestBossUniqueId"])
		_, b := raidFindBoss(users, uid)
		if b == nil {
			remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
			return ErrRaidQuestFinishFightExpired
		}
		boss := s.byID("RaidQuestBoss", num(b["raidQuestBossId"]))
		if boss == nil {
			return ErrRaidQuestFinishConditionNg
		}
		diff := num(b["raidQuestDifficulty"])
		if float64(now.Unix()) > toFloat(sess["sessionStartTime"])+70+raidFightSlack {
			remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
			c.note = "fight too old"
			return ErrRaidQuestFinishFightExpired
		}
		o := owner(u)
		free := truthy(sess[raidSessionFree])
		cost := 0
		if !free {
			cost = s.raidBattleAp()
			ap := s.nowAp(o, now.Unix())
			if ap < cost {
				return ErrRaidQuestFinishApShortage
			}
			s.setAp(o, ap-cost, now.Unix())
		}
		s.addUserExp(u, num(raidDiffField(boss, diff, "UserExperience")), now.Unix())
		if p := find(u, "PartyUserData", "partyUniqueId", num(sess["partyUniqueId"])); p != nil {
			for _, unit := range partyUnits(u, p) {
				s.addUnitExp(u, unit, num(raidDiffField(boss, diff, "UnitExperience")))
			}
		}
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })

		raidRollBoss(b, now.Unix())
		hp := int64(num(b["remainingHp"]))
		state := num(b["raidQuestBossState"])
		if state != raidBossAppearing || hp <= 0 {
			c.note = fmt.Sprintf("boss %d already %d: damage %d not counted", uid, state, damage)
			return ErrNone
		}
		damage = max(0, min(damage, hp))
		damages := append(raidDamages(b), raidDamage{u.OwnerUniqueID, damage, float64(now.Unix())})
		hp -= damage
		b["remainingHp"] = hp
		if hp <= 0 {
			b["raidQuestBossState"], b[raidDefeatTime] = raidBossDefeated, float64(now.Unix())
		}
		raidSetLogs(b, damages, raidOwners(b, raidRewardLog), raidOwners(b, raidDefeatLog))
		c.note = fmt.Sprintf("raid boss %d: damage %d, HP left %d%s; AP -%d (free %v)", uid, damage, hp,
			map[bool]string{true: ", DEFEATED", false: ""}[hp <= 0], cost, free)
		return ErrNone
	})
}

func handleRaidQuestRewardReceive(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	uid, _ := c.int("raidQuestBossUniqueId")
	bonusV, _ := c.req.Get("dropBonusBinary")
	bonusMoney, _ := dropBonus(bonusV)
	now := s.cfg.Now()
	users := s.store.Users()
	datas := []any{}
	code = s.update(c, func() int {
		_, b := raidFindBoss(users, uid)
		if b != nil {
			raidRollBoss(b, now.Unix())
		}
		// Defeated or escaped (RaidQuestBossUserData.isRewardReceivable, 0x10D0008).
		won := b != nil && num(b["raidQuestBossState"]) == raidBossDefeated
		if b == nil || !won && num(b["raidQuestBossState"]) != raidBossEscaped {
			c.note = fmt.Sprintf("boss %d neither defeated nor escaped", uid)
			return ErrRaidQuestRewardReceiveConditionNg
		}
		damages := raidDamages(b)
		mine := raidDamageBy(damages, u.OwnerUniqueID)
		if mine <= 0 && !slices.ContainsFunc(damages, func(d raidDamage) bool { return d.Owner == u.OwnerUniqueID }) {
			return ErrRaidQuestRewardReceiveConditionNg
		}
		rewarded, defeated := raidOwners(b, raidRewardLog), raidOwners(b, raidDefeatLog)
		if slices.Contains(rewarded, u.OwnerUniqueID) {
			return ErrRaidQuestRewardReceiveAlreadyReceived
		}
		bossID, diff := num(b["raidQuestBossId"]), num(b["raidQuestDifficulty"])
		boss := s.byID("RaidQuestBoss", bossID)
		if boss == nil {
			return ErrRaidQuestRewardReceiveConditionNg
		}
		maxHp := s.raidBossMaxHp(boss, diff)
		level := s.raidContributionLevel(mine, maxHp)
		var groups []int
		if t := s.byID("RaidQuestRewardTable", num(raidDiffField(boss, diff, "RewardTableId"))); t != nil {
			if g := num(t["entryRewardGroupId"]); g != 0 {
				groups = append(groups, g)
			}
			if f := map[int]string{2: "levelC", 3: "levelB", 4: "levelA", 5: "levelS", 6: "levelSS"}[level]; f != "" {
				if g := num(t[f+"RewardGroupId"]); g != 0 {
					groups = append(groups, g)
				}
			}
		}
		rng := s.newRng()
		var got []string
		for _, g := range groups {
			for _, r := range s.where("RaidQuestReward", "raidQuestRewardGroupId", g) {
				if rng.IntN(10000) >= num(r["appearanceRate"]) {
					continue
				}
				k, id, n := num(r["rewardKind"]), num(r["rewardId"]), num(r["rewardAmount"])
				if _, err := s.grant(u, k, id, n, now.Unix()); err != nil {
					got = append(got, err.Error())
					continue
				}
				datas = append(datas, msgpack.Map{{Key: "rewardKind", Value: k}, {Key: "rewardId", Value: id},
					{Key: "rewardAmount", Value: n}, {Key: "treasureBoxId", Value: num(r["treasureBoxId"])}})
				got = append(got, fmt.Sprintf("%d:%d×%d", k, id, n))
			}
		}
		addGameMoney(u, int64(bonusMoney))
		rec := s.raidRecord(u, bossID, diff)
		if won && !slices.Contains(defeated, u.OwnerUniqueID) {
			defeated = append(defeated, u.OwnerUniqueID)
			rec["defeatedCount"] = num(rec["defeatedCount"]) + 1
			if len(damages) == 1 {
				rec["oneFightDefeatedCount"] = num(rec["oneFightDefeatedCount"]) + 1
			}
			if st := num(b["appearedRaidEventStoryId"]); st != 0 {
				p := s.raidStory(u, st)
				p["clearCount"] = num(p["clearCount"]) + 1
			}
		}
		rewarded = append(rewarded, u.OwnerUniqueID)
		raidSetLogs(b, damages, rewarded, defeated)
		c.note = fmt.Sprintf("raid boss %d%s: damage %d of %d (level %d), defeats of boss %d: %d, rewards %v",
			uid, map[bool]string{false: " (escaped)"}[won], mine, maxHp, level, bossID, raidDefeated(u, bossID), got)
		return ErrNone
	})
	if code != ErrNone {
		return nil, code
	}
	return msgpack.Map{{Key: "datas", Value: datas}}, ErrNone
}

func handleRaidQuestReliefRequest(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	uid, _ := c.int("raidQuestBossUniqueId")
	filter, _ := c.int("bossFilterId")
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		b := find(u, raidBossClass, "raidQuestBossUniqueId", uid)
		if b == nil || !raidFightable(b, now.Unix()) || num(b["reliefRequestCount"]) >= 1 {
			return ErrRaidQuestReliefRequestConditionNg
		}
		b["reliefRequestCount"] = num(b["reliefRequestCount"]) + 1
		b["lastReliefRequestTime"] = float64(now.Unix())
		u.Add(raidReliefClass, store.Record{"raidQuestReliefRequestUniqueId": u.OwnerUniqueID*10000 + u.NewID(raidReliefClass)%10000,
			"originOwnerUniqueId": u.OwnerUniqueID, "raidQuestBossUniqueId": uid, "bossFilterId": filter,
			"expiredTime": b["escapeTime"]})
		c.note = fmt.Sprintf("relief requested for boss %d", uid)
		return ErrNone
	})
}

// RaidQuestReliefRequestLotteryDraw: the other local players' open relief requests. Sent without
// a session (fetchPolicy 1, auth false), so "other" means other than the latest signed-in player.
func handleRaidQuestReliefRequestLotteryDraw(s *Server, c *call) (any, int) {
	u := c.user
	if u == nil {
		u = s.lastUser.Load()
	}
	limit, _ := c.int("lotteryUnitCount")
	now := s.cfg.Now().Unix()
	users := s.store.Users()
	datas := []any{}
	s.update(c, func() int {
		for _, o := range users {
			if o == u {
				continue
			}
			for _, r := range o.Records[raidReliefClass] {
				if _, b := raidFindBoss([]*store.User{o}, num(r["raidQuestBossUniqueId"])); b != nil && raidFightable(b, now) &&
					(limit <= 0 || len(datas) < limit) {
					datas = append(datas, s.schemas.Row(raidReliefClass, r))
				}
			}
		}
		return ErrNone
	})
	c.note = fmt.Sprintf("%d relief requests", len(datas))
	return msgpack.Map{{Key: "header", Value: s.schemas.Header(raidReliefClass)}, {Key: "datas", Value: datas}}, ErrNone
}

// TargetRaidQuestBossInfoFetch {raidQuestKind, raidQuestBossUniqueIds}: those bosses, whoever summoned
// them (auth false, no session: a public read by id). The boss list popup and the battle result read
// HP left and damage from here.
func handleTargetRaidQuestBossInfoFetch(s *Server, c *call) (any, int) {
	ids := c.ints("raidQuestBossUniqueIds")
	now := s.cfg.Now().Unix()
	users := s.store.Users()
	datas := []any{}
	s.update(c, func() int {
		for _, id := range ids {
			if _, b := raidFindBoss(users, id); b != nil {
				raidRollBoss(b, now)
				datas = append(datas, s.schemas.Row(raidBossClass, b))
			}
		}
		return ErrNone
	})
	c.note = fmt.Sprintf("%d of %d bosses", len(datas), len(ids))
	return msgpack.Map{{Key: "header", Value: s.schemas.Header(raidBossClass)}, {Key: "datas", Value: datas}}, ErrNone
}

func handleRaidQuestReliefRecordUpdate(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	csv := c.str("bossUniqueIdCsv")
	return msgpack.Map{}, s.update(c, func() int {
		ownerRecord(u)["reliefRaidEventBossUniqueIdCsv"] = csv
		c.note = "relief record: " + csv
		return ErrNone
	})
}

func handleRaidQuestBossRecordClean(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	rid, _ := c.int("recordUniqueId")
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		r := find(u, raidRecordClass, "raidQuestBossRecordUniqueId", rid)
		if r == nil {
			return ErrRaidQuestBossRecordCleanConditionNg
		}
		if boss := s.byID("RaidQuestBoss", num(r["raidQuestBossId"])); boss != nil {
			if ev := s.raidEventOf(boss); ev != nil && toFloat(ev["buyableEndTime"]) >= float64(now) &&
				toFloat(r[raidInstanceField]) == toFloat(ev["openStartTime"]) {
				c.note = "event not over"
				return ErrRaidQuestBossRecordCleanConditionNg
			}
		}
		remove(u, raidRecordClass, func(x store.Record) bool { return num(x["raidQuestBossRecordUniqueId"]) == rid })
		c.note = "raid record " + strconv.Itoa(rid) + " cleaned"
		return ErrNone
	})
}
