package server

// Tower (アーク防衛戦, Phase 6): five element towers of 51 floors, one open per week
// (TowerQuestSchedule; the rotation is continued past 2023 by master.extendTowerSchedule). Opens
// with mission 4002 (main chapter 2, checked by the client). Floors pay tower medals (exchange
// item 12) and items once per weekly entry; there is no AP cost.
//
// Records: TowerQuestProgressUserData per tower {towerQuestId, clearFloorNumber,
// pastBestClearFloorNumber, entryScheduleId}; the current floor is clearFloorNumber + 1
// (getCurrentFloorNumber). A run is one battle session that climbs floor by floor:
//   - TowerQuestEntry {scheduleId}: done when the tower's record has entryScheduleId == scheduleId
//     (judgeEntryDone). Entering a new week moves clearFloorNumber into pastBestClearFloorNumber
//     (kept as the best) and restarts from floor 1. Refetches TowerQuestProgress, OwnerRecordInfo.
//   - TowerQuestStart {scheduleId, floorId, partyUniqueId}: a session with towerQuestScheduleId,
//     startTowerQuestFloorId = currentTowerQuestFloorId = floorId and the party
//     (judgeTowerQuestStarted). waveId = the floor's TowerQuestBattle.waveId.
//   - TowerQuestMove {battleSessionToken, resultBinary, fromFloorId, toFloorId}: the floor was won;
//     done when currentTowerQuestFloorId == toFloorId (judgeMoveDone). The server records the clear
//     and pays the floor's TowerQuestReward group here, so a run cut short keeps what it earned.
//   - TowerQuestFinish {battleSessionToken} -> {clearFloorIds}: ends the run; the client builds the
//     result screen from those floors' reward groups (TowerQuestFinishResult.newResultAtClearFloor).
//
// Not checked: resultBinary (the battle runs on the client) and the time limit.

import (
	"fmt"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrTowerQuestEntryConditionNg  = 48100
	ErrTowerQuestEntryTermNg       = 48101
	ErrTowerQuestStartConditionNg  = 48200
	ErrTowerQuestStartExpired      = 48201
	ErrTowerQuestMoveConditionNg   = 48300
	ErrTowerQuestFinishConditionNg = 48400

	towerSessionCleared = "towerClearedFloorIds" // server-only session field (not in the schema)
)

func init() {
	handlers["TowerQuestEntry"] = handleTowerQuestEntry
	handlers["TowerQuestStart"] = handleTowerQuestStart
	handlers["TowerQuestMove"] = handleTowerQuestMove
	handlers["TowerQuestFinish"] = handleTowerQuestFinish
}

func towerOpen(sch row, now int64) bool {
	t := float64(now)
	return sch != nil && toFloat(sch["openStartTime"]) <= t && t <= toFloat(sch["openEndTime"])
}

func towerProgress(u *store.User, towerID int) store.Record {
	return find(u, "TowerQuestProgressUserData", "towerQuestId", towerID)
}

// towerFloorWave is the wave of a floor's battle (0 if unknown).
func (s *Server) towerFloorWave(floor row) int {
	if b := s.byID("TowerQuestBattle", num(floor["battleId"])); b != nil {
		return num(b["waveId"])
	}
	return 0
}

func handleTowerQuestEntry(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	id, _ := c.int("scheduleId")
	now := s.cfg.Now().Unix()
	sch := s.byID("TowerQuestSchedule", id)
	if sch == nil {
		return nil, ErrTowerQuestEntryConditionNg
	}
	if !towerOpen(sch, now) {
		c.note = fmt.Sprintf("schedule %d closed", id)
		return nil, ErrTowerQuestEntryTermNg
	}
	tower := num(sch["towerQuestId"])
	return msgpack.Map{}, s.update(c, func() int {
		p := towerProgress(u, tower)
		if p == nil {
			p = store.Record{"towerQuestProgressUniqueId": u.NewID("TowerQuestProgressUserData"),
				"ownerUniqueId": u.OwnerUniqueID, "towerQuestId": tower, "clearFloorNumber": 0,
				"pastBestClearFloorNumber": 0, "entryScheduleId": 0}
			u.Add("TowerQuestProgressUserData", p)
		}
		if num(p["entryScheduleId"]) != id {
			p["pastBestClearFloorNumber"] = max(num(p["pastBestClearFloorNumber"]), num(p["clearFloorNumber"]))
			p["clearFloorNumber"], p["entryScheduleId"] = 0, id
		}
		c.note = fmt.Sprintf("tower %d schedule %d, floor %d", tower, id, num(p["clearFloorNumber"])+1)
		return ErrNone
	})
}

func handleTowerQuestStart(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	schID, _ := c.int("scheduleId")
	floorID, _ := c.int("floorId")
	partyID, _ := c.int("partyUniqueId")
	now := s.cfg.Now().Unix()
	sch := s.byID("TowerQuestSchedule", schID)
	floor := s.byID("TowerQuestFloor", floorID)
	if sch == nil || floor == nil || num(floor["towerQuestId"]) != num(sch["towerQuestId"]) {
		c.note = fmt.Sprintf("schedule %d / floor %d mismatch", schID, floorID)
		return nil, ErrTowerQuestStartConditionNg
	}
	if !towerOpen(sch, now) {
		return nil, ErrTowerQuestStartExpired
	}
	return msgpack.Map{}, s.update(c, func() int {
		p := towerProgress(u, num(sch["towerQuestId"]))
		if p == nil || num(p["entryScheduleId"]) != schID {
			c.note = "not entered this week"
			return ErrTowerQuestStartConditionNg
		}
		if fn := num(floor["floorNumber"]); fn > num(p["clearFloorNumber"])+1 {
			c.note = fmt.Sprintf("floor %d above the current floor %d", fn, num(p["clearFloorNumber"])+1)
			return ErrTowerQuestStartConditionNg
		}
		if find(u, "PartyUserData", "partyUniqueId", partyID) == nil {
			return ErrPartyNotExists
		}
		wave := s.towerFloorWave(floor)
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		u.Add("BattleSessionUserData", store.Record{
			"battleSessionUniqueId": u.NewID("BattleSessionUserData"), "ownerUniqueId": u.OwnerUniqueID,
			"battleSessionToken": s.randToken(), "waveId": wave, "battleRuleId": defaultBattleRuleID,
			"partyUniqueId": partyID, "partyEntryJson": "", "partyOnmyoSkillEntryJson": "",
			"towerQuestScheduleId": schID, "startTowerQuestFloorId": floorID, "currentTowerQuestFloorId": floorID,
			"dropResultJson": "", "sessionStartTime": float64(now), towerSessionCleared: []any{},
		})
		c.note = fmt.Sprintf("tower %d floor %d (wave %d)", num(sch["towerQuestId"]), num(floor["floorNumber"]), wave)
		return ErrNone
	})
}

func handleTowerQuestMove(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	token := c.str("battleSessionToken")
	from, _ := c.int("fromFloorId")
	to, _ := c.int("toFloorId")
	now := s.cfg.Now().Unix()
	return msgpack.Map{}, s.update(c, func() int {
		sess := session(u, token)
		ff := s.byID("TowerQuestFloor", from)
		if sess == nil || ff == nil || num(sess["currentTowerQuestFloorId"]) != from {
			c.note = fmt.Sprintf("no session at floor %d", from)
			return ErrTowerQuestMoveConditionNg
		}
		tf := s.byID("TowerQuestFloor", to)
		if to != 0 && (tf == nil || num(tf["towerQuestId"]) != num(ff["towerQuestId"]) ||
			num(tf["floorNumber"]) != num(ff["floorNumber"])+1) {
			c.note = fmt.Sprintf("floor %d -> %d is not one up", from, to)
			return ErrTowerQuestMoveConditionNg
		}
		p := towerProgress(u, num(ff["towerQuestId"]))
		if p == nil {
			return ErrTowerQuestMoveConditionNg
		}
		var got []string
		fn := num(ff["floorNumber"])
		if fn > num(p["clearFloorNumber"]) { // first clear this week: pay the floor
			p["clearFloorNumber"] = fn
			if b := s.byID("TowerQuestBattle", num(ff["battleId"])); b != nil {
				for _, r := range s.where("TowerQuestReward", "towerQuestRewardGroupId", num(b["clearRewardGroupId"])) {
					d, err := s.grant(u, num(r["rewardKind"]), num(r["rewardId"]), num(r["rewardAmount"]), now)
					if err != nil {
						got = append(got, err.Error())
						continue
					}
					got = append(got, d)
				}
			}
		}
		cleared, _ := sess[towerSessionCleared].([]any)
		sess[towerSessionCleared] = append(cleared, int64(from))
		sess["currentTowerQuestFloorId"] = to
		if tf != nil {
			sess["waveId"] = s.towerFloorWave(tf)
		}
		c.note = fmt.Sprintf("floor %d cleared -> %d: %v", fn, to, got)
		return ErrNone
	})
}

func handleTowerQuestFinish(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	token := c.str("battleSessionToken")
	var cleared []any
	code = s.update(c, func() int {
		sess := session(u, token)
		if sess == nil || num(sess["towerQuestScheduleId"]) == 0 {
			return ErrTowerQuestFinishConditionNg
		}
		cleared, _ = sess[towerSessionCleared].([]any)
		remove(u, "BattleSessionUserData", func(store.Record) bool { return true })
		c.note = fmt.Sprintf("run over, cleared %v", cleared)
		return ErrNone
	})
	if cleared == nil {
		cleared = []any{}
	}
	return msgpack.Map{{Key: "clearFloorIds", Value: cleared}}, code
}
