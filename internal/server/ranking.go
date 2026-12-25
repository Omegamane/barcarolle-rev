package server

// Ranking events (ランキングイベント, Phase 6): a week-long score attack on one boss. They come back
// through the event rotation (internal/master/rotation.go), so the dates of a RankingEvent row are
// always those of its current instance.
//
//   - RankingEventEntry {eventId} (no refetch; the client then sends RankingEventProgressFetch):
//     creates RankingEventProgressUserData. The client enters the event screen once
//     RankingEventProgressUserDataMap.getSelfTargetData(eventId) exists.
//   - RankingEventQuestStart {questId, partyUniqueId} -> refetch OwnerInfo, BattleSession (with
//     rankingEventQuestId). RankingEventQuest rows: battleMode 1 = challenge (levels 1-4, AP 0,
//     150 s, scored), 2 = free (AP, exp, drops, no score).
//   - RankingEventQuestSucceed {battleSessionToken, resultBinary, dropBonusBinary, damageValue,
//     partyRecordBinary} -> refetch OwnerInfo, UnitList, UnitCharacterList, the progress and
//     exchange items, the drops. The client shows old -> new progress
//     (RankingEventQuestSuccessResult.newResultAtRecordChange), then picks the score rewards
//     (RankingEventScoreRewardUtility.collectReceivableScoreReward on highScore) and the daily medal
//     rewards (RankingEventMedalRewardUtility.collectReceivableMedalReward on the daily medal
//     exchange item count) and sends the receive calls itself.
//   - RankingEventScoreRewardReceive {eventId, scoreRewardIds} -> {scoreRewardIds},
//     RankingEventMedalRewardReceive {eventId, medalRewardIds} -> {medalRewardIds},
//     RankingEventOrderRewardReceive {eventId}: rewards go to the presents.
//   - RankingEventSnapshotFetch {eventId, fetchedDataUpdateTime} (no authentication) -> {data}:
//     the ranking, unsortedRecordBinary = standard base64 text of [count s32 LE]
//     [ownerUniqueId s32 LE, score s32 LE]... (RankingEventSnapshotReader); penaltyBinary has 12-byte
//     entries and is sent empty.
//   - RankingEventResultFetch {eventId} -> {data} (RankingEventResultUserData: orderNumber, score).
//   - RankingEventOtherProgressFetch {eventId, ownerUniqueIds} (no authentication) -> {header,
//     datas}: other players' progress (their parties).
//   - RankingEventProgressClean {progressUniqueId}: sent once the event is over.
//
// Client rules copied here:
//   - Score (RankingEventCalculationUtility.calculateObtainedScore): round(scoreAdjustmentRate/1000
//     × damageValue × level bonusRate/100), at least 0, capped at the level's scoreLimit unless it
//     is -1. round = truncateDecimal: nudged 1e-6 away from zero, then rounded half to even.
//   - Terms (RankingEventMasterData): quests, entry, score and medal rewards in the open term; order
//     rewards in the result term, for a highScore > 0 (hasOrderRewardReceivingRights); progress
//     clean after resultEndTime.
//   - Daily medals: calculateDailyMedalObtainedCount(score, obtainedRate, baseCount,
//     challengeObtainedCountLimit) = round(obtainedRate/100 × score + baseCount), capped. The client
//     never calls it, so it was the server's: the day's count follows the day's high score.
//
// Guessed: the day's medal count is calculateDailyMedalObtainedCount(dailyHighScore) and the
// difference is given as デイリーメダル (exchange item 16); at the 05:00 day change the daily high
// score, the medal count, the medal item and the received medal rewards reset (the reward steps
// 500/750/1000 match the daily cap of 1000). Free battles drop daily medals too, from their waves'
// drop tables (not capped). Only challenge battles score. The ranking is the local
// players' high scores (ties: earlier entry first). A progress record from an earlier instance of a
// rotated event starts over.

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrRankingEventEntryConditionNg         = 49300
	ErrRankingEventEntryTermNg              = 49301
	ErrRankingEventQuestStartConditionNg    = 49310
	ErrRankingEventQuestStartApShortage     = 49311
	ErrRankingEventQuestStartExpired        = 49312
	ErrRankingEventQuestSucceedConditionNg  = 49320
	ErrRankingEventQuestSucceedApShortage   = 49321
	ErrRankingEventQuestFailConditionNg     = 49330
	ErrRankingEventScoreRewardConditionNg   = 49340
	ErrRankingEventMedalRewardConditionNg   = 49350
	ErrRankingEventOrderRewardConditionNg   = 49360
	ErrRankingEventOrderRewardNotDecided    = 49361
	ErrRankingEventProgressCleanConditionNg = 49370

	rankingBattleChallenge = 1

	rankingProgressClass = "RankingEventProgressUserData"
	// server-only fields of RankingEventProgressUserData
	rankingInstance = "instanceStart" // openStartTime of the event instance the record belongs to
	rankingDay      = "dayStart"      // the game day of the daily fields

	rankingScorePresentDesc = "ランキングイベント スコア報酬"
	rankingMedalPresentDesc = "ランキングイベント デイリーメダル報酬"
	rankingOrderPresentDesc = "ランキングイベント 順位報酬"
)

func init() {
	handlers["RankingEventEntry"] = handleRankingEventEntry
	handlers["RankingEventProgressFetch"] = handleRankingEventProgressFetch
	handlers["RankingEventQuestStart"] = handleRankingEventQuestStart
	handlers["RankingEventQuestSucceed"] = handleRankingEventQuestSucceed
	handlers["RankingEventQuestFail"] = handleRankingEventQuestFail
	handlers["RankingEventScoreRewardReceive"] = handleRankingEventScoreRewardReceive
	handlers["RankingEventMedalRewardReceive"] = handleRankingEventMedalRewardReceive
	handlers["RankingEventOrderRewardReceive"] = handleRankingEventOrderRewardReceive
	handlers["RankingEventSnapshotFetch"] = handleRankingEventSnapshotFetch
	handlers["RankingEventResultFetch"] = handleRankingEventResultFetch
	handlers["RankingEventOtherProgressFetch"] = handleRankingEventOtherProgressFetch
	handlers["RankingEventProgressClean"] = handleRankingEventProgressClean
}

// rankingTruncate is RankingEventCalculationUtility.truncateDecimal.
func rankingTruncate(x float64) int {
	if x > 0 {
		x += 1e-6
	} else if x < 0 {
		x -= 1e-6
	}
	return int(int32(math.RoundToEven(x)))
}

func rankingCap(v, limit int) int {
	v = max(v, 0)
	if limit >= 0 {
		v = min(v, limit)
	}
	return v
}

// rankingScore is calculateObtainedScore.
func rankingScore(damage int64, adjustRate, bonusRate, limit int) int {
	return rankingCap(rankingTruncate(float64(adjustRate)/1000*float64(damage)*(float64(bonusRate)/100)), limit)
}

// rankingDailyMedals is calculateDailyMedalObtainedCount.
func rankingDailyMedals(score, obtainedRate, baseCount, limit int) int {
	return rankingCap(rankingTruncate(float64(obtainedRate)/100*float64(score)+float64(baseCount)), limit)
}

func inTerm(r row, start, end string, now int64) bool {
	t := float64(now)
	return toFloat(r[start]) <= t && t < toFloat(r[end])
}

func (s *Server) rankingMedalItem() int {
	if r := s.byID("RankingEventBasicSettings", 1); r != nil {
		return num(r["dailyMedalItemId"])
	}
	return 16
}

func (s *Server) rankingLevel(ev row, levelID int) row {
	for _, r := range s.where("RankingEventLevelSettings", "settingsGroupId", num(ev["levelSettingsGroupId"])) {
		if num(r["levelId"]) == levelID {
			return r
		}
	}
	return nil
}

// rankingProgress returns the player's progress for an event (nil before the entry), moved to the
// event's current instance and to today.
func (s *Server) rankingProgress(u *store.User, ev row, now time.Time) store.Record {
	p := find(u, rankingProgressClass, "eventId", num(ev["eventId"]))
	if p != nil {
		s.rankingRoll(u, p, ev, now)
	}
	return p
}

func (s *Server) rankingRoll(u *store.User, p store.Record, ev row, now time.Time) {
	day, _, _ := gameDay(now)
	if inst := toFloat(ev["openStartTime"]); toFloat(p[rankingInstance]) != inst {
		p["highScore"], p["partyRecordBinary"], p["receivedScoreRewardIdCsv"], p["orderRewardReceived"] = 0, "", "", false
		p[rankingInstance], p[rankingDay] = inst, float64(0)
	}
	if toFloat(p[rankingDay]) != float64(day.Unix()) {
		p["dailyHighScore"], p["dailyMedalChallengeObtainedCount"], p["receivedMedalRewardIdCsv"] = 0, 0, ""
		p[rankingDay] = float64(day.Unix())
		if r := find(u, "ExchangeItemUserData", "exchangeItemId", s.rankingMedalItem()); r != nil {
			r["havingCount"] = 0
		}
	}
}

func (s *Server) rankingMedalCount(u *store.User) int {
	if r := find(u, "ExchangeItemUserData", "exchangeItemId", s.rankingMedalItem()); r != nil {
		return num(r["havingCount"])
	}
	return 0
}

func handleRankingEventEntry(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("eventId")
	ev := s.byID("RankingEvent", id)
	if ev == nil {
		return nil, ErrRankingEventEntryConditionNg
	}
	now := s.cfg.Now()
	if !inTerm(ev, "openStartTime", "openEndTime", now.Unix()) {
		return nil, ErrRankingEventEntryTermNg
	}
	return msgpack.Map{}, s.update(c, func() int {
		if s.rankingProgress(u, ev, now) != nil {
			c.note = fmt.Sprintf("ranking event %d: already entered", id)
			return ErrNone
		}
		u.Add(rankingProgressClass, store.Record{"progressUniqueId": u.NewID(rankingProgressClass), "ownerUniqueId": u.OwnerUniqueID,
			"eventId": id, "highScore": 0, "partyRecordBinary": "", "dailyHighScore": 0, "dailyMedalChallengeObtainedCount": 0,
			"receivedScoreRewardIdCsv": "", "receivedMedalRewardIdCsv": "", "orderRewardReceived": false,
			rankingInstance: toFloat(ev["openStartTime"]), rankingDay: float64(0)})
		s.rankingProgress(u, ev, now)
		c.note = fmt.Sprintf("ranking event %d entered", id)
		return ErrNone
	})
}

// RankingEventProgressFetch: the generic reply, after moving the records to today.
func handleRankingEventProgressFetch(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	now := s.cfg.Now()
	if code := s.update(c, func() int {
		for _, p := range u.Records[rankingProgressClass] {
			if ev := s.byID("RankingEvent", num(p["eventId"])); ev != nil {
				s.rankingRoll(u, p, ev, now)
			}
		}
		return ErrNone
	}); code != ErrNone {
		return nil, code
	}
	m, note := s.shapeResponse(c.ep, u)
	c.note = note
	return m, ErrNone
}

func handleRankingEventQuestStart(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	qID, _ := c.int("questId")
	partyID, _ := c.int("partyUniqueId")
	q := s.byID("RankingEventQuest", qID)
	if q == nil {
		c.note = fmt.Sprintf("ranking quest %d unknown", qID)
		return nil, ErrRankingEventQuestStartConditionNg
	}
	ev := s.byID("RankingEvent", num(q["eventId"]))
	now := s.cfg.Now()
	if ev == nil || !inTerm(ev, "openStartTime", "openEndTime", now.Unix()) {
		return nil, ErrRankingEventQuestStartExpired
	}
	return msgpack.Map{}, s.update(c, func() int {
		if s.rankingProgress(u, ev, now) == nil {
			c.note = "not entered"
			return ErrRankingEventQuestStartConditionNg
		}
		if find(u, "PartyUserData", "partyUniqueId", partyID) == nil {
			return ErrPartyNotExists
		}
		cost := num(q["consumedAp"])
		if ap := s.nowAp(owner(u), now.Unix()); ap < cost {
			c.note = fmt.Sprintf("AP %d < %d", ap, cost)
			return ErrRankingEventQuestStartApShortage
		}
		waveID := num(q["waveId"])
		drops := s.rollDrops(waveID, s.newRng())
		dj, _ := json.Marshal(drops)
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		u.Add("BattleSessionUserData", store.Record{
			"battleSessionUniqueId": u.NewID("BattleSessionUserData"), "ownerUniqueId": u.OwnerUniqueID,
			"battleSessionToken": s.randToken(), "waveId": waveID, "battleRuleId": defaultBattleRuleID,
			"partyUniqueId": partyID, "partyEntryJson": "", "partyOnmyoSkillEntryJson": "",
			"rankingEventQuestId": qID, "dropResultJson": string(dj), "sessionStartTime": float64(now.Unix()),
		})
		c.note = fmt.Sprintf("ranking quest %d (%v) wave %d, drops %s", qID, q["name"], waveID, dj)
		return ErrNone
	})
}

func handleRankingEventQuestSucceed(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	token := c.str("battleSessionToken")
	bonusV, _ := c.req.Get("dropBonusBinary")
	bonusMoney, _ := dropBonus(bonusV)
	dv, _ := c.req.Get("damageValue")
	damage, _ := msgpack.Int(dv)
	record := binArg(c, "partyRecordBinary")
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		sess := session(u, token)
		if sess == nil {
			c.note = "no session with this token"
			return ErrBattleSessionTokenUnmatched
		}
		qID := num(sess["rankingEventQuestId"])
		q := s.byID("RankingEventQuest", qID)
		if q == nil {
			c.note = fmt.Sprintf("session is not a ranking quest (%d)", qID)
			return ErrRankingEventQuestSucceedConditionNg
		}
		ev := s.byID("RankingEvent", num(q["eventId"]))
		if ev == nil {
			return ErrRankingEventQuestSucceedConditionNg
		}
		p := s.rankingProgress(u, ev, now)
		if p == nil {
			c.note = "not entered"
			return ErrRankingEventQuestSucceedConditionNg
		}
		o := owner(u)
		cost := num(q["consumedAp"])
		ap := s.nowAp(o, now.Unix())
		if ap < cost {
			return ErrRankingEventQuestSucceedApShortage
		}
		s.setAp(o, ap-cost, now.Unix())
		got := s.grantDrops(u, sess, now.Unix())
		money := s.waveMoney(num(sess["waveId"])) + bonusMoney
		addGameMoney(u, int64(money))
		s.addUserExp(u, num(q["obtainedUserExperience"]), now.Unix())
		if party := find(u, "PartyUserData", "partyUniqueId", num(sess["partyUniqueId"])); party != nil {
			for _, unit := range partyUnits(u, party) {
				s.addUnitExp(u, unit, num(q["obtainedUnitExperience"]))
			}
		}
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		if num(q["battleMode"]) != rankingBattleChallenge {
			c.note = fmt.Sprintf("ranking free quest %d cleared: AP -%d, money +%d, drops %v", qID, cost, money, got)
			return ErrNone
		}
		lvl := s.rankingLevel(ev, num(q["levelId"]))
		bonus, limit := 100, -1
		if lvl != nil {
			bonus, limit = num(lvl["bonusRate"]), num(lvl["scoreLimit"])
		}
		score := rankingScore(damage, num(ev["scoreAdjustmentRate"]), bonus, limit)
		if score > num(p["highScore"]) {
			p["highScore"], p["partyRecordBinary"] = score, record
		}
		p["dailyHighScore"] = max(num(p["dailyHighScore"]), score)
		medals := 0
		if ms := s.byID("RankingEventMedalSettings", num(ev["medalSettingsId"])); ms != nil {
			n := rankingDailyMedals(num(p["dailyHighScore"]), num(ms["obtainedRate"]), num(ms["baseCount"]),
				num(ms["challengeObtainedCountLimit"]))
			if medals = n - num(p["dailyMedalChallengeObtainedCount"]); medals > 0 {
				s.grant(u, rewardExchangeItem, s.rankingMedalItem(), medals, now.Unix())
				p["dailyMedalChallengeObtainedCount"] = n
			}
		}
		c.note = fmt.Sprintf("ranking quest %d: damage %d -> score %d (level bonus %d, limit %d), high %d, daily high %d, medals +%d (today %d)",
			qID, damage, score, bonus, limit, num(p["highScore"]), num(p["dailyHighScore"]), max(medals, 0),
			num(p["dailyMedalChallengeObtainedCount"]))
		return ErrNone
	})
}

func handleRankingEventQuestFail(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	token := c.str("battleSessionToken")
	return msgpack.Map{}, s.update(c, func() int {
		sess := session(u, token)
		if sess == nil || num(sess["rankingEventQuestId"]) == 0 {
			return ErrRankingEventQuestFailConditionNg
		}
		c.note = fmt.Sprintf("ranking quest %d lost", num(sess["rankingEventQuestId"]))
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		return ErrNone
	})
}

// rankingRewardReceive handles the score and medal reward claims: rewards whose need is met and not
// yet received go to the presents; the reply lists the ids granted.
func (s *Server) rankingRewardReceive(c *call, idsKey, table, groupField, needField, csvField, desc string, errCode int,
	need func(u *store.User, p store.Record) int) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("eventId")
	ids := c.ints(idsKey)
	ev := s.byID("RankingEvent", id)
	now := s.cfg.Now()
	if ev == nil || !inTerm(ev, "openStartTime", "openEndTime", now.Unix()) {
		return nil, errCode
	}
	granted := []any{}
	code = s.update(c, func() int {
		p := s.rankingProgress(u, ev, now)
		if p == nil {
			return errCode
		}
		have := need(u, p)
		done := csvInts(p[csvField])
		var got []string
		for _, rid := range ids {
			r := s.byID(table, rid)
			if r == nil || num(r[groupField]) != num(ev[groupField]) || slices.Contains(done, rid) || num(r[needField]) > have {
				got = append(got, fmt.Sprintf("%d refused", rid))
				continue
			}
			done = append(done, rid)
			sendPresent(u, num(r["rewardKind"]), num(r["rewardId"]), num(r["rewardAmount"]), desc, now)
			granted = append(granted, int64(rid))
			got = append(got, fmt.Sprintf("%d (%d %d×%d)", rid, num(r["rewardKind"]), num(r["rewardId"]), num(r["rewardAmount"])))
		}
		p[csvField] = joinInts(done)
		c.note = fmt.Sprintf("ranking event %d, %s %d: %v", id, needField, have, got)
		if len(granted) == 0 && len(ids) > 0 {
			return errCode
		}
		return ErrNone
	})
	return msgpack.Map{{Key: idsKey, Value: granted}}, code
}

func handleRankingEventScoreRewardReceive(s *Server, c *call) (any, int) {
	return s.rankingRewardReceive(c, "scoreRewardIds", "RankingEventScoreReward", "scoreRewardGroupId", "needScore",
		"receivedScoreRewardIdCsv", rankingScorePresentDesc, ErrRankingEventScoreRewardConditionNg,
		func(_ *store.User, p store.Record) int { return num(p["highScore"]) })
}

func handleRankingEventMedalRewardReceive(s *Server, c *call) (any, int) {
	return s.rankingRewardReceive(c, "medalRewardIds", "RankingEventMedalReward", "medalRewardGroupId", "needObtainedCount",
		"receivedMedalRewardIdCsv", rankingMedalPresentDesc, ErrRankingEventMedalRewardConditionNg,
		func(u *store.User, _ store.Record) int { return s.rankingMedalCount(u) })
}

type rankingEntry struct {
	owner, score int
	progress     store.Record
}

// rankingEntries lists the local players' high scores for the event's current instance, best first.
// Call it under s.update with users read before.
func rankingEntries(users []*store.User, ev row) []rankingEntry {
	var out []rankingEntry
	for _, u := range users {
		p := find(u, rankingProgressClass, "eventId", num(ev["eventId"]))
		if u.ResetAt != 0 || p == nil || // reset: deleted by its player
			toFloat(p[rankingInstance]) != toFloat(ev["openStartTime"]) || num(p["highScore"]) <= 0 {
			continue
		}
		out = append(out, rankingEntry{u.OwnerUniqueID, num(p["highScore"]), p})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return num(out[i].progress["progressUniqueId"]) < num(out[j].progress["progressUniqueId"])
	})
	return out
}

// rankingOrder returns the player's place (1-based, 0 = not ranked) and score.
func rankingOrder(entries []rankingEntry, ownerID int) (int, int) {
	for i, e := range entries {
		if e.owner == ownerID {
			return i + 1, e.score
		}
	}
	return 0, 0
}

func handleRankingEventSnapshotFetch(s *Server, c *call) (any, int) {
	id, _ := c.int("eventId")
	ev := s.byID("RankingEvent", id)
	if ev == nil {
		return nil, ErrRankingEventEntryConditionNg
	}
	users := s.store.Users() // before the lock
	var entries []rankingEntry
	s.update(c, func() int { entries = rankingEntries(users, ev); return ErrNone })
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(entries)))
	for _, e := range entries {
		b = binary.LittleEndian.AppendUint32(b, uint32(e.owner))
		b = binary.LittleEndian.AppendUint32(b, uint32(e.score))
	}
	r := store.Record{"snapshotUniqueId": id, "eventId": id,
		"unsortedRecordBinary": hex.EncodeToString([]byte(base64.StdEncoding.EncodeToString(b))),
		"penaltyBinary":        emptyGroupBinary, "lastUpdateTime": float64(s.cfg.Now().Unix())}
	c.note = fmt.Sprintf("ranking event %d: %d entries", id, len(entries))
	return msgpack.Map{{Key: "data", Value: s.schemas.Map("RankingEventSnapshotUserData", r)}}, ErrNone
}

func handleRankingEventResultFetch(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("eventId")
	ev := s.byID("RankingEvent", id)
	if ev == nil {
		return nil, ErrRankingEventOrderRewardConditionNg
	}
	users := s.store.Users()
	const cls = "RankingEventResultUserData"
	var r store.Record
	code = s.update(c, func() int {
		order, score := rankingOrder(rankingEntries(users, ev), u.OwnerUniqueID)
		if r = find(u, cls, "eventId", id); r == nil {
			r = store.Record{"resultUniqueId": u.NewID(cls), "eventId": id, "ownerUniqueId": u.OwnerUniqueID}
			u.Add(cls, r)
		}
		r["orderNumber"], r["score"] = order, score
		c.note = fmt.Sprintf("ranking event %d: place %d, score %d", id, order, score)
		return ErrNone
	})
	if code != ErrNone {
		return nil, code
	}
	return msgpack.Map{{Key: "data", Value: s.schemas.Map(cls, r)}}, ErrNone
}

func handleRankingEventOrderRewardReceive(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("eventId")
	ev := s.byID("RankingEvent", id)
	now := s.cfg.Now()
	if ev == nil {
		return nil, ErrRankingEventOrderRewardConditionNg
	}
	if !inTerm(ev, "resultStartTime", "resultEndTime", now.Unix()) {
		return nil, ErrRankingEventOrderRewardNotDecided
	}
	users := s.store.Users()
	return msgpack.Map{}, s.update(c, func() int {
		p := s.rankingProgress(u, ev, now)
		if p == nil || num(p["highScore"]) <= 0 || truthy(p["orderRewardReceived"]) {
			return ErrRankingEventOrderRewardConditionNg
		}
		order, _ := rankingOrder(rankingEntries(users, ev), u.OwnerUniqueID)
		var ranks row
		for _, r := range s.where("RankingEventRanks", "ranksGroupId", num(ev["ranksGroupId"])) {
			if end := num(r["endOrderNumber"]); num(r["topOrderNumber"]) <= order && (end < 0 || order <= end) {
				ranks = r
				break
			}
		}
		if ranks == nil {
			c.note = fmt.Sprintf("no rank row for place %d", order)
			return ErrRankingEventOrderRewardConditionNg
		}
		var got []string
		for _, r := range s.where("RankingEventOrderReward", "orderRewardGroupId", num(ranks["orderRewardGroupId"])) {
			sendPresent(u, num(r["rewardKind"]), num(r["rewardId"]), num(r["rewardAmount"]), rankingOrderPresentDesc, now)
			got = append(got, fmt.Sprintf("%d:%d×%d", num(r["rewardKind"]), num(r["rewardId"]), num(r["rewardAmount"])))
		}
		p["orderRewardReceived"] = true
		c.note = fmt.Sprintf("ranking event %d place %d (ranks %d): %v", id, order, num(ranks["ranksId"]), got)
		return ErrNone
	})
}

func handleRankingEventOtherProgressFetch(s *Server, c *call) (any, int) {
	id, _ := c.int("eventId")
	want := c.ints("ownerUniqueIds")
	caller := s.callerOf(c)
	users := s.store.Users()
	datas := []any{}
	s.update(c, func() int {
		for _, u := range users {
			if !slices.Contains(want, u.OwnerUniqueID) {
				continue
			}
			if p := find(u, rankingProgressClass, "eventId", id); p != nil {
				datas = append(datas, s.schemas.Row(rankingProgressClass, otherRow(caller, u, p, "progressUniqueId")))
			}
		}
		return ErrNone
	})
	c.note = fmt.Sprintf("ranking event %d: %d of %d players", id, len(datas), len(want))
	return msgpack.Map{{Key: "header", Value: s.schemas.Header(rankingProgressClass)}, {Key: "datas", Value: datas}}, ErrNone
}

func handleRankingEventProgressClean(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	pid, _ := c.int("progressUniqueId")
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		p := find(u, rankingProgressClass, "progressUniqueId", pid)
		if p == nil {
			return ErrRankingEventProgressCleanConditionNg
		}
		ev := s.byID("RankingEvent", num(p["eventId"]))
		if ev != nil && toFloat(ev["resultEndTime"]) >= float64(now.Unix()) &&
			toFloat(p[rankingInstance]) == toFloat(ev["openStartTime"]) {
			c.note = fmt.Sprintf("ranking event %d not over", num(p["eventId"]))
			return ErrRankingEventProgressCleanConditionNg
		}
		remove(u, rankingProgressClass, func(r store.Record) bool { return num(r["progressUniqueId"]) == pid })
		c.note = fmt.Sprintf("ranking event %d progress cleaned", num(p["eventId"]))
		return ErrNone
	})
}
