package server

import (
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

func init() {
	for _, ep := range []string{"MenuSituationSaveInfoUpdate", "SortSettingsSaveInfoUpdate", "GachaSituationSaveInfoUpdate",
		"MissionSituationSaveInfoUpdate", "RaidEventPremiumTemporarySaveInfoUpdate"} {
		handlers[ep] = handleSaveInfoUpdate
	}
	handlers["EquipmentListFetch"] = handleEquipmentListFetch
	handlers["InformationVisualSkipTargetsUpdate"] = handleInformationVisualSkipTargetsUpdate
	handlers["SettingsChange"] = handleSettingsChange
}

// SettingsChange: every argument is Nullable, and the client sends only the ones that changed
// (seen: {battleSpeed: 3, autoBattleEnabled: false}). Each known key present is stored in
// SettingsUserData, which SettingsFetch returns.
func handleSettingsChange(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	return msgpack.Map{}, s.update(c, func() int {
		r := u.First("SettingsUserData")
		if r == nil {
			r = s.schemas.singleton("SettingsUserData", u)
			u.Add("SettingsUserData", r)
		}
		var changed []string
		for _, f := range s.schemas["SettingsUserData"] {
			if f.Name == "settingsUniqueId" || f.Name == "ownerUniqueId" {
				continue
			}
			if v, ok := c.req.Get(f.Name); ok && v != nil {
				r[f.Name] = v
				changed = append(changed, f.Name)
			}
		}
		c.note = "changed " + strings.Join(changed, ", ")
		return ErrNone
	})
}

// XxxSaveInfoUpdate {encodedBinary}: the client's opaque UI state, kept in the singleton
// XxxSaveUserData record that XxxSaveInfoFetch returns (generic reply, field "data").
func handleSaveInfoUpdate(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	class := strings.TrimSuffix(c.ep, "InfoUpdate") + "UserData"
	fs := s.schemas[class]
	if len(fs) == 0 {
		c.note = "no schema " + class
		return msgpack.Map{}, ErrNone
	}
	v, _ := c.req.Get("encodedBinary")
	b, _ := v.([]byte)
	if str, ok := v.(string); ok {
		b = []byte(str)
	}
	return msgpack.Map{}, s.update(c, func() int {
		r := u.First(class)
		if r == nil {
			r = s.schemas.singleton(class, u)
			u.Add(class, r)
		}
		r["encodedBinary"] = hex.EncodeToString(b) // bin fields are stored as hex
		c.note = fmt.Sprintf("%s: %d bytes", class, len(b))
		return ErrNone
	})
}

// EquipmentListFetch: {header, weaponDatas, armorDatas, enchantHeader, enchantDatas}. One header
// for both lists; equipment is split by Equipment.equipmentKind (1 weapon, 2 armor).
func handleEquipmentListFetch(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	const cls, ench = "EquipmentUserData", "EquipmentForgingEnchantUserData"
	weapons, armors, enchants := []any{}, []any{}, []any{}
	for _, r := range u.Records[cls] {
		kind := 0
		if e := s.byID("Equipment", num(r["equipmentId"])); e != nil {
			kind = num(e["equipmentKind"])
		}
		switch kind {
		case equipmentKindWeapon:
			weapons = append(weapons, s.schemas.Row(cls, r))
		case equipmentKindArmor:
			armors = append(armors, s.schemas.Row(cls, r))
		}
	}
	for _, r := range u.Records[ench] {
		enchants = append(enchants, s.schemas.Row(ench, r))
	}
	return msgpack.Map{
		{Key: "header", Value: s.schemas.Header(cls)}, {Key: "weaponDatas", Value: weapons},
		{Key: "armorDatas", Value: armors},
		{Key: "enchantHeader", Value: s.schemas.Header(ench)}, {Key: "enchantDatas", Value: enchants},
	}, ErrNone
}

// Information visuals (the announcement banners shown when the home screen opens). The client hides
// the ids in OwnerRecordUserData.todaySkipInformationVisualIdCsv
// (InformationVisualMasterDataMap.getTodayShowDatas) and only sends InformationVisualSkipTargetsUpdate
// {todayVisualIdCsv} when the player taps 今日は表示しない. To show them once a day without that tap,
// each login decides: the first login of the 05:00 game day clears the list (they show), later
// logins that day put every visual in it (they stay hidden). informationVisualDay is server-only.
func (s *Server) dailyInformationVisuals(u *store.User, now time.Time) {
	r := ownerRecord(u)
	if r == nil {
		return
	}
	day, _, _ := gameDay(now)
	if int64(toFloat(r["informationVisualDay"])) != day.Unix() {
		r["informationVisualDay"] = float64(day.Unix())
		r["todaySkipInformationVisualIdCsv"] = ""
		return
	}
	ids := make([]string, 0, len(s.rows("InformationVisual")))
	for _, v := range s.rows("InformationVisual") {
		ids = append(ids, strconv.Itoa(num(v["informationVisualId"])))
	}
	r["todaySkipInformationVisualIdCsv"] = strings.Join(ids, ",")
}

// InformationVisualSkipTargetsUpdate {todayVisualIdCsv}: the 今日は表示しない tap; saved until the next
// day's first login. The refreshed OwnerRecordInfoFetch serves it.
func handleInformationVisualSkipTargetsUpdate(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	csv := c.str("todayVisualIdCsv")
	return msgpack.Map{}, s.update(c, func() int {
		if r := ownerRecord(u); r != nil {
			r["todaySkipInformationVisualIdCsv"] = csv
		}
		return ErrNone
	})
}
