package server

// Main story and battle loop (Phase 5, milestone 1).
//
// The client ignores the replies of MainQuestStart/Succeed/Fail/Read, PlayedMainQuestUpdate and
// ScenarioRead (their onXxxApiSucceed are empty). It refetches what changed instead
// (UserInfoRefreshTask targets, see tools/refresh_targets.py):
//
//	MainQuestStartTask   OwnerInfo, MainQuestProgress, BattleSession (+ OwnerRecordInfo)
//	MainQuestSucceedTask OwnerInfo, MainQuestProgress, BattleSession, UnitList, DailyInfo
//	                     (+ the lists the drops touch, RewardObtainingRefreshTask.createTaskAtDropResult)
//	MainQuestReadTask    OwnerRecordInfo, OwnerInfo, MainQuestProgress, GeneralPresentList
//
// So these handlers only change the stored records; the fetch endpoints serve them.
//
// MainQuestStartTask.judgeMainQuestStarted (0xB4EE28) accepts the start when the refetched
// BattleSessionUserData has a token, the requested episode and party, and a token or start time
// that differs from the previous session. The battle reads the drops from its dropResultJson:
// DropResult.importContentsFromJson (0x1265C10) parses {"<waveEnemyId>": [[rewardKind, rewardId,
// rewardAmount, treasureBoxId], ...]}, and the battle looks each wave enemy up by
// waveEnemyMasterData.waveEnemyId (0x11A5CC0). An empty partyEntryJson makes the client use the
// party record (BattleSessionUserData.getPartySlotInfos 0xCD266C).
//
// AP: the cost is checked at Start and charged at Succeed (AppApiErrorCode has
// MainQuestSucceedFailedAtApShortage), so a lost battle costs nothing.
//
// Game money: the battle adds each defeated enemy's dropGameMoneyCount itself and reports only
// the skill bonus in dropBonusBinary (BattleWorld.makeDropBonusGameMoneyInfo reads
// getAcquiredBonusGameMoneyValue), so the server adds the wave enemies' base money.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	mrand "math/rand/v2"
	"strconv"
	"strings"

	"barcarolle-rev/internal/apicodec"
	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrUnitNotExists                   = 21001
	ErrPartyNotExists                  = 21003
	ErrBattleSessionTokenUnmatched     = 21004
	ErrMainQuestStartConditionNg       = 30000
	ErrMainQuestStartApShortage        = 30001
	ErrMainQuestReadConditionNg        = 30100
	ErrMainQuestSucceedApShortage      = 31101
	ErrMainQuestSucceedFailConditionNg = 31100
)

func init() {
	for k, v := range map[string]handler{
		"MainQuestStart":        handleMainQuestStart,
		"MainQuestSucceed":      handleMainQuestSucceed,
		"MainQuestFail":         handleMainQuestFail,
		"MainQuestRead":         handleMainQuestRead,
		"PlayedMainQuestUpdate": handlePlayedMainQuestUpdate,
		"UsedPartyUpdate":       handleUsedPartyUpdate,
		"ScenarioRead":          handleScenarioRead,
		"BattleSessionFetch":    handleBattleSessionFetch,
	} {
		handlers[k] = v
	}
}

func randToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// rollDrops decides the wave's drops: for each wave enemy with a dropGroupId, every Drop row of
// the group drops with probability dropRate/10000, and then one of its five entries is picked by
// dropWeight.
func (s *Server) rollDrops(waveID int, rng *mrand.Rand) map[string][][4]int {
	out := map[string][][4]int{}
	for _, we := range s.where("WaveEnemy", "waveId", waveID) {
		e := s.byID("Enemy", num(we["enemyId"]))
		if e == nil || num(e["dropGroupId"]) == 0 {
			continue
		}
		for _, d := range s.where("Drop", "dropGroupId", num(e["dropGroupId"])) {
			if rng.IntN(10000) >= num(d["dropRate"]) {
				continue
			}
			total := 0
			for i := 1; i <= 5; i++ {
				if num(d[fmt.Sprintf("rewardKind%d", i)]) != 0 {
					total += num(d[fmt.Sprintf("dropWeight%d", i)])
				}
			}
			if total <= 0 {
				continue
			}
			pick := rng.IntN(total)
			for i := 1; i <= 5; i++ {
				k := num(d[fmt.Sprintf("rewardKind%d", i)])
				if k == 0 {
					continue
				}
				if pick -= num(d[fmt.Sprintf("dropWeight%d", i)]); pick < 0 {
					key := strconv.Itoa(num(we["waveEnemyId"]))
					out[key] = append(out[key], [4]int{k, num(d[fmt.Sprintf("rewardId%d", i)]),
						num(d[fmt.Sprintf("rewardAmount%d", i)]), num(d[fmt.Sprintf("treasureBoxId%d", i)])})
					break
				}
			}
		}
	}
	return out
}

// waveMoney is the base game money of a wave: every wave enemy's dropGameMoneyCount.
func (s *Server) waveMoney(waveID int) int {
	n := 0
	for _, we := range s.where("WaveEnemy", "waveId", waveID) {
		if e := s.byID("Enemy", num(we["enemyId"])); e != nil {
			n += num(e["dropGameMoneyCount"])
		}
	}
	return n
}

// questProgress returns the episode's progress record (nil if none).
func questProgress(u *store.User, episodeID int) store.Record {
	return find(u, "MainQuestEpisodeProgressUserData", "mainQuestEpisodeId", episodeID)
}

// setQuestProgress raises an episode's status (never lowers it). Returns true if the episode was
// cleared for the first time.
func setQuestProgress(u *store.User, episodeID, status int) bool {
	p := questProgress(u, episodeID)
	if p == nil {
		p = store.Record{"mainQuestEpisodeProgressUniqueId": u.NewID("MainQuestEpisodeProgressUserData"),
			"ownerUniqueId": u.OwnerUniqueID, "mainQuestEpisodeId": episodeID, "mainQuestProgressStatus": 0}
		u.Add("MainQuestEpisodeProgressUserData", p)
	}
	old := num(p["mainQuestProgressStatus"])
	if status > old {
		p["mainQuestProgressStatus"] = status
	}
	return status == mainQuestEpisodeCleared && old != mainQuestEpisodeCleared
}

// episodeQuest returns an episode and its battle (MainQuest) row.
func (s *Server) episodeQuest(episodeID int) (ep, quest row) {
	ep = s.byID("MainQuestEpisode", episodeID)
	if ep != nil && num(ep["mainQuestId"]) != 0 {
		quest = s.byID("MainQuest", num(ep["mainQuestId"]))
	}
	return
}

// MainQuestStart {mainQuestEpisodeId, partyUniqueId}: opens a battle session with the drops
// decided now. AP is only checked here.
func handleMainQuestStart(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	epID, _ := c.int("mainQuestEpisodeId")
	partyID, _ := c.int("partyUniqueId")
	ep, quest := s.episodeQuest(epID)
	if quest == nil {
		c.note = fmt.Sprintf("episode %d has no battle", epID)
		return nil, ErrMainQuestStartConditionNg
	}
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		if find(u, "PartyUserData", "partyUniqueId", partyID) == nil {
			c.note = fmt.Sprintf("party %d not found", partyID)
			return ErrPartyNotExists
		}
		cost := num(quest["consumedAp"])
		if ap := s.nowAp(owner(u), now); ap < cost {
			c.note = fmt.Sprintf("AP %d < %d", ap, cost)
			return ErrMainQuestStartApShortage
		}
		waveID := num(quest["waveId"])
		drops := s.rollDrops(waveID, mrand.New(mrand.NewPCG(mrand.Uint64(), mrand.Uint64())))
		dj, _ := json.Marshal(drops)
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		u.Add("BattleSessionUserData", store.Record{
			"battleSessionUniqueId": u.NewID("BattleSessionUserData"), "ownerUniqueId": u.OwnerUniqueID,
			"battleSessionToken": randToken(), "waveId": waveID, "battleRuleId": defaultBattleRuleID,
			"partyUniqueId": partyID, "partyEntryJson": "", "partyOnmyoSkillEntryJson": "",
			"mainQuestEpisodeId": epID, "dropResultJson": string(dj), "sessionStartTime": float64(now),
		})
		setQuestProgress(u, epID, mainQuestEpisodeTried)
		c.note = fmt.Sprintf("episode %d (%v) wave %d, drops %s", epID, ep["name"], waveID, dj)
		return ErrNone
	})
}

// session returns the user's battle session if its token matches (any session if token is "").
func session(u *store.User, token string) store.Record {
	for _, r := range u.Records["BattleSessionUserData"] {
		if token == "" || r["battleSessionToken"] == token {
			return r
		}
	}
	return nil
}

// dropBonus decodes dropBonusBinary (DropBonusInfo.exportInfoToBonusBinary: Base64 text of a
// MessagePack array [[gameMoneyAmount], [[skillPowerId, powerCount]...], [premiumId,
// exchangeItemId, slotTotalPlusAmount]]). Returns the bonus game money and the decoded value.
func dropBonus(v any) (int, any) {
	b, _ := v.([]byte)
	if s, ok := v.(string); ok {
		b = []byte(s)
	}
	if len(b) == 0 {
		return 0, nil
	}
	raw := b
	if d, err := apicodec.B64Decode(strings.TrimSpace(string(b))); err == nil {
		raw = d
	}
	info, err := msgpack.Unmarshal(raw)
	if err != nil {
		return 0, fmt.Sprintf("undecoded %x", b)
	}
	arr, _ := info.([]any)
	if len(arr) > 0 {
		if gm, ok := arr[0].([]any); ok && len(gm) > 0 {
			return max(0, num(gm[0])), info
		}
	}
	return 0, info
}

// MainQuestSucceed {battleSessionToken, dropBonusBinary}: charges AP and gives the session's
// drops, base + bonus game money, user and unit experience and the first-clear reward.
func handleMainQuestSucceed(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	token := c.str("battleSessionToken")
	bonusV, _ := c.req.Get("dropBonusBinary")
	bonusMoney, bonusInfo := dropBonus(bonusV)
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		sess := session(u, token)
		if sess == nil {
			c.note = "no session with this token"
			return ErrBattleSessionTokenUnmatched
		}
		epID := num(sess["mainQuestEpisodeId"])
		ep, quest := s.episodeQuest(epID)
		if quest == nil {
			c.note = fmt.Sprintf("session episode %d has no battle", epID)
			return ErrMainQuestSucceedFailConditionNg
		}
		o := owner(u)
		cost := num(quest["consumedAp"])
		ap := s.nowAp(o, now)
		if ap < cost {
			c.note = fmt.Sprintf("AP %d < %d", ap, cost)
			return ErrMainQuestSucceedApShortage
		}
		s.setAp(o, ap-cost, now)

		got := s.grantDrops(u, sess, now)
		money := s.waveMoney(num(sess["waveId"])) + bonusMoney
		addGameMoney(u, int64(money))
		levels := s.addUserExp(u, num(quest["obtainedUserExperience"]), now)
		if p := find(u, "PartyUserData", "partyUniqueId", num(sess["partyUniqueId"])); p != nil {
			for _, unit := range partyUnits(u, p) {
				s.addUnitExp(unit, num(quest["obtainedUnitExperience"]))
			}
		}
		if setQuestProgress(u, epID, mainQuestEpisodeCleared) {
			if g, err := s.grant(u, num(ep["rewardKind"]), num(ep["rewardId"]), num(ep["rewardAmount"]), now); err == nil && g != "" {
				got = append(got, "first clear "+g)
			}
		}
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		bj, _ := json.Marshal(msgpack.JSONable(bonusInfo))
		c.note = fmt.Sprintf("episode %d cleared: AP -%d, money +%d (bonus %s), user exp +%d (levels +%d), drops %v",
			epID, cost, money, bj, num(quest["obtainedUserExperience"]), levels, got)
		return ErrNone
	})
}

// MainQuestFail {battleSessionToken}: closes the session; nothing is charged.
func handleMainQuestFail(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	return msgpack.Map{}, s.update(c, func() int {
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		return ErrNone
	})
}

// MainQuestRead {mainQuestEpisodeId}: a story (adventure) episode was read: cleared, first-clear
// reward given.
func handleMainQuestRead(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	epID, _ := c.int("mainQuestEpisodeId")
	ep := s.byID("MainQuestEpisode", epID)
	if ep == nil {
		c.note = fmt.Sprintf("episode %d unknown", epID)
		return nil, ErrMainQuestReadConditionNg
	}
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		c.note = fmt.Sprintf("episode %d read", epID)
		if setQuestProgress(u, epID, mainQuestEpisodeCleared) {
			if g, err := s.grant(u, num(ep["rewardKind"]), num(ep["rewardId"]), num(ep["rewardAmount"]), now); err == nil && g != "" {
				c.note += ", first clear " + g
			}
		}
		return ErrNone
	})
}

// PlayedMainQuestUpdate {mainQuestEpisodeId}: OwnerRecordUserData.lastPlayedMainQuestEpisodeId
// (checked by OwnerRecordUserData.isPlayedMainQuestUpdateRequired).
func handlePlayedMainQuestUpdate(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	epID, _ := c.int("mainQuestEpisodeId")
	return msgpack.Map{}, s.update(c, func() int {
		ownerRecord(u)["lastPlayedMainQuestEpisodeId"] = epID
		return ErrNone
	})
}

// UsedPartyUpdate {partyUniqueId}: OwnerUserData.lastUsedPartyUniqueId.
func handleUsedPartyUpdate(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	partyID, _ := c.int("partyUniqueId")
	return msgpack.Map{}, s.update(c, func() int {
		owner(u)["lastUsedPartyUniqueId"] = partyID
		return ErrNone
	})
}

// ScenarioRead {adventureId, skipped, playNumber}: ScenarioReadTask.judgeReadDone (0x13C0070)
// wants the refetched record's playCount >= playNumber.
func handleScenarioRead(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	adv, _ := c.int("adventureId")
	play, _ := c.int("playNumber")
	skipped, _ := c.req.Get("skipped")
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		r := find(u, "ScenarioReadRecordUserData", "adventureId", adv)
		if r == nil {
			r = store.Record{"recordUniqueId": u.NewID("ScenarioReadRecordUserData"), "ownerUniqueId": u.OwnerUniqueID,
				"adventureId": adv, "playCount": 0, "skipCount": 0}
			u.Add("ScenarioReadRecordUserData", r)
		}
		r["playCount"] = max(num(r["playCount"])+1, play)
		if skipped == true {
			r["skipCount"] = num(r["skipCount"]) + 1
		}
		r["lastReadTime"] = float64(now)
		c.note = fmt.Sprintf("adventure %d play %d", adv, num(r["playCount"]))
		return ErrNone
	})
}

// BattleSessionFetch: {started, data}. extractBattleSessionFetchApiResponseContents (0xB00EA8)
// reads data only when started is true, and merges it into the cached record, so every field is
// sent.
func handleBattleSessionFetch(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	sess := session(u, "")
	if sess == nil {
		return msgpack.Map{{Key: "started", Value: false},
			{Key: "data", Value: s.schemas.Map("BattleSessionUserData", store.Record{"ownerUniqueId": u.OwnerUniqueID})}}, ErrNone
	}
	return msgpack.Map{{Key: "started", Value: true}, {Key: "data", Value: s.schemas.Map("BattleSessionUserData", sess)}}, ErrNone
}
