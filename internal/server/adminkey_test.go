package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminKey(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	h := adminGuard(adminKeyGuard("0123456789abcdef0123456789abcdef", ok))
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
		adminGuard(adminKeyGuard("", ok)).ServeHTTP(w, httptest.NewRequest("GET", base, nil))
		if w.Code != http.StatusOK {
			t.Errorf("no key configured (desktop): %d", w.Code)
		}
	}
}
