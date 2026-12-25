package server

// Parties and small owner-record updates. Like the quest endpoints, the client ignores these
// replies and refetches the changed lists.

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

func init() {
	handlers["PartyOrganize"] = handlePartyOrganize
	handlers["PartyNameChange"] = handlePartyNameChange
	handlers["MyPagePartyOrganize"] = handleMyPagePartyOrganize
	handlers["SubTutorialRead"] = handleSubTutorialRead
	handlers["PartyListFetch"] = handlePartyListFetch
}

// PartyConst (0xdeca14): PARTY_COUNT_IN_CATEGORY 10, TOTAL_PARTY_COUNT 60; PartyCategory Free (1) ..
// Dark (6). The party screens list a category's parties (PartyUserDataMap.getSelfDatasInCategory)
// and the arrows step through them, so every account needs 10 per category.
const (
	partyCategoryCount    = 6
	partiesPerCategory    = 10
	defaultPartyNameStart = "パーティ"
)

// ensureParties tops every category up to partiesPerCategory parties. A new party copies the units
// of the category's first party (or units, when the category has none) without equipment or onmyo
// skills. Parties without a name get "パーティN" (N = place in the category): the client shows the
// name as it is (PartyNamePlateView.setPartyName), and no default was found in the client, so the
// name is a guess. Returns the number of parties added.
func ensureParties(u *store.User, units []int) int {
	byCat := map[int][]store.Record{}
	for _, p := range u.Records["PartyUserData"] {
		c := num(p["partyCategory"])
		byCat[c] = append(byCat[c], p)
	}
	added := 0
	for cat := 1; cat <= partyCategoryCount; cat++ {
		list := byCat[cat]
		sort.Slice(list, func(i, j int) bool { return num(list[i]["partyUniqueId"]) < num(list[j]["partyUniqueId"]) })
		tmpl := units
		if len(list) > 0 {
			tmpl = nil
			for i := 1; i <= 6; i++ {
				tmpl = append(tmpl, num(list[0][fmt.Sprintf("unitUniqueId%d", i)]))
			}
		}
		for len(list) < partiesPerCategory {
			p := store.Record{"partyUniqueId": u.NewID("PartyUserData"), "ownerUniqueId": u.OwnerUniqueID,
				"partyCategory": cat, "name": ""}
			setSlots(p, "unitUniqueId", tmpl, 6)
			setSlots(p, "weaponEquipmentUniqueId", nil, 6)
			setSlots(p, "armorEquipmentUniqueId", nil, 6)
			setSlots(p, "onmyoSkillUniqueId", nil, 3)
			u.Add("PartyUserData", p)
			list = append(list, p)
			added++
		}
		for i, p := range list {
			if s, _ := p["name"].(string); s == "" {
				p["name"] = defaultPartyNameStart + strconv.Itoa(i+1)
			}
		}
	}
	return added
}

// PartyListFetch: the generic reply after ensureParties (accounts made before it had one party per
// category).
func handlePartyListFetch(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if code != ErrNone {
		return nil, code
	}
	added := 0
	if code := s.update(c, func() int { added = ensureParties(u, nil); return ErrNone }); code != ErrNone {
		return nil, code
	}
	m, note := s.shapeResponse(c.ep, u)
	c.note = note
	if added > 0 {
		c.note = fmt.Sprintf("%d parties added; %s", added, note)
	}
	return m, ErrNone
}

// ints reads an int array from the request.
func (c *call) ints(key string) []int {
	v, _ := c.req.Get(key)
	arr, _ := v.([]any)
	out := make([]int, len(arr))
	for i, x := range arr {
		out[i] = num(x)
	}
	return out
}

// maxLookupIDs is far more than the client ever asks for at once (a page of a ranking, a few sellers).
const maxLookupIDs = 1000

// lookupIDs is ints for calls without a session that answer with rows per id, cut at maxLookupIDs: a request
// has room for millions of ids, and the reply to those would use up the memory. Repeated ids stay (the
// client sends some: one player selling several materials).
func (c *call) lookupIDs(key string) []int {
	ids := c.ints(key)
	return ids[:min(len(ids), maxLookupIDs)]
}

// setSlots writes ids into fields prefix1..prefixN (missing entries become 0).
func setSlots(r store.Record, prefix string, ids []int, n int) {
	for i := 0; i < n; i++ {
		v := 0
		if i < len(ids) {
			v = ids[i]
		}
		r[prefix+strconv.Itoa(i+1)] = v
	}
}

// PartyOrganize {partyUniqueId, unitUniqueIds, weaponEquipmentUniqueIds, armorEquipmentUniqueIds,
// onmyoSkillUniqueIds}: one entry per slot (0 = empty). Unknown units are rejected; the rest is
// trusted.
func handlePartyOrganize(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	pid, _ := c.int("partyUniqueId")
	units := c.ints("unitUniqueIds")
	return msgpack.Map{}, s.update(c, func() int {
		p := find(u, "PartyUserData", "partyUniqueId", pid)
		if p == nil {
			return ErrPartyNotExists
		}
		for _, uid := range units {
			if uid != 0 && find(u, "UnitUserData", "unitUniqueId", uid) == nil {
				c.note = fmt.Sprintf("unit %d not found", uid)
				return ErrUnitNotExists
			}
		}
		setSlots(p, "unitUniqueId", units, 6)
		setSlots(p, "weaponEquipmentUniqueId", c.ints("weaponEquipmentUniqueIds"), 6)
		setSlots(p, "armorEquipmentUniqueId", c.ints("armorEquipmentUniqueIds"), 6)
		setSlots(p, "onmyoSkillUniqueId", c.ints("onmyoSkillUniqueIds"), 3)
		c.note = fmt.Sprintf("party %d units %v", pid, units)
		return ErrNone
	})
}

// PartyNameChange {partyUniqueId, name}.
func handlePartyNameChange(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	pid, _ := c.int("partyUniqueId")
	return msgpack.Map{}, s.update(c, func() int {
		p := find(u, "PartyUserData", "partyUniqueId", pid)
		if p == nil {
			return ErrPartyNotExists
		}
		p["name"] = c.str("name")
		return ErrNone
	})
}

// MyPagePartyOrganize {unitUniqueIds}: the units shown on the home screen.
func handleMyPagePartyOrganize(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	units := c.ints("unitUniqueIds")
	return msgpack.Map{}, s.update(c, func() int {
		r := u.First("MyPagePartyUserData")
		if r == nil {
			r = store.Record{"myPagePartyUniqueId": u.OwnerUniqueID, "ownerUniqueId": u.OwnerUniqueID}
			u.Add("MyPagePartyUserData", r)
		}
		setSlots(r, "unitUniqueId", units, 6)
		return ErrNone
	})
}

// SubTutorialRead {subTutorialIds}: OwnerRecordUserData.readSubTutorialIdCsv, so a help page
// shows once.
func handleSubTutorialRead(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	ids := c.ints("subTutorialIds")
	return msgpack.Map{}, s.update(c, func() int {
		r := ownerRecord(u)
		old, _ := r["readSubTutorialIdCsv"].(string)
		r["readSubTutorialIdCsv"] = addCsv(old, ids)
		c.note = "read " + r["readSubTutorialIdCsv"].(string)
		return ErrNone
	})
}

// addCsv merges ids into a comma-separated id list (sorted, unique).
func addCsv(csv string, ids []int) string {
	set := map[int]bool{}
	for _, f := range strings.Split(csv, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(f)); err == nil {
			set[n] = true
		}
	}
	for _, id := range ids {
		set[id] = true
	}
	list := make([]int, 0, len(set))
	for id := range set {
		list = append(list, id)
	}
	sort.Ints(list)
	parts := make([]string, len(list))
	for i, id := range list {
		parts[i] = strconv.Itoa(id)
	}
	return strings.Join(parts, ",")
}
