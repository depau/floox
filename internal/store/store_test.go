package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/opds"
	"github.com/depau/floox/internal/replicator"
	"github.com/depau/floox/internal/web"
)

const acquisition = `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom" xmlns:dc="http://purl.org/dc/terms/"><id>%s</id><title>Books</title>%s</feed>`

// catalog is a synthetic OPDS server behind Basic auth: a navigation root, an acquisition
// page with a next link, and EPUB bytes that count every download.
type catalog struct {
	*httptest.Server
	book      []byte
	downloads atomic.Int32
	requests  atomic.Int32
}

func newCatalog(t *testing.T) *catalog {
	c := &catalog{book: bytes.Repeat([]byte("synthetic epub payload "), 400)}
	entry := func(id, title, author, file string) string {
		return fmt.Sprintf(`<entry><id>%s</id><title>%s</title><author><name>%s</name></author><dc:language>en</dc:language><link rel="http://opds-spec.org/acquisition" type="application/epub+zip" href="/files/%s" length="%d"/></entry>`, id, title, author, file, len(c.book))
	}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.requests.Add(1)
		if u, p, ok := r.BasicAuth(); !ok || u != "reader" || p != "opds-secret" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/opds":
			fmt.Fprintf(w, acquisition, "root", `<entry><id>nav</id><title>All</title><link rel="subsection" type="application/atom+xml;profile=opds-catalog" href="/opds/all"/></entry>`)
		case "/opds/all":
			fmt.Fprintf(w, acquisition, "all", entry("urn:walden", "Walden", "Henry David Thoreau", "walden.epub")+`<link rel="next" type="application/atom+xml" href="/opds/all2"/>`)
		case "/opds/all2":
			fmt.Fprintf(w, acquisition, "all2", entry("urn:civil", "Civil Disobedience", "Henry David Thoreau", "civil.epub"))
		default:
			if strings.HasPrefix(r.URL.Path, "/files/") {
				c.downloads.Add(1)
				w.Header().Set("Content-Type", "application/epub+zip")
				if strings.HasSuffix(r.URL.Path, "civil.epub") {
					_, _ = w.Write(bytes.Repeat([]byte("civil "), 900))
					return
				}
				_, _ = w.Write(c.book)
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(c.Close)
	return c
}

type harness struct {
	t       *testing.T
	store   *Service
	devices *device.Service
	journal *journal.Journal
	handler http.Handler
	cookie  *http.Cookie
	csrf    string
	userID  string
}

func setup(t *testing.T) *harness {
	t.Helper()
	db := dbtest.Open(t)
	dir := t.TempDir()
	sealer, err := config.LoadSealer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := &web.Server{DB: db, Config: config.Config{PublicURL: "https://floox.test"}, Mux: http.NewServeMux()}
	blobs := blob.NewLocal(filepath.Join(dir, "blobs"))
	j := journal.New(db)
	j.UseRevisions(replicator.New(db, blobs, j))
	devices := &device.Service{DB: db, Objects: blobs}
	user, err := auth.AddUser(context.Background(), db, "alice@floox.test", "Alice", false)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err = srv.CreateSession(context.Background(), rec, user); err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, devices: devices, journal: j, cookie: rec.Result().Cookies()[0], userID: user.ID}
	if err = db.NewRaw("SELECT csrf FROM sessions WHERE id_hash = ?", web.TokenHash(h.cookie.Value)).Scan(context.Background(), &h.csrf); err != nil {
		t.Fatal(err)
	}
	h.store = Register(srv, books.New(db, j, devices), j, devices, sealer)
	t.Cleanup(h.store.Close)
	h.handler = web.Gzip(srv.Sessions(srv.Mux))
	return h
}

func (h *harness) do(method, target string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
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
	h.handler.ServeHTTP(w, r)
	return w
}

func (h *harness) addSource(c *catalog, extra url.Values) Source {
	form := url.Values{"csrf": {h.csrf}, "action": {"save"}, "name": {"Home library"}, "opds_url": {c.URL + "/opds"}, "username": {"reader"}, "password": {"opds-secret"}, "in_store": {"on"}}
	for k, v := range extra {
		form[k] = v
	}
	if w := h.do("POST", "/settings/sources", form, h.cookie); w.Code != 303 {
		h.t.Fatalf("save source = %d %s", w.Code, w.Body)
	}
	var s Source
	if err := h.store.DB.NewSelect().Model(&s).Scan(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	if strings.Contains(s.PasswordEnc, "opds-secret") || s.PasswordEnc == "" {
		h.t.Fatal("source password not sealed")
	}
	return s
}

func TestAddToLibraryStreamsSourceBytes(t *testing.T) {
	h := setup(t)
	c := newCatalog(t)
	src := h.addSource(c, nil)
	w := h.do("GET", "/store", nil, h.cookie)
	shell := w.Body.String()
	if w.Code != 200 || !strings.Contains(shell, `data-fragment-url="/store?fragment=1"`) || !strings.Contains(shell, "skeleton") || strings.Contains(shell, "Walden") {
		t.Fatalf("store shell = %d %s", w.Code, shell)
	}
	if c.requests.Load() != 0 {
		t.Fatalf("store shell fetched the catalog: %d requests", c.requests.Load())
	}
	w = h.do("GET", "/store?fragment=1", nil, h.cookie)
	if w.Code != 200 || strings.Contains(w.Body.String(), "<html") || !strings.Contains(w.Body.String(), "Walden") || !strings.Contains(w.Body.String(), "Civil Disobedience") {
		t.Fatalf("store fragment = %d %s", w.Code, w.Body)
	}
	fetched := c.requests.Load()
	w = h.do("GET", "/store?fragment=1", nil, h.cookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Walden") || c.requests.Load() != fetched {
		t.Fatalf("cached store fragment = %d, requests %d -> %d", w.Code, fetched, c.requests.Load())
	}
	w = h.do("GET", "/store?full=1", nil, h.cookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Walden") || strings.Contains(w.Body.String(), "store.js") || strings.Contains(w.Body.String(), "skeleton") {
		t.Fatalf("full store = %d %s", w.Code, w.Body)
	}
	id := entryID(src.ID, "urn:walden")
	if w = h.do("GET", "/store/book/"+id, nil, h.cookie); w.Code != 200 || !strings.Contains(w.Body.String(), "Add to library") {
		t.Fatalf("book page = %d", w.Code)
	}
	if w = h.do("POST", "/store/book/"+id, url.Values{"csrf": {h.csrf}, "format": {"0"}}, h.cookie); w.Code != 303 {
		t.Fatalf("add = %d %s", w.Code, w.Body)
	}
	if w = h.do("GET", "/store/added/"+id, nil, h.cookie); !strings.Contains(w.Body.String(), "In library") {
		t.Fatalf("added page missing state: %s", w.Body)
	}
	var b ExternalBook
	if err := h.store.DB.NewSelect().Model(&b).Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	fp, _ := books.Fingerprint(bytes.NewReader(c.book), int64(len(c.book)))
	var hashTag string
	if err := h.store.DB.NewRaw("SELECT fingerprint FROM docs WHERE user_id = ? AND doc_id LIKE ?", h.userID, "%#"+b.DocID).Scan(context.Background(), &hashTag); err != nil || hashTag != fp {
		t.Fatalf("published fingerprint = %q, want %q: %v", hashTag, fp, err)
	}
	uid, _ := device.EnsureUID(context.Background(), h.store.DB, h.userID)
	if want := uid + "/reader/" + b.DocID + "/book/" + b.DocID + ".epub"; b.OssKey != want {
		t.Fatalf("oss key = %q, want %q", b.OssKey, want)
	}
	// The first day the tablet gets the copy made when adding, then the source again.
	before := c.downloads.Load()
	for day, fetched := range []int32{0, 1} {
		if err := h.store.dropCopies(context.Background(), time.Now().Add(time.Duration(day)*25*time.Hour)); err != nil {
			t.Fatal(err)
		}
		r, err := h.devices.Open(context.Background(), h.userID, b.OssKey)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(r)
		r.Close()
		if !bytes.Equal(got, c.book) || c.downloads.Load() != before+fetched {
			t.Fatalf("day %d: OSS read %d bytes, source downloads %d -> %d", day, len(got), before, c.downloads.Load())
		}
	}
	if objects, _ := h.devices.List(context.Background(), h.userID, uid+"/reader/"); len(objects) != 0 {
		t.Fatalf("external book stored locally: %v", objects)
	}
	// ksync offers a cloud book for download only when the OSS listing of
	// its document prefix shows the file.
	listed, err := h.store.ListExternal(context.Background(), h.userID, uid+"/reader/"+b.DocID+"/", "", 10)
	if err != nil || len(listed) != 1 || listed[0].Key != b.OssKey || listed[0].Size != int64(len(c.book)) {
		t.Fatalf("listing = %+v, %v", listed, err)
	}
	if other, _ := h.store.ListExternal(context.Background(), "someone-else", uid+"/", "", 10); len(other) != 0 {
		t.Fatalf("another user lists %v", other)
	}
}

func TestMirrorPublishesEveryEntry(t *testing.T) {
	h := setup(t)
	c := newCatalog(t)
	src := h.addSource(c, url.Values{"in_library": {"on"}})
	if err := h.store.MirrorSource(context.Background(), src.ID); err != nil {
		t.Fatal(err)
	}
	// The save also starts a mirror run; both runs must leave exactly one record per entry.
	if err := h.store.MirrorSource(context.Background(), src.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := h.store.DB.NewRaw("SELECT count(*) FROM external_books WHERE user_id = ?", h.userID).Scan(context.Background(), &n); err != nil || n != 2 {
		t.Fatalf("external books = %d: %v", n, err)
	}
	if err := h.devices.Objects.List(context.Background(), copyPrefix, func(key string, _ int64, _ time.Time) error {
		t.Errorf("mirrored book copied: %s", key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTabletBannerOpensEinkStore(t *testing.T) {
	h := setup(t)
	now := time.Now().UnixMilli()
	if _, err := h.store.DB.Exec(`INSERT INTO devices (id, user_id, name, mac, account, login_hash, companion_hash, bearer_hash, created_at, last_seen_at) VALUES ('dev1', ?, 'Note Air', 'aa:bb:cc:dd:ee:ff', 'acct', 'x', 'x', 'z', ?, ?)`, h.userID, now, now); err != nil {
		t.Fatal(err)
	}
	if w := h.do("GET", "/api/1/shop/modules/withBanner?cid=10000", nil, nil); !strings.Contains(w.Body.String(), `"adv":{}`) {
		t.Fatalf("unknown device got a banner: %s", w.Body)
	}
	w := h.do("GET", "/api/1/shop/modules/withBanner?cid=10000&mac=aa:bb:cc:dd:ee:ff", nil, nil)
	var reply struct {
		Data struct {
			Adv map[string]struct {
				RelateType int    `json:"relate_type"`
				RelateLink string `json:"relate_link"`
			} `json:"adv"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	link := reply.Data.Adv["1"].RelateLink
	if reply.Data.Adv["1"].RelateType != 2 || !strings.HasPrefix(link, "https://floox.test/store/t/") {
		t.Fatalf("banner = %s", w.Body)
	}
	target := strings.TrimPrefix(link, "https://floox.test")
	w = h.do("GET", target, nil, nil)
	if w.Code != 303 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("redeem = %d", w.Code)
	}
	session := w.Result().Cookies()[0]
	if w = h.do("GET", "/store/t", nil, session); w.Code != 200 || !strings.Contains(w.Body.String(), `class="theme-eink"`) || !strings.Contains(w.Body.String(), "No books found.") || strings.Contains(w.Body.String(), "store.js") || strings.Contains(w.Body.String(), "skeleton") {
		t.Fatalf("tablet store = %d %s", w.Code, w.Body)
	}
	if w = h.do("GET", target, nil, nil); w.Code != http.StatusGone {
		t.Fatalf("reused link = %d", w.Code)
	}
	// The shop app caches the banner: a spent link with a live session reopens the Store.
	if w = h.do("GET", target, nil, session); w.Code != 303 || w.Header().Get("Location") != "/store/t" {
		t.Fatalf("reused link with session = %d %q", w.Code, w.Header().Get("Location"))
	}
	// The second banner opens the Store with the search field focused.
	search := strings.TrimPrefix(reply.Data.Adv["2"].RelateLink, "https://floox.test")
	if w = h.do("GET", search, nil, nil); w.Code != 303 || w.Header().Get("Location") != "/store/t?focus=search" {
		t.Fatalf("search banner = %d %q", w.Code, w.Header().Get("Location"))
	}
	if w = h.do("GET", "/store/t?focus=search", nil, w.Result().Cookies()[0]); w.Code != 200 || !strings.Contains(w.Body.String(), "autofocus") || strings.Contains(w.Body.String(), "No books found.") {
		t.Fatalf("focused store = %d", w.Code)
	}
	if w = h.do("GET", "/store/banners/search.png", nil, nil); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("banner image = %d %q", w.Code, w.Header().Get("Content-Type"))
	}
}

func TestMergeEditionsFoldsSameBook(t *testing.T) {
	a := func(h string) opds.Acquisition { return opds.Acquisition{Href: h} }
	got := mergeEditions([]opds.Entry{
		{ID: "urn:1:2", Title: "Walden", Authors: []string{"Thoreau"}, Acquisitions: []opds.Acquisition{a("noimages.epub")}},
		{ID: "urn:2", Title: "Other", Authors: []string{"X"}, Acquisitions: []opds.Acquisition{a("other.epub")}},
		{ID: "urn:1:3", Title: "Walden", Authors: []string{"Thoreau"}, Acquisitions: []opds.Acquisition{a("images.epub"), a("images.kf8"), a("noimages.epub")}},
	})
	if len(got) != 2 || got[0].ID != "urn:1:3" || got[1].ID != "urn:2" {
		t.Fatalf("merged = %+v", got)
	}
	if n := len(got[0].Acquisitions); n != 3 || got[0].Acquisitions[0].Href != "images.epub" {
		t.Fatalf("acquisitions = %+v", got[0].Acquisitions)
	}

	// Translations stay apart; "en", "English" and "english" are the same.
	var editions []opds.Entry
	for _, lang := range []string{"", "German", "en", "english", "English", "de"} {
		editions = append(editions, opds.Entry{ID: lang, Title: "Walden", Language: lang, Acquisitions: []opds.Acquisition{a(lang + ".epub")}})
	}
	got = mergeEditions(editions)
	if len(got) != 2 || len(got[0].Acquisitions) != 3 || got[0].Language != "German" || len(got[1].Acquisitions) != 3 || got[1].Language != "en" {
		t.Fatalf("by language = %+v", got)
	}
}

func TestAddedTimeInBrowserZone(t *testing.T) {
	h := setup(t)
	c := newCatalog(t)
	src := h.addSource(c, nil)
	h.do("GET", "/store?fragment=1", nil, h.cookie)
	id := entryID(src.ID, "urn:walden")
	if w := h.do("POST", "/store/book/"+id, url.Values{"csrf": {h.csrf}, "format": {"0"}}, h.cookie); w.Code != 303 {
		t.Fatalf("add = %d %s", w.Code, w.Body)
	}
	added := time.Date(2026, 12, 21, 15, 47, 0, 0, time.UTC).UnixMilli()
	if _, err := h.store.DB.Exec("UPDATE external_books SET added_at = ?", added); err != nil {
		t.Fatal(err)
	}
	for tz, want := range map[string]string{
		"Europe/Rome": "Added 21 Dec, 16:47",
		"Not/AZone":   "Added " + time.UnixMilli(added).Format("2 Jan, 15:04"), // invalid: server zone
	} {
		r := httptest.NewRequest("GET", "/store/book/"+id, nil)
		r.AddCookie(h.cookie)
		r.AddCookie(&http.Cookie{Name: "floox_tz", Value: tz})
		w := httptest.NewRecorder()
		h.handler.ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("floox_tz=%s: %d, want %q in %s", tz, w.Code, want, w.Body)
		}
	}
}
