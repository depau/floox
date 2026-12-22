package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"
	"html"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/dexidp/dex/api/v2"
)

func testServer(t *testing.T, admin bool) (*Server, *http.Cookie, string) {
	t.Helper()
	database := dbtest.Open(t)
	u, err := auth.AddUser(context.Background(), database, "alice@example.test", "Alice", admin)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	s := &Server{DB: database, Config: config.Config{PublicURL: "https://floox.example", DataDir: dir}, Blobs: blob.NewLocal(dir), Mux: http.NewServeMux()}
	s.Register(RailItem{Key: "settings", Label: "Settings", URL: "/settings"})
	prefix, _, err := Static()
	if err != nil {
		t.Fatal(err)
	}
	s.Static = prefix
	s.handler = Gzip(s.Sessions(s.Mux))
	recorder := httptest.NewRecorder()
	if err = s.CreateSession(context.Background(), recorder, u); err != nil {
		t.Fatal(err)
	}
	cookie := recorder.Result().Cookies()[0]
	var session Session
	if err = database.NewSelect().Model(&session).Where("user_id = ?", u.ID).Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cookie.Value == session.IDHash || TokenHash(cookie.Value) != session.IDHash || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.MaxAge != 30*24*3600 {
		t.Fatal("unsafe session")
	}
	return s, cookie, session.CSRF
}
func request(s *Server, method, target string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r := httptest.NewRequest(method, target, body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}
func TestSessionsCSRFAndLogout(t *testing.T) {
	s, cookie, csrf := testServer(t, false)
	s.Mux.Handle("POST /submit", s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if UserFrom(r.Context()).Email != "alice@example.test" {
			t.Error("wrong user")
		}
		w.WriteHeader(204)
	})))
	s.Mux.Handle("POST /logout", s.Require(http.HandlerFunc(s.logout)))
	s.Mux.Handle("GET /admin", s.Admin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })))
	for _, tc := range []struct {
		token  string
		status int
	}{{"", 403}, {"wrong", 403}, {csrf, 204}} {
		w := request(s, "POST", "/submit", url.Values{"csrf": {tc.token}}, cookie)
		if w.Code != tc.status {
			t.Fatalf("CSRF got %d want %d", w.Code, tc.status)
		}
	}
	if w := request(s, "GET", "/admin", nil, cookie); w.Code != 403 {
		t.Fatalf("non-admin allowed: %d", w.Code)
	}
	if w := request(s, "POST", "/submit", url.Values{"csrf": {csrf}}, nil); w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatal("anonymous accepted")
	}
	// Query parameters must never substitute for the POST body CSRF field.
	if w := request(s, "POST", "/submit?csrf="+csrf, url.Values{}, cookie); w.Code != 403 {
		t.Fatal("query-only CSRF accepted")
	}
	w := request(s, "POST", "/logout", url.Values{"csrf": {csrf}}, cookie)
	if w.Code != 303 || w.Result().Cookies()[0].MaxAge != -1 {
		t.Fatal("logout failed")
	}
	if w = request(s, "POST", "/submit", url.Values{"csrf": {csrf}}, cookie); w.Code != 303 {
		t.Fatal("revoked session accepted")
	}
}
func TestMultipartCSRF(t *testing.T) {
	s, cookie, csrf := testServer(t, false)
	s.Mux.Handle("POST /upload", s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		defer file.Close()
		data, err := io.ReadAll(file)
		if err != nil || string(data) != "synthetic book" {
			t.Errorf("upload corrupted: %q %v", data, err)
		}
		w.WriteHeader(204)
	})))
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("csrf", csrf); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("file", "book.epub")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(part, "synthetic book"); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/upload", &body)
	r.Header.Set("Content-Type", writer.FormDataContentType())
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 204 {
		t.Fatalf("multipart upload HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestHTTPCookie(t *testing.T) {
	s, _, _ := testServer(t, false)
	s.Config.PublicURL = "http://floox.example"
	user := new(auth.User)
	if err := s.DB.NewSelect().Model(user).Limit(1).Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if err := s.CreateSession(context.Background(), w, user); err != nil {
		t.Fatal(err)
	}
	cookie := w.Result().Cookies()[0]
	if cookie.Secure || !cookie.HttpOnly {
		t.Fatal("incorrect HTTP session cookie attributes")
	}
}

func TestExpiredSession(t *testing.T) {
	s, cookie, csrf := testServer(t, false)
	_, err := s.DB.NewUpdate().Model((*Session)(nil)).Set("expires_at = ?", time.Now().Add(-time.Minute).UnixMilli()).Where("id_hash = ?", TokenHash(cookie.Value)).Exec(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.Mux.Handle("POST /submit", s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("expired session accepted") })))
	if w := request(s, "POST", "/submit", url.Values{"csrf": {csrf}}, cookie); w.Code != 303 {
		t.Fatal("expired session not redirected")
	}
}
func TestAppearance(t *testing.T) {
	s, cookie, csrf := testServer(t, false)
	s.Mux.Handle("GET /settings/account", s.Require(http.HandlerFunc(s.account)))
	s.Mux.Handle("POST /settings/account/appearance", s.Require(http.HandlerFunc(s.saveAppearance)))
	for _, tc := range []struct{ value, class string }{{"dark", "theme-dark"}, {"light", "theme-light"}, {"", "theme-system"}} {
		if w := request(s, "POST", "/settings/account/appearance", url.Values{"csrf": {csrf}, "appearance": {tc.value}}, cookie); w.Code != 303 {
			t.Fatalf("%q: %d %s", tc.value, w.Code, w.Body.String())
		}
		if w := request(s, "GET", "/settings/account", nil, cookie); !strings.Contains(w.Body.String(), `<html lang="en" class="`+tc.class+`">`) {
			t.Fatalf("%q: no %s in %s", tc.value, tc.class, w.Body.String())
		}
	}
	if w := request(s, "POST", "/settings/account/appearance", url.Values{"csrf": {csrf}, "appearance": {"sepia"}}, cookie); w.Code != 400 {
		t.Fatalf("unknown appearance: %d", w.Code)
	}
}
func TestUsersAndAccount(t *testing.T) {
	s, cookie, csrf := testServer(t, true)
	s.Mux.Handle("GET /settings/users", s.Admin(http.HandlerFunc(s.users)))
	s.Mux.Handle("POST /settings/users", s.Admin(http.HandlerFunc(s.saveUser)))
	s.Mux.Handle("GET /settings/account", s.Require(http.HandlerFunc(s.account)))
	s.Mux.Handle("POST /settings/account", s.Require(http.HandlerFunc(s.saveAccount)))
	for _, path := range []string{"/settings/users", "/settings/users?new=1", "/settings/account"} {
		w := request(s, "GET", path, nil, cookie)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	create := url.Values{"csrf": {csrf}, "email": {"bob@example.test"}, "action": {"save"}, "admin": {"on"}}
	if w := request(s, "POST", "/settings/users", create, cookie); w.Code != 303 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	bob := new(auth.User)
	if err := s.DB.NewSelect().Model(bob).Where("email = ?", "bob@example.test").Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !bob.IsAdmin {
		t.Fatal("admin checkbox ignored")
	}
	if w := request(s, "GET", "/settings/users?edit="+bob.ID, nil, cookie); w.Code != 200 {
		t.Fatal("edit panel failed")
	}
	bob, err := auth.MatchIdentity(context.Background(), s.DB, "old-issuer", "old-subject", bob.Email, bob.Name, true, false, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	oldSession := httptest.NewRecorder()
	if err := s.CreateSession(context.Background(), oldSession, bob); err != nil {
		t.Fatal(err)
	}
	s.Config.OIDCAdminClaim = "groups"
	update := url.Values{"csrf": {csrf}, "id": {bob.ID}, "email": {"bob.updated@example.test"}, "action": {"save"}}
	if w := request(s, "POST", "/settings/users", update, cookie); w.Code != 303 {
		t.Fatal("external email edit failed")
	}
	if err := s.DB.NewSelect().Model(bob).WherePK().Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !bob.IsAdmin {
		t.Fatal("managed admin changed")
	}
	if bob.OIDCIssuer != "" || bob.OIDCSubject != "" {
		t.Fatal("email edit retained old identity")
	}
	var sessionCount int
	if err := s.DB.QueryRowContext(context.Background(), "SELECT count(*) FROM sessions WHERE user_id = ?", bob.ID).Scan(&sessionCount); err != nil || sessionCount != 0 {
		t.Fatalf("old identity sessions remain: %d %v", sessionCount, err)
	}
	w := request(s, "GET", "/settings/users?edit="+bob.ID, nil, cookie)
	if !strings.Contains(w.Body.String(), "Admins are set by your identity provider.") || strings.Contains(w.Body.String(), `name="admin"`) {
		t.Fatal("managed admin control editable")
	}
	if w = request(s, "POST", "/settings/account", url.Values{"csrf": {csrf}, "name": {"Spoofed"}}, cookie); w.Code != 403 {
		t.Fatal("external account changed")
	}
	if w = request(s, "POST", "/settings/users", url.Values{"csrf": {csrf}, "id": {bob.ID}, "action": {"delete"}}, cookie); w.Code != 303 {
		t.Fatal("delete failed")
	}
	var count int
	if err := s.DB.QueryRowContext(context.Background(), "SELECT count(*) FROM users WHERE id = ?", bob.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("deleted user count %d %v", count, err)
	}
}
func TestUsersDexEmailChange(t *testing.T) {
	s, cookie, csrf := testServer(t, true)
	fixture := newDexFixture(t)
	s.Dex = fixture.dex
	s.Mux.Handle("GET /settings/users", s.Admin(http.HandlerFunc(s.users)))
	s.Mux.Handle("POST /settings/users", s.Admin(http.HandlerFunc(s.saveUser)))
	ctx := context.Background()
	bob, err := auth.AddUser(ctx, s.DB, "bob@example.test", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	bob.OIDCIssuer, bob.OIDCSubject = "dex-issuer", bob.ID
	if _, err = s.DB.NewUpdate().Model(bob).Column("oidc_issuer", "oidc_subject").WherePK().Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.Dex.CreatePassword(ctx, bob, "synthetic-password"); err != nil {
		t.Fatal(err)
	}
	// An email change without a password is rejected and changes nothing.
	change := url.Values{"csrf": {csrf}, "id": {bob.ID}, "email": {"bob.new@example.test"}, "name": {"Bob"}, "action": {"save"}}
	if w := request(s, "POST", "/settings/users", change, cookie); w.Code != 400 || !strings.Contains(w.Body.String(), "Set a new password to change the email.") {
		t.Fatalf("passwordless email change: %d %s", w.Code, w.Body.String())
	}
	if err = s.DB.NewSelect().Model(bob).WherePK().Scan(ctx); err != nil || bob.Email != "bob@example.test" {
		t.Fatalf("db changed without password: %v %s", err, bob.Email)
	}
	if fixture.account("bob.new@example.test") != nil || fixture.account("bob@example.test") == nil {
		t.Fatal("dex changed without password")
	}
	// With a password, dex gets the new email under the same user id, the old
	// entry is gone, and the DB keeps the OIDC subject.
	change.Set("password", "replacement-password")
	if w := request(s, "POST", "/settings/users", change, cookie); w.Code != 303 {
		t.Fatalf("email change: %d %s", w.Code, w.Body.String())
	}
	if err = s.DB.NewSelect().Model(bob).WherePK().Scan(ctx); err != nil {
		t.Fatal(err)
	}
	if bob.Email != "bob.new@example.test" {
		t.Fatalf("db email not updated: %s", bob.Email)
	}
	if bob.OIDCIssuer != "dex-issuer" || bob.OIDCSubject != bob.ID {
		t.Fatalf("subject not preserved: %s %s", bob.OIDCIssuer, bob.OIDCSubject)
	}
	if p := fixture.account("bob.new@example.test"); p == nil || p.UserId != bob.ID {
		t.Fatal("dex has no account for the new email under the same user id")
	}
	if fixture.account("bob@example.test") != nil {
		t.Fatal("old dex account still present")
	}
	if err = s.Dex.VerifyPassword(ctx, "bob.new@example.test", "replacement-password"); err != nil {
		t.Fatal("new dex password rejected")
	}
	var sessions int
	if err = s.DB.QueryRowContext(ctx, "SELECT count(*) FROM sessions WHERE user_id = ?", bob.ID).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("sessions not revoked: %d %v", sessions, err)
	}
}

func TestAccountShares(t *testing.T) {
	s, cookie, _ := testServer(t, false)
	s.Mux.Handle("GET /settings/account", s.Require(http.HandlerFunc(s.account)))
	var shares []Share
	s.Shares = func(context.Context, string, *time.Location) ([]Share, error) { return shares, nil }
	if w := request(s, "GET", "/settings/account", nil, cookie); w.Code != 200 || strings.Contains(w.Body.String(), "Shared files") {
		t.Fatalf("no shares: %d", w.Code)
	}
	shares = []Share{{ID: "link-id", Name: "plan.pdf", Expires: "3 Jan, 10:00"}}
	body := request(s, "GET", "/settings/account", nil, cookie).Body.String()
	for _, want := range []string{"plan.pdf", "Expires 3 Jan, 10:00", `value="link-id"`, `data-confirm="Stop sharing plan.pdf?`} {
		if !strings.Contains(body, want) {
			t.Errorf("account page lacks %q", want)
		}
	}
}

func TestAccountDelete(t *testing.T) {
	s, cookie, csrf := testServer(t, true)
	fixture := newDexFixture(t)
	s.Dex = fixture.dex
	s.Mux.Handle("GET /settings/account", s.Require(http.HandlerFunc(s.account)))
	s.Mux.Handle("POST /settings/account/delete", s.Require(http.HandlerFunc(s.deleteAccount)))
	s.Mux.Handle("POST /settings/users", s.Admin(http.HandlerFunc(s.saveUser)))
	ctx := context.Background()
	alice := new(auth.User)
	if err := s.DB.NewSelect().Model(alice).Where("email = 'alice@example.test'").Scan(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Dex.CreatePassword(ctx, alice, "synthetic-password"); err != nil {
		t.Fatal(err)
	}
	const lastAdmin = "You are the only admin. Make someone else an admin first."
	if w := request(s, "GET", "/settings/account", nil, cookie); !strings.Contains(w.Body.String(), lastAdmin) {
		t.Fatal("last admin offered deletion")
	}
	del := url.Values{"csrf": {csrf}, "email": {"alice@example.test"}, "current_password": {"synthetic-password"}}
	if w := request(s, "POST", "/settings/account/delete", del, cookie); w.Code != 400 || !strings.Contains(w.Body.String(), lastAdmin) {
		t.Fatalf("last admin deleted: %d", w.Code)
	}
	demote := url.Values{"csrf": {csrf}, "id": {alice.ID}, "email": {alice.Email}, "name": {alice.Name}, "action": {"save"}}
	if w := request(s, "POST", "/settings/users", demote, cookie); w.Code != 400 || !strings.Contains(w.Body.String(), "Keep at least one admin.") {
		t.Fatalf("last admin demoted: %d", w.Code)
	}
	if _, err := auth.AddUser(ctx, s.DB, "bob@example.test", "Bob", true); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []url.Values{
		{"csrf": {csrf}, "email": {"bob@example.test"}, "current_password": {"synthetic-password"}},
		{"csrf": {csrf}, "email": {"alice@example.test"}, "current_password": {"wrong-password"}},
	} {
		if w := request(s, "POST", "/settings/account/delete", bad, cookie); w.Code != 400 {
			t.Fatalf("unconfirmed delete: %d", w.Code)
		}
	}
	if fixture.account("alice@example.test") == nil {
		t.Fatal("refused delete touched dex")
	}
	w := request(s, "POST", "/settings/account/delete", del, cookie)
	if w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatalf("delete: %d %s", w.Code, w.Header().Get("Location"))
	}
	if c := w.Result().Cookies(); len(c) != 1 || c[0].Name != "floox_session" || c[0].MaxAge >= 0 {
		t.Fatalf("session cookie not cleared: %v", c)
	}
	var users, sessions int
	if err := s.DB.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM users WHERE id = ?), (SELECT count(*) FROM sessions WHERE user_id = ?)", alice.ID, alice.ID).Scan(&users, &sessions); err != nil || users+sessions != 0 {
		t.Fatalf("account left: %d users, %d sessions, %v", users, sessions, err)
	}
	if fixture.account("alice@example.test") != nil {
		t.Fatal("dex password left")
	}
	if w = request(s, "GET", "/settings/account", nil, cookie); w.Code != 303 {
		t.Fatalf("old session still valid: %d", w.Code)
	}
}

// dexWebFixture is a dex gRPC fake over a real connection; account exposes the
// stored password entry for an email.
type dexWebFixture struct {
	api.UnimplementedDexServer
	dex       *auth.Dex
	mu        sync.Mutex
	passwords map[string]*api.Password
}

func (s *dexWebFixture) CreatePassword(_ context.Context, r *api.CreatePasswordReq) (*api.CreatePasswordResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.passwords[r.Password.Email]; ok {
		return &api.CreatePasswordResp{AlreadyExists: true}, nil
	}
	s.passwords[r.Password.Email] = r.Password
	return &api.CreatePasswordResp{}, nil
}
func (s *dexWebFixture) DeletePassword(_ context.Context, r *api.DeletePasswordReq) (*api.DeletePasswordResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.passwords, r.Email)
	return &api.DeletePasswordResp{}, nil
}
func (s *dexWebFixture) UpdatePassword(_ context.Context, r *api.UpdatePasswordReq) (*api.UpdatePasswordResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.passwords[r.Email]
	if !ok {
		return &api.UpdatePasswordResp{NotFound: true}, nil
	}
	if r.NewHash != nil {
		p.Hash = r.NewHash
	}
	if r.NewUsername != "" {
		p.Username = r.NewUsername
	}
	return &api.UpdatePasswordResp{}, nil
}
func (s *dexWebFixture) VerifyPassword(_ context.Context, r *api.VerifyPasswordReq) (*api.VerifyPasswordResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.passwords[r.Email]
	if !ok {
		return &api.VerifyPasswordResp{NotFound: true}, nil
	}
	return &api.VerifyPasswordResp{Verified: bcrypt.CompareHashAndPassword(p.Hash, []byte(r.Password)) == nil}, nil
}

func (s *dexWebFixture) account(email string) *api.Password {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.passwords[email]
}

// newDexFixture starts a dex gRPC fake over a real connection.
func newDexFixture(t *testing.T) *dexWebFixture {
	t.Helper()
	f := &dexWebFixture{passwords: map[string]*api.Password{}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	api.RegisterDexServer(server, f)
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	f.dex, err = auth.NewDex(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.dex.Close() })
	return f
}
func TestSettingsNavigation(t *testing.T) {
	pages := []struct {
		template, url, label string
		admin                bool
	}{
		{"devices", "/settings/devices", "Devices", false}, {"sources", "/settings/sources", "Library sources", false},
		{"templates", "/settings/templates", "Templates", false}, {"screensavers", "/settings/screensavers", "Screensavers", false},
		{"dictionary", "/settings/dictionary", "Dictionary & translation", false},
		{"catalogues", "/settings/catalogues", "Store catalogues", true}, {"users", "/settings/users", "Users", true},
		{"account", "/settings/account", "Account", false},
	}
	nav := regexp.MustCompile(`<nav class="tabs" aria-label="Settings">(.*?)</nav>`)
	link := regexp.MustCompile(`<a class="chip" href="([^"]+)"( aria-current="page")?>`)
	for _, admin := range []bool{false, true} {
		s, cookie, _ := testServer(t, admin)
		// Registered out of order: the navigation follows Order, not registration.
		for i := len(pages) - 1; i >= 0; i-- {
			s.RegisterSetting(Setting{Label: pages[i].label, URL: pages[i].url, Admin: pages[i].admin, Order: i})
		}
		var want []string
		for _, page := range pages {
			if admin || !page.admin {
				want = append(want, page.url)
			}
		}
		for _, page := range pages {
			if page.admin && !admin {
				continue
			}
			r := httptest.NewRequest("GET", page.url, nil)
			r.AddCookie(cookie)
			var p *Page
			s.Sessions(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				p = s.Page(r, page.label, "settings", map[string]any{"Pager": Pager{Page: 1, Pages: 1}, "Sources": []any{}, "Catalogues": []any{}, "Users": []any{}, "Total": 0})
			})).ServeHTTP(httptest.NewRecorder(), r)
			w := httptest.NewRecorder()
			Render(w, 200, page.template, p)
			found := nav.FindStringSubmatch(w.Body.String())
			if w.Code != 200 || found == nil {
				t.Fatalf("%s: no settings navigation: %d %s", page.template, w.Code, w.Body.String())
			}
			var got []string
			for _, m := range link.FindAllStringSubmatch(found[1], -1) {
				got = append(got, m[1])
				if (m[2] != "") != (m[1] == page.url) {
					t.Fatalf("%s: wrong current item %s", page.template, m[1])
				}
			}
			if strings.Join(got, " ") != strings.Join(want, " ") {
				t.Fatalf("%s (admin %v): navigation %v, want %v", page.template, admin, got, want)
			}
		}
		s.Mux.Handle("GET /settings", s.Require(http.HandlerFunc(s.settingsIndex)))
		if w := request(s, "GET", "/settings", nil, cookie); w.Code != 303 || w.Header().Get("Location") != "/settings/devices" {
			t.Fatalf("settings index: %d %s", w.Code, w.Header().Get("Location"))
		}
	}
}
func TestRenderingModes(t *testing.T) {
	s, cookie, _ := testServer(t, true)
	w := request(s, "GET", "/unregistered", nil, cookie)
	if w.Code != 404 {
		t.Fatal("unknown route is not 404")
	}
	user := &UserView{ID: "id", Name: "Alice", Email: "alice@example.test", IsAdmin: true}
	for _, tc := range []struct {
		name string
		data any
		bare bool
	}{
		{"login", loginData{Label: "Sign in"}, true}, {"login_error", "This email is not allowed.", true},
		{"account", accountData{Dex: true}, false}, {"account", accountData{}, false},
		{"users", usersData{Dex: true, New: true, Edit: &auth.User{}, Pager: Pager{Page: 1, Pages: 1}}, false},
		{"users", usersData{Dex: true, Edit: &auth.User{ID: "other", Email: "bob@example.test"}, Pager: Pager{Page: 1, Pages: 1}}, false},
	} {
		w := httptest.NewRecorder()
		Render(w, 200, tc.name, &Page{Title: tc.name, User: user, Data: tc.data, Bare: tc.bare, Static: s.Static})
		if w.Code != 200 {
			t.Fatalf("%s render: %d %s", tc.name, w.Code, w.Body.String())
		}
		if !tc.bare && !strings.Contains(w.Body.String(), "Sign out") {
			t.Fatal("account menu missing")
		}
	}
}
func TestSignInReturnsToRequestedPage(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	var issuer, nonce string
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "fixture", Algorithm: "RS256", Use: "sig"}}})
		case "/token":
			signed, err := jwt.Signed(signer).Claims(map[string]any{"iss": issuer, "sub": "subject", "aud": "floox", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": nonce, "email": "alice@example.test", "email_verified": true}).Serialize()
			if err != nil {
				t.Error(err)
			}
			json.NewEncoder(w).Encode(map[string]any{"access_token": "synthetic-access", "token_type": "Bearer", "id_token": signed})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idp.Close()
	issuer = idp.URL
	ctx := context.Background()
	database := dbtest.Open(t)
	if _, err = auth.AddUser(ctx, database, "alice@example.test", "Alice", false); err != nil {
		t.Fatal(err)
	}
	sealer, err := config.LoadSealer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(ctx, config.Config{PublicURL: "https://floox.example", OIDCIssuer: issuer, OIDCClientID: "floox", OIDCClientSecret: "synthetic"}, database, sealer)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Mux.Handle("GET /oauth/authorize", s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})))
	signIn := func(start string) string {
		t.Helper()
		begin := request(s, "GET", start, nil, nil)
		redirect, err := url.Parse(begin.Header().Get("Location"))
		if err != nil || begin.Code != 302 {
			t.Fatalf("start %s: %d %v", start, begin.Code, err)
		}
		nonce = redirect.Query().Get("nonce")
		r := httptest.NewRequest("GET", "/auth/callback?code=fixture&state="+url.QueryEscape(redirect.Query().Get("state")), nil)
		for _, cookie := range begin.Result().Cookies() {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 303 {
			t.Fatalf("callback: %d %s", w.Code, w.Body.String())
		}
		return w.Header().Get("Location")
	}

	original := "/oauth/authorize?client_id=c1&redirect_uri=http%3A%2F%2F127.0.0.1%2Fcb&state=a%2Fb"
	w := request(s, "GET", original, nil, nil)
	login := w.Header().Get("Location")
	if w.Code != 303 || !strings.HasPrefix(login, "/login?next=") {
		t.Fatalf("signed-out redirect: %d %s", w.Code, login)
	}
	page := request(s, "GET", login, nil, nil)
	start := regexp.MustCompile(`href="(/auth/start[^"]*)"`).FindStringSubmatch(page.Body.String())
	if start == nil {
		t.Fatal("sign-in link missing")
	}
	if got := signIn(html.UnescapeString(start[1])); got != original {
		t.Fatalf("returned to %q, want %q", got, original)
	}
	for _, next := range []string{"//evil.example/x", "https://evil.example/x", "/\\evil.example", "evil.example", "/\n/evil.example"} {
		page := request(s, "GET", "/login?next="+url.QueryEscape(next), nil, nil)
		if strings.Contains(page.Body.String(), "next=") {
			t.Fatalf("login page kept unsafe next %q", next)
		}
		if got := signIn("/auth/start?next=" + url.QueryEscape(next)); got != s.landing {
			t.Fatalf("next %q redirected to %q", next, got)
		}
	}
}

func TestStaticAndGzip(t *testing.T) {
	prefix, static, err := Static()
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.TrimPrefix(prefix, "/static/")) != 10 {
		t.Fatal("static hash length")
	}
	handler := Gzip(static)
	for _, encoding := range []string{"gzip", "gzip;q=0", "br"} {
		r := httptest.NewRequest("GET", prefix+"/floox.css", nil)
		r.Header.Set("Accept-Encoding", encoding)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Fatal("static cache policy")
		}
		if encoding == "gzip" {
			reader, err := gzip.NewReader(w.Body)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(reader)
			reader.Close()
			if err != nil || !strings.Contains(string(raw), ".signin") {
				t.Fatal("gzip content corrupted")
			}
		} else if w.Header().Get("Content-Encoding") != "" {
			t.Fatal("gzip despite refusal")
		}
	}
	w := httptest.NewRecorder()
	static.ServeHTTP(w, httptest.NewRequest("GET", "/static/wrong/floox.css", nil))
	if w.Code != 404 {
		t.Fatal("wrong static hash served")
	}
}
