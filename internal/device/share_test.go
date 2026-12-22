package device

import (
	"bytes"
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/web"
	"github.com/google/uuid"
)

type shareTablet struct {
	t      *testing.T
	s      *Service
	srv    *web.Server
	dir    string
	userID string
	uid    string
	oss    ossCredentials
	bearer string
}

func newShareTablet(t *testing.T) *shareTablet {
	s, userID := newTestService(t)
	h := &shareTablet{t: t, s: s, userID: userID, dir: t.TempDir()}
	s.Objects = blob.NewLocal(h.dir)
	h.srv = &web.Server{DB: s.DB, Config: config.Config{PublicURL: s.ClusterConfig.PublicURL}, Mux: http.NewServeMux()}
	s.Register(h.srv)
	profile := enrollTest(t, s, userID, uuid.NewString())
	h.uid = profile["nativeUid"].(string)
	h.oss = getSTS(t, s, profile)
	h.bearer = signinTest(t, s, profile, "native")
	return h
}

func (h *shareTablet) upload(name, content string) string {
	h.t.Helper()
	key := h.uid + "/share/" + name
	if w := signed(h.t, h.s, h.oss, h.uid, "PUT", key, []byte(content), false); w.Code != 200 {
		h.t.Fatalf("upload: %d", w.Code)
	}
	return key
}

func (h *shareTablet) post(path, bearer string, form url.Values) *httptest.ResponseRecorder {
	return request(h.t, h.s, "POST", path, []byte(form.Encode()), map[string]string{
		"Authorization": "Bearer " + bearer, "Content-Type": "application/x-www-form-urlencoded"})
}

func (h *shareTablet) form(key string) url.Values {
	return url.Values{"key": {key}, "bucket": {"ps-" + h.uid}, "expires": {"86400"}}
}

// link shares key and returns the link's path.
func (h *shareTablet) link(path string, form url.Values) string {
	h.t.Helper()
	w := h.post(path, h.bearer, form)
	var v struct {
		Code *int                 `json:"result_code"`
		Data struct{ URL string } `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 || v.Code == nil || *v.Code != 0 {
		h.t.Fatalf("share: %d %s", w.Code, w.Body)
	}
	p, ok := strings.CutPrefix(v.Data.URL, h.s.ClusterConfig.PublicURL)
	if !ok || !strings.HasPrefix(p, "/s/") || len(p) < len("/s/")+22 {
		h.t.Fatalf("share URL %q", v.Data.URL)
	}
	return p
}

func (h *shareTablet) get(method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.srv.Mux.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

func (h *shareTablet) exec(query string, args ...any) {
	h.t.Helper()
	if _, err := h.s.DB.ExecContext(context.Background(), query, args...); err != nil {
		h.t.Fatal(err)
	}
}

func (h *shareTablet) sweep() {
	h.t.Helper()
	old := time.Now().Add(-48 * time.Hour)
	files, _ := filepath.Glob(filepath.Join(h.dir, "boox", "*"))
	for _, f := range files {
		if err := os.Chtimes(f, old, old); err != nil {
			h.t.Fatal(err)
		}
	}
	if _, err := h.s.GCSweep(context.Background()); err != nil {
		h.t.Fatal(err)
	}
}

func TestShareDownload(t *testing.T) {
	h := newShareTablet(t)
	for name, contentType := range map[string]string{
		"plan.pdf": "application/pdf", "page.png": "image/png", "notes.txt": "text/plain; charset=utf-8",
		"copy.note": "application/octet-stream", "evil.html": "application/octet-stream", "Città \"日本\".pdf": "application/pdf",
	} {
		key := h.upload(name, "content of "+name)
		for _, api := range []string{"/api/1/url", "/api/v2/url"} {
			link := h.link(api, h.form(key))
			w := h.get("GET", link)
			_, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
			if w.Code != 200 || w.Body.String() != "content of "+name || err != nil || params["filename"] != name ||
				!strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") {
				t.Fatalf("%s: %d %q %v", name, w.Code, w.Body, w.Header())
			}
			for k, want := range map[string]string{
				"Content-Type": contentType, "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer",
				"Cache-Control": "no-store", "X-Robots-Tag": "noindex", "Content-Security-Policy": "default-src 'none'; sandbox",
			} {
				if got := w.Header().Get(k); got != want {
					t.Errorf("%s: %s %q, want %q", name, k, got, want)
				}
			}
			head := h.get("HEAD", link)
			if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != w.Header().Get("Content-Length") {
				t.Errorf("%s: HEAD %d %v", name, head.Code, head.Header())
			}
			var plain int
			if err := h.s.DB.QueryRowContext(t.Context(), "SELECT count(*) FROM share_links WHERE token_hash = ?", strings.TrimPrefix(link, "/s/")).Scan(&plain); err != nil || plain != 0 {
				t.Fatal("token stored in the clear", err)
			}
		}
	}
}

func TestShareRefused(t *testing.T) {
	h := newShareTablet(t)
	key := h.upload("mine.pdf", "mine")
	other, err := auth.AddUser(t.Context(), h.s.DB, "other@floox.test", "Other", false)
	if err != nil {
		t.Fatal(err)
	}
	otherUID, err := EnsureUID(t.Context(), h.s.DB, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{otherUID + "/share/theirs.pdf", h.uid + "/share/theirs.pdf"} {
		if err := h.s.PutObject(t.Context(), other.ID, k, "", []byte("theirs")); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{h.uid + "/note/nb/page.pdf", h.uid + "/share/sub/page.pdf", h.uid + "/share/../note/nb/page.pdf"} {
		if err := h.s.PutObject(t.Context(), h.userID, k, "", []byte("private")); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		key, bucket, expires string
		status               int
	}{
		"foreign key":             {key: otherUID + "/share/theirs.pdf", status: 400},
		"foreign key, bucket":     {key: otherUID + "/share/theirs.pdf", bucket: "ps-" + otherUID, status: 400},
		"foreign bucket":          {key: key, bucket: "ps-" + otherUID, status: 400},
		"foreign object, own key": {key: h.uid + "/share/theirs.pdf", status: 404},
		"missing":                 {key: h.uid + "/share/none.pdf", status: 404},
		"not shared":              {key: h.uid + "/note/nb/page.pdf", status: 400},
		"subfolder":               {key: h.uid + "/share/sub/page.pdf", status: 400},
		"parent":                  {key: h.uid + "/share/../note/nb/page.pdf", status: 400},
		"leading slash":           {key: "/" + key, status: 400},
		"folder":                  {key: h.uid + "/share/", status: 400},
		"no key":                  {status: 400},
		"zero expiry":             {key: key, expires: "0", status: 400},
		"negative expiry":         {key: key, expires: "-5", status: 400},
		"bad expiry":              {key: key, expires: "soon", status: 400},
	} {
		form := h.form(tc.key)
		if tc.bucket != "" {
			form.Set("bucket", tc.bucket)
		}
		if tc.expires != "" {
			form.Set("expires", tc.expires)
		}
		if w := h.post("/api/1/url", h.bearer, form); w.Code != tc.status {
			t.Errorf("%s: %d, want %d: %s", name, w.Code, tc.status, w.Body)
		}
	}
	if w := h.post("/api/1/url", "wrong", h.form(key)); w.Code != 401 {
		t.Errorf("bad bearer: %d", w.Code)
	}
	var n int
	if err := h.s.DB.QueryRowContext(t.Context(), "SELECT count(*) FROM share_links").Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d links made, %v", n, err)
	}
}

func TestShareExpiry(t *testing.T) {
	h := newShareTablet(t)
	key := h.upload("a.pdf", "a")
	for sent, seconds := range map[string]int64{"": 86400, "60": 60, "864000": 86400} {
		h.exec("DELETE FROM share_links")
		form := h.form(key)
		form.Set("expires", sent)
		before := nowMillis()
		h.link("/api/1/url", form)
		var expires int64
		if err := h.s.DB.QueryRowContext(t.Context(), "SELECT expires_at FROM share_links").Scan(&expires); err != nil {
			t.Fatal(err)
		}
		if expires < before+seconds*1000 || expires > nowMillis()+seconds*1000 {
			t.Errorf("expires %q: %d ms from now", sent, expires-before)
		}
	}
	unknown := h.get("GET", "/s/"+token())
	expired := h.link("/api/1/url", h.form(key))
	h.exec("UPDATE share_links SET expires_at = ?", nowMillis()-1)
	gone := h.get("GET", expired)
	if unknown.Code != 404 || gone.Code != 404 || !bytes.Equal(unknown.Body.Bytes(), gone.Body.Bytes()) || !strings.Contains(gone.Body.String(), "This link doesn't work.") {
		t.Fatalf("unknown %d, expired %d: %s", unknown.Code, gone.Code, gone.Body)
	}
}

func TestShareRevoke(t *testing.T) {
	h := newShareTablet(t)
	ctx := t.Context()
	link := h.link("/api/1/url", h.form(h.upload("plan.pdf", "plan")))
	other, err := auth.AddUser(ctx, h.s.DB, "other@floox.test", "Other", false)
	if err != nil {
		t.Fatal(err)
	}
	list, err := h.s.shares(ctx, h.userID, time.UTC)
	if err != nil || len(list) != 1 || list[0].Name != "plan.pdf" || list[0].Expires != time.Now().UTC().Add(shareTTL).Format("2 Jan, 15:04") {
		t.Fatalf("own links %v, %v", list, err)
	}
	if theirs, err := h.s.shares(ctx, other.ID, time.UTC); err != nil || len(theirs) != 0 {
		t.Fatalf("other user sees %v, %v", theirs, err)
	}
	stop := func(userID string) {
		t.Helper()
		user := new(auth.User)
		if err := h.s.DB.NewSelect().Model(user).Where("id = ?", userID).Scan(ctx); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		if err := h.srv.CreateSession(ctx, rec, user); err != nil {
			t.Fatal(err)
		}
		var csrf string
		if err := h.s.DB.QueryRowContext(ctx, "SELECT csrf FROM sessions WHERE user_id = ?", userID).Scan(&csrf); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/settings/account/shares", strings.NewReader(url.Values{"csrf": {csrf}, "id": {list[0].ID}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(rec.Result().Cookies()[0])
		w := httptest.NewRecorder()
		h.srv.Sessions(h.srv.Mux).ServeHTTP(w, r)
		if w.Code != 303 {
			t.Fatalf("stop sharing: %d", w.Code)
		}
	}
	stop(other.ID)
	if w := h.get("GET", link); w.Code != 200 {
		t.Fatalf("another user ended the link: %d", w.Code)
	}
	stop(h.userID)
	if w := h.get("GET", link); w.Code != 404 || !bytes.Equal(w.Body.Bytes(), h.get("GET", "/s/unknown").Body.Bytes()) {
		t.Fatalf("revoked link: %d", w.Code)
	}
}

// A link keeps its own file when the tablet uploads another one with the same
// name, or deletes it, until the link ends.
func TestShareSameName(t *testing.T) {
	h := newShareTablet(t)
	key := h.upload("a.pdf", "first")
	first := h.link("/api/1/url", h.form(key))
	h.upload("a.pdf", "second")
	second := h.link("/api/1/url", h.form(key))
	h.sweep()
	if err := h.s.Delete(t.Context(), h.userID, key); err != nil {
		t.Fatal(err)
	}
	h.sweep()
	if a, b := h.get("GET", first).Body.String(), h.get("GET", second).Body.String(); a != "first" || b != "second" {
		t.Fatalf("got %q and %q", a, b)
	}
}

func TestShareSweep(t *testing.T) {
	h := newShareTablet(t)
	live, expired := h.upload("live.pdf", "live"), h.upload("expired.pdf", "expired")
	h.upload("failed.pdf", "failed") // never got a link
	liveLink := h.link("/api/1/url", h.form(live))
	h.link("/api/1/url", h.form(expired))
	h.exec("UPDATE share_links SET expires_at = ? WHERE native_key = ?", nowMillis()-1, expired)
	// Not shared files, however similar their keys.
	for _, k := range []string{"/note/x/share/y", "/shared/z", "/SHARE/z"} {
		if err := h.s.PutObject(t.Context(), h.userID, h.uid+k, "", []byte("keep "+k)); err != nil {
			t.Fatal(err)
		}
	}
	h.exec("UPDATE objects SET updated_at = ?", time.Now().Add(-25*time.Hour).UnixMilli())
	h.upload("fresh.pdf", "fresh") // its link may still be on the way
	h.sweep()

	var keys []string
	objects, err := h.s.List(t.Context(), h.userID, h.uid+"/")
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range objects {
		keys = append(keys, strings.TrimPrefix(o.Key, h.uid))
	}
	if len(keys) != 5 || strings.Contains(strings.Join(keys, " "), "expired") || strings.Contains(strings.Join(keys, " "), "failed") {
		t.Fatalf("left %v", keys)
	}
	if blobs, _ := filepath.Glob(filepath.Join(h.dir, "boox", "*")); len(blobs) != 5 {
		t.Fatalf("%d blobs left, want 5", len(blobs))
	}
	var links int
	if err := h.s.DB.QueryRowContext(t.Context(), "SELECT count(*) FROM share_links").Scan(&links); err != nil || links != 1 {
		t.Fatalf("%d links left, %v", links, err)
	}
	if w := h.get("GET", liveLink); w.Code != 200 {
		t.Fatalf("live link: %d", w.Code)
	}
}

func TestShareAccountDeleted(t *testing.T) {
	h := newShareTablet(t)
	link := h.link("/api/1/url", h.form(h.upload("a.pdf", "a")))
	user := &auth.User{ID: h.userID}
	if err := auth.Purge(t.Context(), h.s.DB, h.s.Objects, t.TempDir(), nil, user); err != nil {
		t.Fatal(err)
	}
	if w := h.get("GET", link); w.Code != 404 {
		t.Fatalf("link of a deleted account: %d", w.Code)
	}
	h.sweep()
	if blobs, _ := filepath.Glob(filepath.Join(h.dir, "boox", "*")); len(blobs) != 0 {
		t.Fatalf("%d blobs left", len(blobs))
	}
}
