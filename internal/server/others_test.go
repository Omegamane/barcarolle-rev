package server

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"barcarolle-rev/internal/apicodec"
	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

// Another player's rows: their real values, but ids that can't replace the caller's own rows in the client.
func TestOtherPlayersRows(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	other, me := login(t, ts), login(t, ts)
	oid, mid := int(n(other.fetchData("OwnerInfoFetch", "ownerUniqueId"))), int(n(me.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	ou, mu := srv.store.ByOwner(oid), srv.store.ByOwner(mid)
	srv.store.Update(func() error {
		ou.Records["UnitCharacterUserData"][0]["characterRank"] = 33
		for i, u := range []*store.User{ou, mu} {
			u.Add(rankingProgressClass, store.Record{"progressUniqueId": u.NewID(rankingProgressClass), "ownerUniqueId": u.OwnerUniqueID,
				"eventId": 23, "highScore": 7000 + i})
		}
		return nil
	})

	anon := &client{t: t, base: ts.URL, token: apicodec.DefaultToken}
	fetch := func(c *client, ep, idKey string) (own, others map[int]map[string]any) {
		t.Helper()
		r, code := c.call("POST", ep, msgpack.Map{{Key: "eventId", Value: 23}, {Key: "ownerUniqueIds", Value: []any{oid, mid, 999}}})
		if code != "0" {
			t.Fatalf("%s: code %s", ep, code)
		}
		own, others = map[int]map[string]any{}, map[int]map[string]any{}
		hdr := get(r, "header").([]any)
		for _, d := range get(r, "datas").([]any) {
			row := map[string]any{}
			for i, v := range d.([]any) {
				row[hdr[i].(string)] = v
			}
			m := others
			if int(n(row["ownerUniqueId"])) == mid {
				m = own
			}
			m[int(n(row[idKey]))] = row
		}
		return own, others
	}
	for _, tc := range []struct{ ep, cls, id string }{
		{"UnitCharacterOtherListFetch", "UnitCharacterUserData", "characterUniqueId"},
		{"RankingEventOtherProgressFetch", rankingProgressClass, "progressUniqueId"},
	} {
		me.fetchData("OwnerInfoFetch", "ownerUniqueId") // the latest signed-in call
		own, others := fetch(anon, tc.ep, tc.id)
		if len(own) != len(mu.Records[tc.cls]) || len(others) != len(ou.Records[tc.cls]) || len(others) == 0 {
			t.Fatalf("%s: %d own and %d other rows", tc.ep, len(own), len(others))
		}
		for _, r := range mu.Records[tc.cls] {
			if own[num(r[tc.id])] == nil {
				t.Errorf("%s: own row %v changed its id", tc.ep, r[tc.id])
			}
		}
		for id, r := range others {
			if own[id] != nil {
				t.Errorf("%s: id %d is used twice", tc.ep, id)
			}
			if tc.cls == "UnitCharacterUserData" && n(r["characterId"]) == int64(num(ou.Records[tc.cls][0]["characterId"])) && n(r["characterRank"]) != 33 {
				t.Errorf("rank of the other player: %v", r)
			}
		}
		if num(ou.Records[tc.cls][0][tc.id]) != 1 {
			t.Errorf("%s: the stored id changed", tc.ep)
		}
	}
}

// Accounts deleted in the title screen leave the rankings.
func TestRankingsWithoutDeletedAccounts(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	gone, kept := login(t, ts), login(t, ts)
	ids := []int{int(n(gone.fetchData("OwnerInfoFetch", "ownerUniqueId"))), int(n(kept.fetchData("OwnerInfoFetch", "ownerUniqueId")))}
	users := srv.store.Users()
	srv.store.Update(func() error {
		for _, u := range users {
			u.Add("BossQuestPersonalFastTimeUserData", store.Record{"bossQuestId": 4001, "clearSeconds": 9, "recordTime": 1, "partyRecordBinary": emptyGroupBinary})
			u.Add(rankingProgressClass, store.Record{"progressUniqueId": 1, "eventId": 23, "highScore": 7000, rankingInstance: 5})
		}
		return nil
	})
	check := func(want ...int) {
		t.Helper()
		r, code := kept.call("POST", "BossQuestWorldRankingFetch", msgpack.Map{{Key: "bossQuestId", Value: 4001}})
		if code != "0" {
			t.Fatal(code)
		}
		if got := get(r, "datas").([]any); len(got) != len(want) {
			t.Errorf("boss world ranking: %d entries, want %d", len(got), len(want))
		}
		var got []int
		for _, e := range rankingEntries(srv.store.Users(), row{"eventId": 23, "openStartTime": 5}) {
			got = append(got, e.owner)
		}
		if !slices.Equal(got, want) {
			t.Errorf("ranking event: %v, want %v", got, want)
		}
	}
	check(ids...)
	srv.store.ByOwner(ids[0]).ResetAt = 1
	check(ids[1])
}

// A call without a session belongs to the latest player at the same address, not to the latest one of all.
func TestCallerOf(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	from := func(addr string) *call {
		r := httptest.NewRequest(http.MethodPost, "/api/RaidQuestReliefRequestLotteryDraw", nil)
		r.RemoteAddr = addr
		return &call{r: r}
	}
	if u := srv.callerOf(from("127.0.0.1:9")); u != nil {
		t.Errorf("caller before any login: %d", u.OwnerUniqueID)
	}
	a := login(t, ts)
	id := int(n(a.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	phone := &store.User{OwnerUniqueID: 5}
	srv.lastUser.Store(phone)
	srv.lastByIP.Store("192.168.1.20", phone)
	for addr, want := range map[string]int{"127.0.0.1:9": id, "192.168.1.20:9": 5, "192.168.1.21:9": 5} {
		if u := srv.callerOf(from(addr)); u == nil || u.OwnerUniqueID != want {
			t.Errorf("caller at %s: %v, want %d", addr, u, want)
		}
	}
}

// These calls need no login, and a request has room for millions of ids: the reply must not grow with them.
func TestOtherPlayersTooManyIDs(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	me := login(t, ts)
	id := int(n(me.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	u := srv.store.ByOwner(id)
	srv.store.Update(func() error {
		u.Add(raidBossClass, store.Record{"raidQuestBossUniqueId": 77, "ownerUniqueId": id, "raidQuestBossState": raidBossDefeated})
		return nil
	})
	anon := &client{t: t, base: ts.URL, token: apicodec.DefaultToken}
	for _, tc := range []struct {
		ep, key string
		id      int
	}{
		{"UnitCharacterOtherListFetch", "ownerUniqueIds", id},
		{"OtherOwnerInfoFetch", "ownerUniqueIds", id},
		{"TargetRaidQuestBossInfoFetch", "raidQuestBossUniqueIds", 77},
	} {
		rows := func(times int) int {
			ids := make([]any, times)
			for i := range ids {
				ids[i] = tc.id
			}
			r, code := anon.call("POST", tc.ep, msgpack.Map{{Key: tc.key, Value: ids}})
			if code != "0" {
				t.Fatalf("%s: code %s", tc.ep, code)
			}
			return len(get(r, "datas").([]any))
		}
		one := rows(1)
		if one == 0 || rows(5) != 5*one { // the client repeats some ids
			t.Errorf("%s: %d rows for one id, %d for five", tc.ep, one, rows(5))
		}
		if got := rows(5 * maxLookupIDs); got != maxLookupIDs*one {
			t.Errorf("%s: %d rows for %d ids, want %d", tc.ep, got, 5*maxLookupIDs, maxLookupIDs*one)
		}
	}
}
