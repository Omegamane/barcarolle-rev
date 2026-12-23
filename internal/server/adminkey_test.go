package server

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAdminKey(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	h := adminGuard(adminKeyGuard("0123456789abcdef0123456789abcdef", "", ok))
	do := func(url, cookie string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", url, nil)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: adminCookie, Value: cookie})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	base := "http://127.0.0.1:8081/admin/"
	if w := do(base, ""); w.Code != http.StatusForbidden {
		t.Errorf("no key: %d", w.Code)
	}
	if w := do(base+"api/players", "wrong"); w.Code != http.StatusForbidden {
		t.Errorf("wrong cookie: %d", w.Code)
	}
	if w := do(base+"?key=wrong", ""); w.Code != http.StatusForbidden {
		t.Errorf("wrong key: %d", w.Code)
	}
	w := do(base+"?key=0123456789abcdef0123456789abcdef&tab=1", "")
	if w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "key") ||
		!strings.Contains(w.Header().Get("Location"), "tab=1") {
		t.Errorf("right key: %d, Location %q (want a redirect without the key)", w.Code, w.Header().Get("Location"))
	}
	c := w.Result().Cookies()
	if len(c) != 1 || c[0].Value != "0123456789abcdef0123456789abcdef" || !c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie: %+v", c)
	}
	if w := do(base+"api/players", c[0].Value); w.Code != http.StatusOK {
		t.Errorf("with the cookie: %d", w.Code)
	}
	r := httptest.NewRequest("GET", "http://evil.example:8081/admin/", nil) // DNS rebinding: still refused
	r.AddCookie(c[0])
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, r)
	if rw.Code != http.StatusForbidden {
		t.Errorf("non-loopback host: %d", rw.Code)
	}
	if w := httptest.NewRecorder(); true {
		adminGuard(adminKeyGuard("", "", ok)).ServeHTTP(w, httptest.NewRequest("GET", base, nil))
		if w.Code != http.StatusOK {
			t.Errorf("no key configured (desktop): %d", w.Code)
		}
	}
}

func TestAdminLink(t *testing.T) {
	const key, code = "0123456789abcdef0123456789abcdef", "abcd-ef01-jkmn-pqrs-tvwx"
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	h := adminGuard(adminKeyGuard(key, AdminLinkHash(code), ok))
	age := time.Second
	do := func(h http.Handler, method, url, code string) int {
		r := httptest.NewRequest(method, url, nil)
		if code != "" {
			r.Header.Set(adminCodeHeader, code)
			r.Header.Set(adminSentHeader, fmt.Sprint(time.Now().Add(-age).UnixMilli()))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if len(w.Result().Cookies()) != 0 {
			t.Errorf("%s %s: the link got a cookie", method, url)
		}
		return w.Code
	}
	const page, api = "http://127.0.0.1:8081/admin/", "http://127.0.0.1:8081/admin/api/players"
	for _, c := range []struct {
		method, url, code string
		want              int
	}{
		{"GET", page, "", 200}, // the page alone, without data
		{"POST", page, "", 403},
		{"GET", api, "", 403},
		{"GET", api, code, 200},
		{"POST", api, code, 200},
		{"GET", api, "ABCDEFOIJKMNPQRSTVWX", 200}, // typed by hand
		{"GET", api, "abcd-ef01-jkmn-pqrs-tvw0", 403},
		{"GET", api, AdminLinkHash(code), 403}, // what the app holds isn't enough
		{"GET", api + "?key=" + code, "", 403},
		{"GET", "http://evil.example:8081/admin/", code, 403},
	} {
		if got := do(h, c.method, c.url, c.code); got != c.want {
			t.Errorf("%s %s with %q: %d, want %d", c.method, c.url, c.code, got, c.want)
		}
	}
	for _, age = range []time.Duration{adminMaxAge + time.Second, -time.Hour} { // the game slept meanwhile
		if a, b := do(h, "POST", api, code), do(h, "GET", api, code); a != 408 || b != 200 {
			t.Errorf("sent %v ago: POST %d, GET %d", age, a, b)
		}
	}
	for _, bad := range []string{"", "abc", strings.Repeat("z", 64)} { // an app without a link, or a damaged one
		h := adminKeyGuard(key, bad, ok)
		if a, b := do(h, "GET", page, ""), do(h, "GET", api, code); a != 403 || b != 403 {
			t.Errorf("hash %q: page %d, api %d", bad, a, b)
		}
	}
}

// slowBody is a request body whose end arrives after d.
type slowBody struct {
	io.Reader
	d time.Duration
}

func (b *slowBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		time.Sleep(b.d)
	}
	return n, err
}

// TestAdminLinkChanges gives stones through the link: once in time, once too late, and once with a body that
// arrives too late.
func TestAdminLinkChanges(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	srv := ts.Config.Handler.(*Server)
	c := login(t, ts)
	oid := int(n(c.fetchData("OwnerInfoFetch", "ownerUniqueId")))
	const code = "abcd-ef01-jkmn-pqrs-tvwx"
	srv.cfg.AdminKey, srv.cfg.AdminLinkHash = strings.Repeat("ab", 16), AdminLinkHash(code)
	h := srv.AdminHandler()
	give := func(code string, age, slow time.Duration) int {
		body := fmt.Sprintf(`{"owner":%d,"kind":%d,"id":0,"amount":500}`, oid, rewardFreePaymentStone)
		r := httptest.NewRequest("POST", "http://127.0.0.1:8081/admin/api/grant", &slowBody{strings.NewReader(body), slow})
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(adminCodeHeader, code)
		r.Header.Set(adminSentHeader, fmt.Sprint(time.Now().Add(-age).UnixMilli()))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	stones := func() int64 { return int64(n(c.fetchData("OwnerInfoFetch", "freePaymentStoneCount"))) }
	start := stones()
	for _, s := range []struct {
		name      string
		code      string
		age, slow time.Duration
		want      int
		stones    int64
	}{
		{"in time", code, 0, 0, 200, 500},
		{"too late", code, adminMaxAge + time.Second, 0, 408, 500},
		{"body too late", code, adminMaxAge - 300*time.Millisecond, 600 * time.Millisecond, 408, 500},
		{"wrong code", "aaaa-bbbb-cccc-dddd-eeee", 0, 0, 403, 500},
	} {
		if got := give(s.code, s.age, s.slow); got != s.want {
			t.Errorf("%s: %d, want %d", s.name, got, s.want)
		}
		if got := stones() - start; got != s.stones {
			t.Errorf("%s: %d stones given, want %d", s.name, got, s.stones)
		}
	}
}
