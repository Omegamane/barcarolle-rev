package server

// Boss quests (ボスバトル, Phase 6, v1.23.0): 15 groups of 10 boss battles (BossQuest, 150 rows,
// open until 3000), time-attack challenges per battle, and a weekly "overall" count of bosses won.
//
//   - BossQuestStart {bossQuestId, partyUniqueId} -> refetch OwnerInfo, BossQuestProgress,
//     BattleSession. Done when the session has bossQuestId and the party (judgeBossQuestStarted).
//     challengeCount is counted here.
//   - BossQuestSucceed {battleSessionToken, resultBinary, dropBonusBinary, clearSeconds,
//     partyRecordBinary, partyCharacterFlags?} (no reply keys) -> BattleSession, BossQuestProgress,
//     PersonalRecordList, OwnerInfo, UnitList, UnitCharacterList, GeneralPresentList,
//     OverallPersonalInfo, plus the drop refetch (RewardObtainingRefreshTask.createTaskAtDropResult).
//     AP (0 for every cached quest), drops, money and exp as in special quests; the first clear
//     reward goes to the presents. Then the client itself picks the challenges the time earns
//     (BossQuestChallengeUtility.collectRewardReceivableChallenge) and calls
//     BossQuestChallengeRewardReceive.
//   - BossQuestFail {battleSessionToken}: drops the session.
//   - BossQuestChallengeRewardReceive {bossQuestId, challengeIds} -> {challengeIds}; refetch
//     ChallengeProgress, GeneralPresentList: rewards go to the presents. The client also sends it at
//     scene changes for any earned but unclaimed challenge (BossQuestChallengeClearComplementTask).
//   - BossQuestOverallPersonalEntry (no args): sent while BossQuestOverallPersonalUserData is not
//     enabled (judgeEntryDone = isEnabled). BossQuestOverallPersonalInfoFetch serves the record and
//     creates it, so in practice the entry is not needed.
//   - BossQuestOverallBonusRewardReceive {bonusIds} -> {bonusIds}; refetch OverallPersonalInfo,
//     GeneralPresentList.
//   - BossQuestWorldRankingFetch {bossQuestId} (no authentication) -> {header, datas} of
//     BossQuestWorldFastTimeUserData: built from every local player's personal records.
//
// Client rules copied here:
//   - The overall screen shows winQuestCount / (number of currently open quests)
//     (BossQuestProgressUtility.collectTotalAchievementProgress) until the next weekly border
//     (Monday 05:00), and the bonuses are claimed from lastWeekWinQuestCount
//     (BossQuestOverallBonusRewardUtility.collectReceivableBonus: bonus.winQuestCount <=
//     lastWeekWinQuestCount and not in receivedBonusIdCsv).
//   - A quest needs openRequiredBossQuestId 0 or cleared (BossQuestMasterData.isOpenConditionOk)
//     and its open term. The group lock (missions 4003/4004) is left to the client.
//   - clearedGroupBinary is standard base64 text of [count s32 LE][characterFlags s32 LE]...
//     (UnitCharacterGroupSet.importGroupBinary): the distinct parties the boss was beaten with.
//
// Guessed: winQuestCount counts distinct bosses won this week (the bonus steps end at 150 = the
// number of quests; calculateWinQuestCount, unused, counts progress rows with clearCount > 0), the
// week rolls at the first boss call or fetch of a new week, and a record holds the 5 best times
// per boss.

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrBossQuestStartConditionNg           = 47500
	ErrBossQuestStartApShortage            = 47501
	ErrBossQuestStartExpired               = 47502
	ErrBossQuestSucceedConditionNg         = 47700
	ErrBossQuestSucceedApShortage          = 47701
	ErrBossQuestFailConditionNg            = 47800
	ErrBossQuestChallengeRewardConditionNg = 47810
	ErrBossQuestOverallBonusConditionNg    = 47820

	bossPersonalRecordsKept = 5
	bossWorldRankingSize    = 100

	// server-only fields of BossQuestOverallPersonalUserData
	bossWeekStart   = "weekStart"
	bossWeekWonCsv  = "weekWonBossQuestIdCsv"
	bossPresentDesc = "ボスバトル初回クリア報酬"
)

func init() {
	handlers["BossQuestStart"] = handleBossQuestStart
	handlers["BossQuestSucceed"] = handleBossQuestSucceed
	handlers["BossQuestFail"] = handleBossQuestFail
	handlers["BossQuestChallengeRewardReceive"] = handleBossQuestChallengeRewardReceive
	handlers["BossQuestOverallPersonalEntry"] = handleBossQuestOverallPersonalEntry
	handlers["BossQuestOverallPersonalInfoFetch"] = handleBossQuestOverallPersonalInfoFetch
	handlers["BossQuestOverallBonusRewardReceive"] = handleBossQuestOverallBonusRewardReceive
	handlers["BossQuestWorldRankingFetch"] = handleBossQuestWorldRankingFetch
}

func bossOpenTerm(q row, now int64) bool {
	t := float64(now)
	return toFloat(q["openStartTime"]) <= t && t <= toFloat(q["openEndTime"])
}

func bossProgress(u *store.User, questID int) store.Record {
	return find(u, "BossQuestProgressUserData", "bossQuestId", questID)
}

// emptyGroupBinary is an empty UnitCharacterGroupSet (count 0), base64 text, stored as hex.
var emptyGroupBinary = hex.EncodeToString([]byte(base64.StdEncoding.EncodeToString(make([]byte, 4))))

func bossProgressOrNew(u *store.User, questID int) store.Record {
	if r := bossProgress(u, questID); r != nil {
		return r
	}
	r := store.Record{"bossQuestProgressUniqueId": u.NewID("BossQuestProgressUserData"), "ownerUniqueId": u.OwnerUniqueID,
		"bossQuestId": questID, "clearCount": 0, "challengeCount": 0, "clearedCharacterFlags": 0,
		"clearedGroupBinary": emptyGroupBinary}
	u.Add("BossQuestProgressUserData", r)
	return r
}

// addClearedGroup appends flags to a stored clearedGroupBinary unless it is already there.
func addClearedGroup(stored any, flags int) string {
	var groups []int32
	if h, ok := stored.(string); ok {
		if txt, err := hex.DecodeString(h); err == nil {
			if b, err := base64.StdEncoding.DecodeString(string(txt)); err == nil && len(b) >= 4 {
				n := int(int32(binary.LittleEndian.Uint32(b)))
				for i := 0; i < n && 4+4*i+4 <= len(b); i++ {
					groups = append(groups, int32(binary.LittleEndian.Uint32(b[4+4*i:])))
				}
			}
		}
	}
	if !slices.Contains(groups, int32(flags)) {
		groups = append(groups, int32(flags))
	}
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(groups)))
	for _, g := range groups {
		b = binary.LittleEndian.AppendUint32(b, uint32(g))
	}
	return hex.EncodeToString([]byte(base64.StdEncoding.EncodeToString(b)))
}

// binArg reads a byte[] argument (bytes or string on the wire) as stored hex.
func binArg(c *call, key string) string {
	v, _ := c.req.Get(key)
	switch b := v.(type) {
	case []byte:
		return hex.EncodeToString(b)
	case string:
		return hex.EncodeToString([]byte(b))
	}
	return ""
}

func joinInts(ids []int) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.Itoa(id)
	}
	return strings.Join(parts, ",")
}

// bossOverall returns the player's overall record, created if missing, rolled to this week.
func bossOverall(u *store.User, now time.Time) store.Record {
	_, week, _ := gameDay(now)
	r := u.First("BossQuestOverallPersonalUserData")
	if r == nil {
		r = store.Record{"personalUniqueId": u.NewID("BossQuestOverallPersonalUserData"), "ownerUniqueId": u.OwnerUniqueID,
			"winQuestCount": 0, "receivedBonusIdCsv": "", "lastWeekWinQuestCount": 0,
			bossWeekStart: float64(week.Unix()), bossWeekWonCsv: ""}
		u.Add("BossQuestOverallPersonalUserData", r)
		return r
	}
	if prev := int64(toFloat(r[bossWeekStart])); prev != week.Unix() {
		last := 0
		if prev == week.AddDate(0, 0, -7).Unix() {
			last = num(r["winQuestCount"])
		}
		r["lastWeekWinQuestCount"], r["winQuestCount"], r["receivedBonusIdCsv"] = last, 0, ""
		r[bossWeekStart], r[bossWeekWonCsv] = float64(week.Unix()), ""
	}
	return r
}

func handleBossQuestStart(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	qID, _ := c.int("bossQuestId")
	partyID, _ := c.int("partyUniqueId")
	q := s.byID("BossQuest", qID)
	if q == nil {
		c.note = fmt.Sprintf("boss quest %d unknown", qID)
		return nil, ErrBossQuestStartConditionNg
	}
	now := s.cfg.Now()
	if !bossOpenTerm(q, now.Unix()) {
		return nil, ErrBossQuestStartExpired
	}
	return msgpack.Map{}, s.update(c, func() int {
		if req := num(q["openRequiredBossQuestId"]); req != 0 {
			if p := bossProgress(u, req); p == nil || num(p["clearCount"]) < 1 {
				c.note = fmt.Sprintf("boss quest %d needs %d cleared", qID, req)
				return ErrBossQuestStartConditionNg
			}
		}
		if find(u, "PartyUserData", "partyUniqueId", partyID) == nil {
			return ErrPartyNotExists
		}
		cost := num(q["consumedAp"])
		if ap := s.nowAp(owner(u), now.Unix()); ap < cost {
			c.note = fmt.Sprintf("AP %d < %d", ap, cost)
			return ErrBossQuestStartApShortage
		}
		waveID := num(q["waveId"])
		drops := s.rollDrops(waveID, s.newRng())
		dj, _ := json.Marshal(drops)
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		u.Add("BattleSessionUserData", store.Record{
			"battleSessionUniqueId": u.NewID("BattleSessionUserData"), "ownerUniqueId": u.OwnerUniqueID,
			"battleSessionToken": s.randToken(), "waveId": waveID, "battleRuleId": defaultBattleRuleID,
			"partyUniqueId": partyID, "partyEntryJson": "", "partyOnmyoSkillEntryJson": "",
			"bossQuestId": qID, "dropResultJson": string(dj), "sessionStartTime": float64(now.Unix()),
		})
		p := bossProgressOrNew(u, qID)
		p["challengeCount"] = num(p["challengeCount"]) + 1
		c.note = fmt.Sprintf("boss quest %d (%v) wave %d, drops %s", qID, q["name"], waveID, dj)
		return ErrNone
	})
}

func handleBossQuestSucceed(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	token := c.str("battleSessionToken")
	bonusV, _ := c.req.Get("dropBonusBinary")
	bonusMoney, _ := dropBonus(bonusV)
	secs, _ := c.int("clearSeconds")
	flags, hasFlags := c.int("partyCharacterFlags")
	record := binArg(c, "partyRecordBinary")
	now := s.cfg.Now()
	return msgpack.Map{}, s.update(c, func() int {
		sess := session(u, token)
		if sess == nil {
			c.note = "no session with this token"
			return ErrBattleSessionTokenUnmatched
		}
		qID := num(sess["bossQuestId"])
		q := s.byID("BossQuest", qID)
		if q == nil {
			c.note = fmt.Sprintf("session is not a boss quest (%d)", qID)
			return ErrBossQuestSucceedConditionNg
		}
		o := owner(u)
		cost := num(q["consumedAp"])
		ap := s.nowAp(o, now.Unix())
		if ap < cost {
			return ErrBossQuestSucceedApShortage
		}
		s.setAp(o, ap-cost, now.Unix())
		got := s.grantDrops(u, sess, now.Unix())
		money := s.waveMoney(num(sess["waveId"])) + bonusMoney
		addGameMoney(u, int64(money))
		s.addUserExp(u, num(q["obtainedUserExperience"]), now.Unix())
		if p := find(u, "PartyUserData", "partyUniqueId", num(sess["partyUniqueId"])); p != nil {
			for _, unit := range partyUnits(u, p) {
				s.addUnitExp(u, unit, num(q["obtainedUnitExperience"]))
			}
		}

		p := bossProgressOrNew(u, qID)
		first := num(p["clearCount"]) == 0
		p["clearCount"] = num(p["clearCount"]) + 1
		if hasFlags {
			p["clearedCharacterFlags"] = num(p["clearedCharacterFlags"]) | flags
			p["clearedGroupBinary"] = addClearedGroup(p["clearedGroupBinary"], flags)
		}
		if first && num(q["firstClearRewardKind"]) != 0 {
			sendPresent(u, num(q["firstClearRewardKind"]), num(q["firstClearRewardId"]), num(q["firstClearRewardAmount"]), bossPresentDesc, now)
		}
		best := s.bossRecordTime(u, qID, secs, record, now)

		ov := bossOverall(u, now)
		won := csvInts(ov[bossWeekWonCsv])
		if !slices.Contains(won, qID) {
			won = append(won, qID)
			ov[bossWeekWonCsv] = joinInts(won)
			ov["winQuestCount"] = len(won)
		}
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		c.note = fmt.Sprintf("boss quest %d cleared in %ds (clears %d, first %v, best %ds), week wins %d, money +%d, drops %v",
			qID, secs, num(p["clearCount"]), first, best, num(ov["winQuestCount"]), money, got)
		return ErrNone
	})
}

// bossRecordTime stores a clear time among the player's best for the boss; returns the best.
func (s *Server) bossRecordTime(u *store.User, qID, secs int, record string, now time.Time) int {
	const cls = "BossQuestPersonalFastTimeUserData"
	u.Add(cls, store.Record{"fastTimeUniqueId": u.NewID(cls), "ownerUniqueId": u.OwnerUniqueID, "bossQuestId": qID,
		"clearSeconds": secs, "recordTime": float64(now.Unix()), "partyRecordBinary": record})
	var mine []store.Record
	for _, r := range u.Records[cls] {
		if num(r["bossQuestId"]) == qID {
			mine = append(mine, r)
		}
	}
	sort.SliceStable(mine, func(i, j int) bool {
		if a, b := num(mine[i]["clearSeconds"]), num(mine[j]["clearSeconds"]); a != b {
			return a < b
		}
		return toFloat(mine[i]["recordTime"]) < toFloat(mine[j]["recordTime"])
	})
	if len(mine) > bossPersonalRecordsKept {
		drop := mine[bossPersonalRecordsKept:]
		remove(u, cls, func(r store.Record) bool {
			for _, d := range drop {
				if num(d["fastTimeUniqueId"]) == num(r["fastTimeUniqueId"]) {
					return true
				}
			}
			return false
		})
	}
	return num(mine[0]["clearSeconds"])
}

func bossBestTime(u *store.User, qID int) (int, bool) {
	best, ok := 0, false
	for _, r := range u.Records["BossQuestPersonalFastTimeUserData"] {
		if num(r["bossQuestId"]) == qID && (!ok || num(r["clearSeconds"]) < best) {
			best, ok = num(r["clearSeconds"]), true
		}
	}
	return best, ok
}

func handleBossQuestFail(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	token := c.str("battleSessionToken")
	return msgpack.Map{}, s.update(c, func() int {
		sess := session(u, token)
		if sess == nil || num(sess["bossQuestId"]) == 0 {
			return ErrBossQuestFailConditionNg
		}
		c.note = fmt.Sprintf("boss quest %d lost", num(sess["bossQuestId"]))
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		return ErrNone
	})
}

func handleBossQuestChallengeRewardReceive(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	qID, _ := c.int("bossQuestId")
	ids := c.ints("challengeIds")
	q := s.byID("BossQuest", qID)
	if q == nil {
		return nil, ErrBossQuestChallengeRewardConditionNg
	}
	now := s.cfg.Now()
	granted := []any{}
	code = s.update(c, func() int {
		best, ok := bossBestTime(u, qID)
		if !ok {
			c.note = "no clear time"
			return ErrBossQuestChallengeRewardConditionNg
		}
		const cls = "BossQuestChallengeProgressUserData"
		p := find(u, cls, "bossQuestId", qID)
		if p == nil {
			p = store.Record{"progressUniqueId": u.NewID(cls), "ownerUniqueId": u.OwnerUniqueID, "bossQuestId": qID,
				"rewardReceivedChallengeIdCsv": ""}
			u.Add(cls, p)
		}
		done := csvInts(p["rewardReceivedChallengeIdCsv"])
		var got []string
		for _, id := range ids {
			ch := s.byID("BossQuestChallenge", id)
			if ch == nil || num(ch["challengeGroupId"]) != num(q["challengeGroupId"]) || slices.Contains(done, id) ||
				best > num(ch["needClearSeconds"]) {
				got = append(got, fmt.Sprintf("%d refused", id))
				continue
			}
			done = append(done, id)
			sendPresent(u, num(ch["rewardKind"]), num(ch["rewardId"]), num(ch["rewardAmount"]), s.originalName(fmt.Sprint(ch["name"])), now)
			granted = append(granted, int64(id))
			got = append(got, fmt.Sprintf("%d (%d %d×%d)", id, num(ch["rewardKind"]), num(ch["rewardId"]), num(ch["rewardAmount"])))
		}
		p["rewardReceivedChallengeIdCsv"] = joinInts(done)
		c.note = fmt.Sprintf("boss quest %d best %ds: %v", qID, best, got)
		if len(granted) == 0 && len(ids) > 0 {
			return ErrBossQuestChallengeRewardConditionNg
		}
		return ErrNone
	})
	return msgpack.Map{{Key: "challengeIds", Value: granted}}, code
}

func handleBossQuestOverallPersonalEntry(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	return msgpack.Map{}, s.update(c, func() int {
		bossOverall(u, s.cfg.Now())
		return ErrNone
	})
}

func handleBossQuestOverallPersonalInfoFetch(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	var r store.Record
	s.update(c, func() int {
		r = maps.Clone(bossOverall(u, s.cfg.Now())) // encoded after the store lock is released
		return ErrNone
	})
	c.note = fmt.Sprintf("week wins %d, last week %d, received [%v]", num(r["winQuestCount"]),
		num(r["lastWeekWinQuestCount"]), r["receivedBonusIdCsv"])
	return msgpack.Map{{Key: "data", Value: s.schemas.Map("BossQuestOverallPersonalUserData", r)}}, ErrNone
}

func handleBossQuestOverallBonusRewardReceive(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	ids := c.ints("bonusIds")
	now := s.cfg.Now()
	granted := []any{}
	code = s.update(c, func() int {
		ov := bossOverall(u, now)
		last := num(ov["lastWeekWinQuestCount"])
		done := csvInts(ov["receivedBonusIdCsv"])
		var got []string
		for _, id := range ids {
			b := s.byID("BossQuestOverallBonus", id)
			if b == nil || num(b["winQuestCount"]) > last || slices.Contains(done, id) {
				got = append(got, fmt.Sprintf("%d refused", id))
				continue
			}
			done = append(done, id)
			for _, r := range s.where("BossQuestOverallReward", "overallRewardGroupId", num(b["overallRewardGroupId"])) {
				sendPresent(u, num(r["rewardKind"]), num(r["rewardId"]), num(r["rewardAmount"]),
					fmt.Sprintf("ボスバトル全体進行度報酬 (%d勝)", num(b["winQuestCount"])), now)
			}
			granted = append(granted, int64(id))
			got = append(got, strconv.Itoa(id))
		}
		ov["receivedBonusIdCsv"] = joinInts(done)
		c.note = fmt.Sprintf("last week %d wins: %v", last, got)
		if len(granted) == 0 && len(ids) > 0 {
			return ErrBossQuestOverallBonusConditionNg
		}
		return ErrNone
	})
	return msgpack.Map{{Key: "bonusIds", Value: granted}}, code
}

// BossQuestWorldRankingFetch: the best time of each local player for the boss, fastest first.
func handleBossQuestWorldRankingFetch(s *Server, c *call) (any, int) {
	qID, _ := c.int("bossQuestId")
	const cls, pcls = "BossQuestWorldFastTimeUserData", "BossQuestPersonalFastTimeUserData"
	users := s.store.Users() // before the lock
	var rows []store.Record
	s.update(c, func() int {
		for _, u := range users {
			if u.ResetAt != 0 { // deleted by its player
				continue
			}
			var best store.Record
			for _, r := range u.Records[pcls] {
				if num(r["bossQuestId"]) == qID && (best == nil || num(r["clearSeconds"]) < num(best["clearSeconds"])) {
					best = r
				}
			}
			if best != nil {
				rows = append(rows, store.Record{"bossQuestId": qID, "clearSeconds": best["clearSeconds"],
					"recordTime": best["recordTime"], "partyRecordBinary": best["partyRecordBinary"],
					"ownerUniqueId": u.OwnerUniqueID})
			}
		}
		return ErrNone
	})
	sort.SliceStable(rows, func(i, j int) bool {
		if a, b := num(rows[i]["clearSeconds"]), num(rows[j]["clearSeconds"]); a != b {
			return a < b
		}
		return toFloat(rows[i]["recordTime"]) < toFloat(rows[j]["recordTime"])
	})
	if len(rows) > bossWorldRankingSize {
		rows = rows[:bossWorldRankingSize]
	}
	datas := []any{}
	for i, r := range rows {
		r["fastTimeUniqueId"] = qID*1000 + i + 1
		datas = append(datas, s.schemas.Row(cls, r))
	}
	c.note = fmt.Sprintf("boss quest %d: %d entries", qID, len(datas))
	return msgpack.Map{{Key: "header", Value: s.schemas.Header(cls)}, {Key: "datas", Value: datas}}, ErrNone
}
