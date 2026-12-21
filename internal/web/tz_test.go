package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLocation(t *testing.T) {
	rome, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		t.Fatal(err)
	}
	for value, want := range map[string]*time.Location{
		"Europe/Rome":           rome,
		"":                      time.Local,
		"Not/AZone":             time.Local,
		"../../etc/passwd":      time.Local,
		strings.Repeat("A", 65): time.Local,
	} {
		r := httptest.NewRequest("GET", "/", nil)
		if value != "" {
			r.AddCookie(&http.Cookie{Name: "floox_tz", Value: value})
		}
		if got := Location(r); got.String() != want.String() || (want == time.Local) != (got == time.Local) {
			t.Errorf("floox_tz=%q: %s, want %s", value, got, want)
		}
	}
}

// The zone script must reach every page, bare ones (sign-in, tablet Store) included.
func TestLayoutSetsZoneCookie(t *testing.T) {
	for _, p := range []*Page{{Bare: true, Data: loginData{Label: "Sign in"}}, {Theme: "eink", Bare: true, Data: loginData{Label: "Sign in"}}} {
		w := httptest.NewRecorder()
		Render(w, 200, "login", p)
		if body := w.Body.String(); w.Code != 200 || !strings.Contains(body, `resolvedOptions().timeZone`) || !strings.Contains(body, `"floox_tz="`) {
			t.Fatalf("layout lacks the zone script: %d %s", w.Code, body)
		}
	}
}
