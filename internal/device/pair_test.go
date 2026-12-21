package device

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/web"
	"github.com/google/uuid"
)

func TestPairingFlow(t *testing.T) {
	s, userID := newTestService(t)
	s.ClusterConfig.PublicURL = "https://floox.test"
	srv := &web.Server{DB: s.DB, Config: config.Config{PublicURL: "https://floox.test"}, Mux: http.NewServeMux()}
	s.Register(srv)
	handler := srv.Sessions(srv.Mux)
	login := func(user *auth.User) (*http.Cookie, string) {
		rec := httptest.NewRecorder()
		if err := srv.CreateSession(t.Context(), rec, user); err != nil {
			t.Fatal(err)
		}
		session := new(web.Session)
		if err := s.DB.NewSelect().Model(session).Where("user_id = ?", user.ID).Scan(t.Context()); err != nil {
			t.Fatal(err)
		}
		return rec.Result().Cookies()[0], session.CSRF
	}
	cookie, csrf := login(&auth.User{ID: userID})
	other, err := auth.AddUser(t.Context(), s.DB, "other@floox.test", "Other", false)
	if err != nil {
		t.Fatal(err)
	}
	otherCookie, _ := login(other)
	do := func(method, target string, form url.Values, cookie *http.Cookie, accept string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Accept", accept)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	contains := func(target string, cookie *http.Cookie, status int, want string) {
		t.Helper()
		if w := do("GET", target, nil, cookie, "text/html"); w.Code != status || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("GET %s: HTTP %d, want %d with %q in %s", target, w.Code, status, want, w.Body)
		}
	}
	const pairURL = "/settings/devices/pair"
	issue := func(form url.Values) (reply struct {
		Code, Server, ShortURL, StatusURL string
		ExpiresAt                         time.Time
	}) {
		t.Helper()
		form.Set("csrf", csrf)
		w := do("POST", pairURL, form, cookie, "application/json")
		if err := json.Unmarshal(w.Body.Bytes(), &reply); w.Code != 200 || err != nil {
			t.Fatalf("issue: HTTP %d %v %s", w.Code, err, w.Body)
		}
		return reply
	}

	if w := do("POST", pairURL, url.Values{"csrf": {csrf}}, nil, ""); w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatalf("signed out: HTTP %d to %q", w.Code, w.Header().Get("Location"))
	}
	if w := do("GET", pairURL+"/status?code=x", nil, nil, ""); w.Code != 303 {
		t.Fatalf("signed out status: HTTP %d", w.Code)
	}
	if w := do("POST", pairURL, url.Values{"csrf": {"wrong"}}, cookie, ""); w.Code != 403 {
		t.Fatalf("wrong CSRF token: HTTP %d", w.Code)
	}
	if w := do("POST", pairURL, url.Values{"csrf": {csrf}}, cookie, "text/html"); w.Code != 303 || !strings.HasPrefix(w.Header().Get("Location"), "/settings/devices?code=") {
		t.Fatalf("form: HTTP %d to %q", w.Code, w.Header().Get("Location"))
	}

	p := issue(url.Values{})
	left := time.Until(p.ExpiresAt)
	if len(p.Code) != 8 || p.Server != "https://floox.test" || p.ShortURL != "https://floox.test/p/"+p.Code ||
		p.StatusURL != pairURL+"/status?code="+p.Code || left < 29*time.Minute || left > 30*time.Minute {
		t.Fatalf("issued %+v", p)
	}
	if again := issue(url.Values{"code": {p.Code}}); again.Code != p.Code {
		t.Fatalf("live code replaced: %s, %s", p.Code, again.Code)
	}
	status := func(code string, cookie *http.Cookie, state string, opened bool) (reply struct {
		State  string
		Opened bool
		Device *struct{ Name, Model string }
	}) {
		t.Helper()
		w := do("GET", pairURL+"/status?code="+code, nil, cookie, "application/json")
		if err := json.Unmarshal(w.Body.Bytes(), &reply); w.Code != 200 || err != nil || reply.State != state || reply.Opened != opened {
			t.Fatalf("status: HTTP %d %v %s, want %s, opened %v", w.Code, err, w.Body, state, opened)
		}
		return reply
	}
	tablet := pairURL + "/tablet?code=" + p.Code

	if d := status(p.Code, cookie, "waiting", false).Device; d != nil {
		t.Fatalf("device before enrollment: %+v", d)
	}
	status(p.Code, otherCookie, "expired", false)
	contains("/settings/devices?code="+p.Code, cookie, 200, "Choose how to set up the tablet.")
	contains(tablet, cookie, 200, "floox.test/p/<wbr><span>"+p.Code+"</span>")
	contains(tablet, otherCookie, 200, "This pairing code has expired.")

	contains("/p/22222222", nil, 404, "Use a new code.")
	contains("/p/"+strings.ToLower(p.Code), nil, 200, `href="flooxcompanion://pair?code=`+p.Code+`&amp;server=https%3A%2F%2Ffloox.test"`)
	status(p.Code, cookie, "waiting", true)
	contains(tablet, cookie, 200, "Waiting for Floox Companion")

	profile := enrollCode(t, s, p.Code)
	if d := status(p.Code, cookie, "enrolled", true).Device; d == nil || d.Name == "" || d.Model == "" {
		t.Fatalf("enrolled device: %+v", d)
	}
	contains(tablet, cookie, 200, "Signing in")
	contains("/p/"+p.Code, nil, 404, "Use a new code.")

	signinTest(t, s, profile, "synthetic-mac")
	status(p.Code, cookie, "connected", true)
	contains(tablet, cookie, 200, " is paired.")
	if w := do("GET", "/settings/devices?code="+p.Code, nil, cookie, ""); w.Header().Get("Location") != tablet {
		t.Fatalf("used code on the choice page: HTTP %d to %q", w.Code, w.Header().Get("Location"))
	}
	if fresh := issue(url.Values{"code": {p.Code}}); fresh.Code == p.Code {
		t.Fatal("used code issued again")
	}

	// A used code outlives its half hour; an unused one does not.
	unused := issue(url.Values{}).Code
	if _, err := s.DB.NewUpdate().Model((*EnrollmentCode)(nil)).Set("expires_at = 1").Where("1 = 1").Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	status(p.Code, cookie, "connected", true)
	status(unused, cookie, "expired", false)
	contains("/p/"+unused, nil, 404, "Use a new code.")
	contains("/settings/devices?code="+unused, cookie, 200, "This pairing code has expired.")

	// Unpairing ends the code too.
	if _, err := s.DB.NewDelete().Model((*Device)(nil)).Where("user_id = ?", userID).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	status(p.Code, cookie, "expired", true)
}

// enrollCode redeems code as Floox Companion does.
func enrollCode(t *testing.T, s *Service, code string) map[string]any {
	t.Helper()
	w := request(t, s, "POST", "/api/v1/boox/enroll", map[string]any{
		"code": code, "installationId": uuid.NewString(), "nativeDeviceId": "synthetic", "model": "NoteAir2P",
	}, nil)
	var profile map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &profile); w.Code != 200 || err != nil {
		t.Fatalf("enroll: HTTP %d %v %s", w.Code, err, w.Body)
	}
	return profile
}
