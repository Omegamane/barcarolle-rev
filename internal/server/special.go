package server

// Special quests (Phase 6): the daily item, money (PAC) and memory collection battles.
//
// SpecialQuestStart {specialQuestId, partyUniqueId} → refetch OwnerInfo, BattleSession.
// SpecialQuestSucceed {battleSessionToken, dropBonusBinary} → OwnerInfo, SpecialQuestProgress,
// BattleSession, DailyInfo, WeeklyInfo, UnitList, UnitCharacterList. SpecialQuestFail
// {battleSessionToken} refetches nothing. SpecialQuestChallengeRecovery {specialQuestId,
// recoveryRunNumber} → OwnerInfo, ChargedPaymentStoneList, SpecialQuestProgress.
//
// Client rules copied here:
//   - SpecialQuestMasterData.isOpen (0x10a0378): openStartTime <= now <= openEndTime, and the
//     weekday of (now - 5h) local time is in openDayOfWeekTargets (bit 1<<weekday, Sunday = 1;
//     0 = never, 255 = always).
//   - SpecialQuestProgressUserData.isBonusedDailyChallengeLimitCountOver: limit >= 0 &&
//     limit <= dailyChallengeCount, where limit = dailyChallengeLimitCount (+ passport plus,
//     not modelled: every passport has ended). Negative = unlimited (all 19 cached quests).
//   - getChallengeRecoveryRunNumber = dailyChallengeRecoveryCount + 1; its price is the
//     SpecialQuestChallengeRecovery row of the quest's challengeRecoveryGroupId with
//     topRunNumber <= run <= endRunNumber (-1 = no end).
//
// Guessed: a challenge is counted at Succeed (not Start), a recovery sets dailyChallengeCount
// back to 0, and both daily counts reset at the 05:00 day change (the record has no time field;
// counters() does it). No cached quest has a limit or a recovery group, so neither is reachable.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrSpecialQuestStartConditionNg             = 31500
	ErrSpecialQuestStartApShortage              = 31501
	ErrSpecialQuestStartExpired                 = 31502
	ErrSpecialQuestStartDailyLimitCount         = 31503
	ErrSpecialQuestSucceedConditionNg           = 31700
	ErrSpecialQuestSucceedApShortage            = 31701
	ErrSpecialQuestFailConditionNg              = 31800
	ErrSpecialQuestRecoveryConditionNg          = 31810
	ErrSpecialQuestRecoveryExpired              = 31811
	ErrSpecialQuestRecoveryPaymentStoneShortage = 31812
)

func init() {
	handlers["SpecialQuestStart"] = handleSpecialQuestStart
	handlers["SpecialQuestSucceed"] = handleSpecialQuestSucceed
	handlers["SpecialQuestFail"] = handleSpecialQuestFail
	handlers["SpecialQuestChallengeRecovery"] = handleSpecialQuestChallengeRecovery
}

// specialQuestOpen is SpecialQuestMasterData.isOpen.
func specialQuestOpen(q row, now time.Time) bool {
	t := float64(now.Unix())
	if t < toFloat(q["openStartTime"]) || t > toFloat(q["openEndTime"]) {
		return false
	}
	days := num(q["openDayOfWeekTargets"])
	if days == 0 {
		return false
	}
	if days == 0xff {
		return true
	}
	day, _, _ := gameDay(now)
	return days&(1<<int(day.Weekday())) != 0
}

// specialProgress returns the quest's progress record, created if missing.
func specialProgress(u *store.User, questID int) store.Record {
	if r := find(u, "SpecialQuestProgressUserData", "specialQuestId", questID); r != nil {
		return r
	}
	r := store.Record{
		"specialQuestProgressUniqueId": u.NewID("SpecialQuestProgressUserData"), "ownerUniqueId": u.OwnerUniqueID,
		"specialQuestId": questID, "clearCount": 0, "dailyChallengeCount": 0, "dailyChallengeRecoveryCount": 0,
	}
	u.Add("SpecialQuestProgressUserData", r)
	return r
}

func specialLimitOver(q row, p store.Record) bool {
	limit := num(q["dailyChallengeLimitCount"])
	return limit >= 0 && p != nil && limit <= num(p["dailyChallengeCount"])
}

func handleSpecialQuestStart(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	qID, _ := c.int("specialQuestId")
	partyID, _ := c.int("partyUniqueId")
	q := s.byID("SpecialQuest", qID)
	if q == nil {
		c.note = fmt.Sprintf("special quest %d unknown", qID)
		return nil, ErrSpecialQuestStartConditionNg
	}
	now := s.cfg.Now()
	if !specialQuestOpen(q, now) {
		c.note = fmt.Sprintf("special quest %d closed", qID)
		return nil, ErrSpecialQuestStartExpired
	}
	return msgpack.Map{}, s.update(c, func() int {
		s.counters(u, now) // daily reset
		if find(u, "PartyUserData", "partyUniqueId", partyID) == nil {
			c.note = fmt.Sprintf("party %d not found", partyID)
			return ErrPartyNotExists
		}
		if specialLimitOver(q, find(u, "SpecialQuestProgressUserData", "specialQuestId", qID)) {
			c.note = "daily limit reached"
			return ErrSpecialQuestStartDailyLimitCount
		}
		cost := num(q["consumedAp"])
		if ap := s.nowAp(owner(u), now.Unix()); ap < cost {
			c.note = fmt.Sprintf("AP %d < %d", ap, cost)
			return ErrSpecialQuestStartApShortage
		}
		waveID := num(q["waveId"])
		drops := s.rollDrops(waveID, s.newRng())
		dj, _ := json.Marshal(drops)
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		u.Add("BattleSessionUserData", store.Record{
			"battleSessionUniqueId": u.NewID("BattleSessionUserData"), "ownerUniqueId": u.OwnerUniqueID,
			"battleSessionToken": s.randToken(), "waveId": waveID, "battleRuleId": defaultBattleRuleID,
			"partyUniqueId": partyID, "partyEntryJson": "", "partyOnmyoSkillEntryJson": "",
			"specialQuestId": qID, "dropResultJson": string(dj), "sessionStartTime": float64(now.Unix()),
		})
		c.note = fmt.Sprintf("special quest %d (%v ★%d) wave %d, drops %s", qID, q["name"], num(q["specialQuestDifficulty"]), waveID, dj)
		return ErrNone
	})
}

// SpecialQuestSucceed: like MainQuestSucceed (AP, drops, money, exp), plus the progress counts
// and the daily/weekly specialQuestClearCount the missions read.
func handleSpecialQuestSucceed(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	token := c.str("battleSessionToken")
	bonusV, _ := c.req.Get("dropBonusBinary")
	bonusMoney, bonusInfo := dropBonus(bonusV)
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		sess := session(u, token)
		if sess == nil {
			c.note = "no session with this token"
			return ErrBattleSessionTokenUnmatched
		}
		qID := num(sess["specialQuestId"])
		q := s.byID("SpecialQuest", qID)
		if q == nil {
			c.note = fmt.Sprintf("session is not a special quest (%d)", qID)
			return ErrSpecialQuestSucceedConditionNg
		}
		o := owner(u)
		cost := num(q["consumedAp"])
		ap := s.nowAp(o, now.Unix())
		if ap < cost {
			c.note = fmt.Sprintf("AP %d < %d", ap, cost)
			return ErrSpecialQuestSucceedApShortage
		}
		s.setAp(o, ap-cost, now.Unix())
		got := s.grantDrops(u, sess, now.Unix())
		money := s.waveMoney(num(sess["waveId"])) + bonusMoney
		addGameMoney(u, int64(money))
		levels := s.addUserExp(u, num(q["obtainedUserExperience"]), now.Unix())
		if p := find(u, "PartyUserData", "partyUniqueId", num(sess["partyUniqueId"])); p != nil {
			for _, unit := range partyUnits(u, p) {
				s.addUnitExp(u, unit, num(q["obtainedUnitExperience"]))
			}
		}
		s.counters(u, now)
		p := specialProgress(u, qID)
		p["clearCount"] = num(p["clearCount"]) + 1
		p["dailyChallengeCount"] = num(p["dailyChallengeCount"]) + 1
		s.countDaily(u, "specialQuestClearCount", 1, now)
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		bj, _ := json.Marshal(msgpack.JSONable(bonusInfo))
		c.note = fmt.Sprintf("special quest %d cleared (%d times): AP -%d, money +%d (bonus %s), user exp +%d (levels +%d), drops %v",
			qID, num(p["clearCount"]), cost, money, bj, num(q["obtainedUserExperience"]), levels, got)
		return ErrNone
	})
}

// grantDrops gives a battle session's dropResultJson.
func (s *Server) grantDrops(u *store.User, sess store.Record, now int64) []string {
	var got []string
	var drops map[string][][4]int
	json.Unmarshal([]byte(fmt.Sprint(sess["dropResultJson"])), &drops)
	// In wave enemy order: new item records are added in the order granted (and replays need one order).
	keys := make([]string, 0, len(drops))
	for k := range drops {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { // decimal ids: numeric order
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
	for _, k := range keys {
		for _, d := range drops[k] {
			if g, err := s.grant(u, d[0], d[1], d[2], now); err != nil {
				got = append(got, err.Error())
			} else {
				got = append(got, g)
			}
		}
	}
	return got
}

func handleSpecialQuestFail(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	return msgpack.Map{}, s.update(c, func() int {
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		return ErrNone
	})
}

func handleSpecialQuestChallengeRecovery(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	qID, _ := c.int("specialQuestId")
	run, _ := c.int("recoveryRunNumber")
	q := s.byID("SpecialQuest", qID)
	if q == nil || num(q["challengeRecoveryGroupId"]) == 0 {
		c.note = fmt.Sprintf("special quest %d has no recovery", qID)
		return nil, ErrSpecialQuestRecoveryConditionNg
	}
	now := s.cfg.Now()
	if !specialQuestOpen(q, now) {
		return nil, ErrSpecialQuestRecoveryExpired
	}
	var price row
	for _, r := range s.where("SpecialQuestChallengeRecovery", "recoveryGroupId", num(q["challengeRecoveryGroupId"])) {
		if end := num(r["endRunNumber"]); num(r["topRunNumber"]) <= run && (end < 0 || run <= end) {
			price = r
			break
		}
	}
	if price == nil {
		c.note = fmt.Sprintf("no price for run %d", run)
		return nil, ErrSpecialQuestRecoveryConditionNg
	}
	return msgpack.Map{}, s.update(c, func() int {
		s.counters(u, now)
		p := specialProgress(u, qID)
		if want := num(p["dailyChallengeRecoveryCount"]) + 1; run != want {
			c.note = fmt.Sprintf("run %d, expected %d", run, want)
			return ErrSpecialQuestRecoveryConditionNg
		}
		cost := num(price["stoneConsumedCount"])
		if !s.payPrice(u, priceStone, 0, cost) {
			c.note = fmt.Sprintf("needs %d stones", cost)
			return ErrSpecialQuestRecoveryPaymentStoneShortage
		}
		p["dailyChallengeCount"] = 0
		p["dailyChallengeRecoveryCount"] = run
		c.note = fmt.Sprintf("special quest %d recovery run %d: -%d stones", qID, run, cost)
		return ErrNone
	})
}

// resetSpecialQuestDaily clears the daily challenge counts (called at the 05:00 day change).
func resetSpecialQuestDaily(u *store.User) {
	for _, r := range u.Records["SpecialQuestProgressUserData"] {
		r["dailyChallengeCount"], r["dailyChallengeRecoveryCount"] = 0, 0
	}
}
