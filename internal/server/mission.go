package server

// Presents, login bonus, daily check and missions (Phase 5, milestone 4).
//
// - LoginBonusCheck progresses every open login bonus once per game day and sends the day's
//   rewards to the present box; the client then refetches LoginBonusProgressList and
//   GeneralPresentList and shows the login bonus screens for the returned loginBonusIds.
//   Campaign bonuses (ids 3–25, 2022–23) follow the event rotation; progress last updated
//   before a row's current openStartTime is from an earlier run and starts again at day 1.
// - PresentReceive moves presents into the history and gives their rewards; the client refetches
//   the lists the rewards touch (RewardObtainingRefreshTask.createTaskAtPresentReceiveResult).
// - DailyCheck resets the daily/weekly counters (DailyUserData, WeeklyUserData) and daily/weekly
//   missions at the 05:00 border and counts login days (OwnerRecordUserData).
// - Missions: the client computes progress itself (MissionProgressUtility) and reports it with
//   MissionProgressUpdate; the server stores it and pays MissionRewardReceive. The Mission table
//   is an authored replacement (tools/gen_missions.py).

import (
	"fmt"
	"time"

	"barcarolle-rev/internal/master"
	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrPresentNotExists                 = 29000
	ErrPresentReceiveExpired            = 29002
	ErrMissionRewardConditionNg         = 41000
	ErrMissionRewardAlreadyReceived     = 41001
	ErrMissionRewardNotCompleted        = 41002
	ErrMissionRewardNotOccurred         = 41004
	ErrMissionProgressUpdateConditionNg = 41050

	presentBoxGeneral = 1
	presentTerm       = 180 * 24 * time.Hour // how long a present stays receivable (our choice)
	presentHistoryMax = 200

	loginBonusOnce, loginBonusLoop = 1, 2
	loginBonusContinuation         = 1 // LoginBonusDaysCalculation (2 = Total)

	missionOnce, missionLoop, missionDaily, missionWeekly = 1, 2, 3, 4
	missionAfterCompleted                                 = 1 // MissionOccurrenceCondition
)

func init() {
	for k, v := range map[string]handler{
		"PresentReceive":        handlePresentReceive,
		"LoginBonusCheck":       handleLoginBonusCheck,
		"DailyCheck":            handleDailyCheck,
		"MissionProgressUpdate": handleMissionProgressUpdate,
		"MissionRewardReceive":  handleMissionRewardReceive,
		"MissionProgressClean":  handleMissionProgressClean,
	} {
		handlers[k] = v
	}
}

// ---- presents

// sendPresent puts a reward into the general present box.
func sendPresent(u *store.User, kind, id, amount int, desc string, now time.Time) {
	u.Add("PresentUserData", store.Record{"presentUniqueId": u.NewID("PresentUserData"), "ownerUniqueId": u.OwnerUniqueID,
		"rewardKind": kind, "rewardId": id, "rewardAmount": amount, "description": desc,
		"distributionTime": float64(now.Unix()), "receivableTerm": float64(now.Add(presentTerm).Unix()),
		"presentBoxKind": presentBoxGeneral})
}

func handlePresentReceive(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	ids := c.ints("presentUniqueIds")
	now := s.cfg.Now()
	got := []any{}
	code = s.update(c, func() int {
		for _, id := range ids {
			p := find(u, "PresentUserData", "presentUniqueId", id)
			if p == nil {
				continue // already received (e.g. a retried request)
			}
			if toFloat(p["receivableTerm"]) < float64(now.Unix()) {
				if len(ids) == 1 {
					return ErrPresentReceiveExpired
				}
				continue
			}
			kind, rid, amount := num(p["rewardKind"]), num(p["rewardId"]), num(p["rewardAmount"])
			if _, err := s.grant(u, kind, rid, amount, now.Unix()); err != nil {
				c.note += fmt.Sprintf(" present %d: %v;", id, err)
				continue
			}
			remove(u, "PresentUserData", func(r store.Record) bool { return num(r["presentUniqueId"]) == id })
			rec := ownerRecord(u)
			rec["presentReceivedCount"] = num(rec["presentReceivedCount"]) + 1
			hid := u.NewID("PresentHistoryUserData")
			u.Add("PresentHistoryUserData", store.Record{"presentHistoryUniqueId": hid, "ownerUniqueId": u.OwnerUniqueID,
				"rewardKind": kind, "rewardId": rid, "rewardAmount": amount, "description": p["description"],
				"distributionTime": p["distributionTime"], "receivedTime": float64(now.Unix()),
				"receivedNumber": num(rec["presentReceivedCount"])})
			got = append(got, hid)
		}
		if h := u.Records["PresentHistoryUserData"]; len(h) > presentHistoryMax {
			u.Records["PresentHistoryUserData"] = h[len(h)-presentHistoryMax:]
		}
		if len(got) == 0 && len(ids) > 0 {
			return ErrPresentNotExists
		}
		return ErrNone
	})
	if code != ErrNone {
		return nil, code
	}
	c.note = fmt.Sprintf("received %d of %d presents", len(got), len(ids)) + c.note
	return msgpack.Map{{Key: "presentHistoryUniqueIds", Value: got}}, ErrNone
}

// ---- daily counters and login days

func timeField(r store.Record, k string) time.Time { return time.Unix(int64(toFloat(r[k])), 0) }

// counters returns the user's DailyUserData and WeeklyUserData, reset (with the daily/weekly
// missions) if the 05:00 day or the Monday week changed since their lastUpdateTime.
func (s *Server) counters(u *store.User, now time.Time) (daily, weekly store.Record) {
	day, week, _ := gameDay(now)
	get := func(class, pk string) (store.Record, bool) {
		r := u.First(class)
		if r == nil {
			r = store.Record{pk: u.NewID(class), "ownerUniqueId": u.OwnerUniqueID, "lastUpdateTime": float64(0)}
			u.Add(class, r)
		}
		return r, true
	}
	daily, _ = get("DailyUserData", "dailyUniqueId")
	weekly, _ = get("WeeklyUserData", "weeklyUniqueId")
	if d0, _, _ := gameDay(timeField(daily, "lastUpdateTime")); !d0.Equal(day) {
		if prev := int64(toFloat(daily["lastUpdateTime"])); prev > 0 {
			s.applyExchangeItemResets(u, prev, now.Unix())
		}
		for _, k := range []string{"specialQuestClearCount", "equipmentEnhancementCount", "gachaBoughtCount", "expeditionReservedCount"} {
			daily[k] = 0
		}
		s.resetMissions(u, missionDaily)
		resetSpecialQuestDaily(u)
		resetRaidDaily(u)
	}
	if _, w0, _ := gameDay(timeField(weekly, "lastUpdateTime")); !w0.Equal(week) {
		weekly["specialQuestClearCount"], weekly["equipmentEnhancementCount"] = 0, 0
		s.resetMissions(u, missionWeekly)
	}
	daily["lastUpdateTime"], weekly["lastUpdateTime"] = float64(now.Unix()), float64(now.Unix())
	return daily, weekly
}

// applyExchangeItemResets clears the exchange items whose ExchangeItemReset time fell in
// (prev, now]: event currencies a week after their event's shop closed, the A/D memory tickets
// monthly, the first エンドエルピス period's items at its end. All resets are at 05:00, the day
// change, so counters() runs this on a player's first action of a new game day; the client
// refetches ExchangeItemList after DailyCheck. The table follows the event rotation, so a row may
// already name its next run: the run before it (one period earlier) is checked too.
func (s *Server) applyExchangeItemResets(u *store.User, prev, now int64) {
	for _, r := range s.rows("ExchangeItemReset") {
		t := int64(toFloat(r["resetTime"]))
		for _, at := range []int64{t, t - master.RotationPeriod} {
			if prev < at && at <= now {
				if it := find(u, "ExchangeItemUserData", "exchangeItemId", num(r["exchangeItemId"])); it != nil {
					it["havingCount"] = 0
				}
			}
		}
	}
}

// countDaily adds n to a daily counter (and the weekly one of the same name, if any).
func (s *Server) countDaily(u *store.User, field string, n int, now time.Time) {
	d, w := s.counters(u, now)
	d[field] = num(d[field]) + n
	if field == "specialQuestClearCount" || field == "equipmentEnhancementCount" {
		w[field] = num(w[field]) + n
	}
}

func (s *Server) resetMissions(u *store.User, control int) {
	for _, r := range u.Records["MissionProgressUserData"] {
		if m := s.byID("Mission", num(r["missionId"])); m != nil && num(m["missionControlKind"]) == control {
			r["rewardReceived"], r["doneCount"], r["progressRate"] = false, 0, float32(0)
		}
	}
}

// countLogin counts today's login once (OwnerRecordUserData total/continuous/best login days).
// The last counted day is kept in the record under "lastLoginDay" (not a client field).
func countLogin(u *store.User, now time.Time) bool {
	rec := ownerRecord(u)
	day, _, _ := gameDay(now)
	last := time.Unix(int64(toFloat(rec["lastLoginDay"])), 0)
	if toFloat(rec["lastLoginDay"]) != 0 && !last.Before(day) {
		return false
	}
	if toFloat(rec["lastLoginDay"]) != 0 && last.Equal(day.AddDate(0, 0, -1)) {
		rec["continuousLoginDays"] = num(rec["continuousLoginDays"]) + 1
	} else {
		rec["continuousLoginDays"] = 1
	}
	rec["totalLoginDays"] = num(rec["totalLoginDays"]) + 1
	rec["bestContinuousLoginDays"] = max(num(rec["bestContinuousLoginDays"]), num(rec["continuousLoginDays"]))
	rec["lastLoginDay"] = float64(day.Unix())
	return true
}

func handleDailyCheck(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	now := s.cfg.Now()
	code = s.update(c, func() int {
		s.counters(u, now)
		if countLogin(u, now) {
			c.note = fmt.Sprintf("new day: login days %d", num(ownerRecord(u)["totalLoginDays"]))
		}
		return ErrNone
	})
	return msgpack.Map{}, code
}

// ---- login bonus

func handleLoginBonusCheck(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	now := s.cfg.Now()
	day, _, _ := gameDay(now)
	ids := []any{}
	code = s.update(c, func() int {
		countLogin(u, now) // in case DailyCheck didn't run first
		for _, lb := range s.rows("LoginBonus") {
			t := float64(now.Unix())
			if t < toFloat(lb["openStartTime"]) || t > toFloat(lb["openEndTime"]) || num(lb["loginBonusTargetCondition"]) != 0 {
				continue
			}
			id, total := num(lb["loginBonusId"]), num(lb["totalDays"])
			p := find(u, "LoginBonusProgressUserData", "loginBonusId", id)
			if p == nil {
				p = store.Record{"loginBonusUniqueId": u.NewID("LoginBonusProgressUserData"), "ownerUniqueId": u.OwnerUniqueID,
					"loginBonusId": id, "days": 0, "lastUpdateTime": float64(0)}
				u.Add("LoginBonusProgressUserData", p)
			}
			last := timeField(p, "lastUpdateTime")
			if d0, _, _ := gameDay(last); toFloat(p["lastUpdateTime"]) != 0 && !d0.Before(day) {
				continue // already today
			}
			days := num(p["days"])
			if toFloat(p["lastUpdateTime"]) != 0 && toFloat(p["lastUpdateTime"]) < toFloat(lb["openStartTime"]) {
				days = 0 // progress from an earlier run of a rotated campaign
			}
			if num(lb["loginBonusKind"]) == loginBonusOnce && days >= total {
				continue // finished
			}
			if num(lb["loginBonusDaysCalculation"]) == loginBonusContinuation {
				if d0, _, _ := gameDay(last); !d0.Equal(day.AddDate(0, 0, -1)) {
					days = 0
				}
			}
			days++
			if days > total {
				days = 1 // Loop
			}
			p["days"], p["lastUpdateTime"] = days, float64(now.Unix())
			for _, r := range s.where("LoginBonusReward", "loginBonusRewardGroupId", num(lb["loginBonusRewardGroupId"])) {
				if num(r["days"]) == days {
					sendPresent(u, num(r["rewardKind"]), num(r["rewardId"]), num(r["rewardAmount"]),
						fmt.Sprintf("%s %d日目の報酬です。", s.originalName(fmt.Sprint(lb["name"])), days), now)
				}
			}
			ids = append(ids, id)
		}
		return ErrNone
	})
	if code != ErrNone {
		return nil, code
	}
	c.note = fmt.Sprintf("login bonuses progressed: %v", ids)
	return msgpack.Map{{Key: "loginBonusIds", Value: ids}, {Key: "passportIds", Value: []any{}},
		{Key: "passportDayses", Value: []any{}}}, ErrNone
}

// ---- missions

func missionRecord(u *store.User, missionID int) store.Record {
	r := find(u, "MissionProgressUserData", "missionId", missionID)
	if r == nil {
		r = store.Record{"missionUniqueId": u.NewID("MissionProgressUserData"), "ownerUniqueId": u.OwnerUniqueID,
			"missionId": missionID, "rewardReceived": false, "doneCount": 0, "progressRate": float32(0)}
		u.Add("MissionProgressUserData", r)
	}
	return r
}

func handleMissionProgressUpdate(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	ids := c.ints("missionIds")
	v, _ := c.req.Get("progressRates")
	rates, _ := v.([]any)
	if len(rates) != len(ids) {
		return nil, ErrMissionProgressUpdateConditionNg
	}
	now := s.cfg.Now()
	code = s.update(c, func() int {
		s.counters(u, now) // resets daily/weekly missions first if the day changed
		for i, id := range ids {
			if s.byID("Mission", id) == nil {
				continue
			}
			missionRecord(u, id)["progressRate"] = float32(toFloat(rates[i]))
		}
		return ErrNone
	})
	c.note = fmt.Sprintf("%d missions", len(ids))
	return msgpack.Map{}, code
}

func handleMissionRewardReceive(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	ids := c.ints("missionIds")
	now := s.cfg.Now()
	got := []any{}
	firstErr := ErrNone
	code = s.update(c, func() int {
		s.counters(u, now)
		for _, id := range ids {
			m := s.byID("Mission", id)
			if m == nil {
				firstErr = cmpErr(firstErr, ErrMissionRewardConditionNg)
				continue
			}
			if num(m["occurrenceCondition"]) == missionAfterCompleted {
				if pre := find(u, "MissionProgressUserData", "missionId", num(m["occurrenceValue"])); pre == nil ||
					(!truthy(pre["rewardReceived"]) && num(pre["doneCount"]) == 0) {
					firstErr = cmpErr(firstErr, ErrMissionRewardNotOccurred)
					continue
				}
			}
			r := missionRecord(u, id)
			loop := num(m["missionControlKind"]) == missionLoop
			if !loop && truthy(r["rewardReceived"]) {
				firstErr = cmpErr(firstErr, ErrMissionRewardAlreadyReceived)
				continue
			}
			if toFloat(r["progressRate"]) < 1 {
				firstErr = cmpErr(firstErr, ErrMissionRewardNotCompleted)
				continue
			}
			if _, err := s.grant(u, num(m["rewardKind"]), num(m["rewardId"]), num(m["rewardAmount"]), now.Unix()); err != nil {
				c.note += fmt.Sprintf(" mission %d: %v;", id, err)
				continue
			}
			r["doneCount"] = num(r["doneCount"]) + 1
			if loop {
				r["progressRate"] = float32(0) // the client recomputes it against the grown target
			} else {
				r["rewardReceived"] = true
			}
			got = append(got, id)
		}
		if len(got) == 0 {
			return cmpErr(firstErr, ErrMissionRewardNotCompleted)
		}
		return ErrNone
	})
	if code != ErrNone {
		return nil, code
	}
	c.note = fmt.Sprintf("received %v", got) + c.note
	return msgpack.Map{{Key: "missionIds", Value: got}}, ErrNone
}

func cmpErr(cur, next int) int {
	if cur != ErrNone {
		return cur
	}
	return next
}

func truthy(v any) bool {
	b, ok := v.(bool)
	return (ok && b) || (!ok && num(v) != 0)
}

func handleMissionProgressClean(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	id, _ := c.int("missionUniqueId")
	code = s.update(c, func() int {
		remove(u, "MissionProgressUserData", func(r store.Record) bool { return num(r["missionUniqueId"]) == id })
		return ErrNone
	})
	return msgpack.Map{}, code
}
