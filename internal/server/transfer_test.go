package server

import (
	"encoding/hex"
	"strings"
	"testing"

	"barcarolle-rev/internal/apicodec"
	"barcarolle-rev/internal/msgpack"
)

func TestTransferAndOwnerReset(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	a := login(t, ts)
	oid := n(a.fetchData("OwnerInfoFetch", "ownerUniqueId"))
	anon := func() *client { return &client{t: t, base: ts.URL, token: apicodec.DefaultToken} }
	mustCode := func(want string, c *client, ep string, req msgpack.Map) msgpack.Map {
		t.Helper()
		r, code := c.call("POST", ep, req)
		if code != want {
			t.Fatalf("%s %v: code %s, want %s", ep, req, code, want)
		}
		return r
	}

	// Old device: issue a code.
	if st := n(a.fetchData("TransferInfoFetch", "transferState")); st != 0 {
		t.Errorf("state before issue %d", st)
	}
	mustCode("19100", a, "TransferCodeIssue", msgpack.Map{{Key: "password", Value: ""}})
	mustCode("19100", a, "TransferCodeIssue", msgpack.Map{{Key: "password", Value: "abc"}})
	mustCode("19100", a, "TransferCodeIssue", msgpack.Map{{Key: "password", Value: "pass-1234"}})
	mustCode("0", a, "TransferCodeIssue", msgpack.Map{{Key: "password", Value: "first"}})
	first := a.fetchData("TransferInfoFetch", "transferCode").(string)
	mustCode("0", a, "TransferCodeIssue", msgpack.Map{{Key: "password", Value: "pass1234"}})
	tc := a.fetchData("TransferInfoFetch", "transferCode").(string)
	if len(tc) != transferCodeLength || tc == first {
		t.Fatalf("codes %q then %q", first, tc)
	}
	if st := n(a.fetchData("TransferInfoFetch", "transferState")); st != transferStateWaiting {
		t.Errorf("state after issue %d", st)
	}
	creds := func(tcode, pw string) msgpack.Map {
		return msgpack.Map{{Key: "transferCode", Value: tcode}, {Key: "password", Value: pw}}
	}

	// New device: wrong inputs, the old code, then the right one.
	b := anon()
	mustCode("19100", b, "TransferOwnerFetch", creds(tc, "wrong"))
	mustCode("19100", b, "TransferOwnerFetch", creds(first, "first"))
	mustCode("19100", b, "TransferOwnerFetch", creds("NOPE", "pass1234"))
	typed := strings.ToLower(tc[:4] + "-" + tc[4:8] + " " + tc[8:])
	r := mustCode("0", b, "TransferOwnerFetch", creds(typed, "pass1234"))
	if n(get(r, "originOwnerUniqueId")) != oid || n(get(r, "originPlatformType")) != platformGoogleAndroid {
		t.Fatalf("owner fetch %v", r)
	}
	r = mustCode("0", b, "OtherOwnerInfoFetch", msgpack.Map{{Key: "ownerUniqueIds", Value: []any{oid}}})
	if rows, _ := get(r, "datas").([]any); len(rows) != 1 {
		t.Fatalf("OtherOwnerInfoFetch %v", r)
	}
	r = mustCode("0", b, "TransferCodeVerify", append(creds(typed, "pass1234"), msgpack.KV{Key: "oldOwnerUniqueId", Value: nil}))
	data := get(r, "data").(msgpack.Map)
	if n(get(data, "ownerUniqueId")) != oid {
		t.Fatalf("verify %v", data)
	}
	again := get(mustCode("0", anon(), "TransferCodeVerify", creds(tc, "pass1234")), "data").(msgpack.Map)
	if get(again, "cipherToken") != get(data, "cipherToken") {
		t.Error("a repeated verify changed the credentials")
	}
	tok, _ := hex.DecodeString(get(data, "cipherToken").(string))
	b = &client{t: t, base: ts.URL, token: tok, sig: get(data, "userSignatureId").(string), sess: get(data, "loginSessionToken").(string)}
	mustCode("19101", b, "TransferCodeConsume", msgpack.Map{{Key: "transferCode", Value: first}})
	mustCode("0", b, "TransferCodeConsume", msgpack.Map{{Key: "transferCode", Value: tc}})
	if st := n(b.fetchData("TransferInfoFetch", "transferState")); st != transferStateCompleted {
		t.Errorf("state after consume %d", st)
	}
	if got := n(b.fetchData("OwnerInfoFetch", "ownerUniqueId")); got != oid {
		t.Errorf("new device is owner %d", got)
	}
	if _, code := a.call("POST", "OwnerInfoFetch", msgpack.Map{}); code == "0" {
		t.Error("old device still signed in after the transfer")
	}
	// The old device's next start: 19000 makes the client say so and begin a new guest (19001 would leave it
	// retrying for ever). A login the server never knew keeps 19001: the client must not forget that one.
	mustCode("19000", a, "OwnerStartup", msgpack.Map{{Key: "type", Value: 3}})
	mustCode("19001", &client{t: t, base: ts.URL, token: a.token, sig: "00112233445566778899aabbccddeeff"}, "OwnerStartup",
		msgpack.Map{{Key: "type", Value: 3}})
	mustCode("0", b, "OwnerStartup", msgpack.Map{{Key: "type", Value: 3}})
	mustCode("19100", anon(), "TransferOwnerFetch", creds(tc, "pass1234")) // used up

	// Owner reset (title screen account delete) on the new device; its next code is disabled.
	mustCode("0", b, "TransferCodeIssue", msgpack.Map{{Key: "password", Value: "again"}})
	tc2 := b.fetchData("TransferInfoFetch", "transferCode").(string)
	rt := msgpack.Map{{Key: "encodedToken", Value: []byte("base64-guid-token")}}
	mustCode("0", b, "OwnerResetPrepare", rt)
	other := login(t, ts)
	mustCode("49700", other, "OwnerResetPrepare", rt)
	mustCode("49710", anon(), "OwnerResetVerify", msgpack.Map{{Key: "encodedToken", Value: []byte("unknown")}})
	g := get(mustCode("0", anon(), "OwnerResetVerify", rt), "data").(msgpack.Map)
	g2 := get(mustCode("0", anon(), "OwnerResetVerify", rt), "data").(msgpack.Map)
	gid := n(get(g, "ownerUniqueId"))
	if gid == oid || n(get(g2, "ownerUniqueId")) != gid {
		t.Fatalf("reset guests %v / %v", g, g2)
	}
	mustCode("0", anon(), "OwnerResetDone", rt)
	mustCode("0", anon(), "OwnerResetDone", rt) // repeated: harmless
	mustCode("19102", anon(), "TransferOwnerFetch", creds(tc2, "again"))
	srv := ts.Config.Handler.(*Server)
	if u := srv.store.ByOwner(int(oid)); u == nil || u.ResetAt == 0 {
		t.Error("reset account not kept and flagged")
	}

	// The guest made by the reset signs in; birthday once.
	gt, _ := hex.DecodeString(get(g, "cipherToken").(string))
	gc := &client{t: t, base: ts.URL, token: gt, sig: get(g, "userSignatureId").(string), sess: get(g, "loginSessionToken").(string)}
	if got := len(gc.fetchRows("UnitListFetch", "")); got != 2 {
		t.Errorf("reset guest has %d units", got)
	}
	mustCode("0", gc, "BirthdayRegister", msgpack.Map{{Key: "birthday", Value: 20000101}})
	mustCode("27000", gc, "BirthdayRegister", msgpack.Map{{Key: "birthday", Value: 19990101}})
	if got := n(gc.fetchData("OwnerInfoFetch", "birthday")); got != 20000101 {
		t.Errorf("birthday %d", got)
	}
}
