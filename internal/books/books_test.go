package books

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/web"
	"github.com/uptrace/bun"
)

// fakeRevisions is the document store Publish writes through, keyed by id;
// stored documents are JSON-decoded, as a replicated body would be.
type fakeRevisions struct {
	mu   sync.Mutex
	docs map[string]map[string]any
	revs int
}

func (f *fakeRevisions) Current(_ context.Context, _, id string) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.docs[id], nil
}

func (f *fakeRevisions) Atomically(ctx context.Context, _ string, fn func(context.Context) error) error {
	return fn(ctx)
}

func (f *fakeRevisions) Put(_ context.Context, _ string, doc map[string]any) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := json.Marshal(doc)
	var stored map[string]any
	json.Unmarshal(raw, &stored)
	f.revs++
	stored["_rev"] = fmt.Sprintf("%d-x", f.revs)
	f.docs[doc["_id"].(string)] = stored
	return stored["_rev"].(string), nil
}

type harness struct {
	t       *testing.T
	db      *bun.DB
	books   *Service
	devices *device.Service
	journal *journal.Journal
	revs    *fakeRevisions
	handler http.Handler
	cookies [2]*http.Cookie
	csrf    [2]string
}

const uidA, uidB = "aaaa1111bbbb2222cccc3333", "dddd4444eeee5555ffff6666"

func setup(t *testing.T) *harness {
	t.Helper()
	db := dbtest.Open(t)
	h := &harness{t: t, db: db, revs: &fakeRevisions{docs: map[string]map[string]any{}},
		devices: &device.Service{DB: db, Objects: blob.NewLocal(filepath.Join(t.TempDir(), "blobs"))},
		journal: journal.New(db)}
	h.journal.UseRevisions(h.revs)
	srv := &web.Server{DB: db, Config: config.Config{PublicURL: "https://floox.test", DataDir: t.TempDir()}, Mux: http.NewServeMux()}
	for i, name := range []string{"alice", "bob"} {
		user, err := auth.AddUser(context.Background(), db, name+"@floox.test", name, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`UPDATE users SET id = ?, boox_uid = ? WHERE id = ?`, name, []string{uidA, uidB}[i], user.ID); err != nil {
			t.Fatal(err)
		}
		user.ID = name
		rec := httptest.NewRecorder()
		if err = srv.CreateSession(context.Background(), rec, user); err != nil {
			t.Fatal(err)
		}
		h.cookies[i] = rec.Result().Cookies()[0]
		if err = db.QueryRow(`SELECT csrf FROM sessions WHERE user_id = ?`, name).Scan(&h.csrf[i]); err != nil {
			t.Fatal(err)
		}
	}
	h.books = Register(srv, h.journal, h.devices)
	h.handler = srv.Sessions(srv.Mux)
	return h
}

func (h *harness) do(user int, r *http.Request) *httptest.ResponseRecorder {
	r.AddCookie(h.cookies[user])
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}
func (h *harness) get(user int, target string) *httptest.ResponseRecorder {
	return h.do(user, httptest.NewRequest("GET", target, nil))
}
func (h *harness) post(user int, target string, form url.Values) *httptest.ResponseRecorder {
	form.Set("csrf", h.csrf[user])
	r := httptest.NewRequest("POST", target, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return h.do(user, r)
}
func (h *harness) upload(user int, name string, raw []byte) *httptest.ResponseRecorder {
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	m.WriteField("csrf", h.csrf[user])
	f, _ := m.CreateFormFile("book", name)
	f.Write(raw)
	m.Close()
	r := httptest.NewRequest("POST", "/library", &body)
	r.Header.Set("Content-Type", m.FormDataContentType())
	return h.do(user, r)
}

// ingest records a tablet-written READER_LIBRARY document for alice.
func (h *harness) ingest(id string, body map[string]any) {
	h.t.Helper()
	body["uniqueId"], body["user"], body["dbId"] = id, uidA, uidA+"-READER_LIBRARY"
	raw, _ := json.Marshal(body)
	h.revs.mu.Lock()
	var doc map[string]any
	json.Unmarshal(raw, &doc)
	h.revs.docs[uidA+"#"+id] = doc
	h.revs.mu.Unlock()
	if err := h.journal.Ingest(context.Background(), "alice", journal.Doc{DocID: uidA + "#" + id, Rev: "1-t", Body: raw}); err != nil {
		h.t.Fatal(err)
	}
}

// ossGet fetches a key through the tablet OSS endpoint as alice's tablet.
func (h *harness) ossGet(key string) *httptest.ResponseRecorder {
	h.t.Helper()
	ctx := context.Background()
	if _, err := h.db.NewInsert().Model(&device.Device{ID: "tablet", UserID: "alice", Name: "Note Air 2 Plus", CreatedAt: 1}).On("CONFLICT DO NOTHING").Exec(ctx); err != nil {
		h.t.Fatal(err)
	}
	grant := &device.Grant{ID: "access", DeviceID: "tablet", Kind: "oss", Secret: "secret", SecurityToken: "token", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	if _, err := h.db.NewInsert().Model(grant).On("CONFLICT DO NOTHING").Exec(ctx); err != nil {
		h.t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/"+key, nil)
	date := time.Now().UTC().Format(http.TimeFormat)
	r.Header.Set("Date", date)
	r.Header.Set("X-Oss-Security-Token", "token")
	mac := hmac.New(sha1.New, []byte("secret"))
	fmt.Fprintf(mac, "GET\n\n\n%s\nx-oss-security-token:token\n/%s/%s", date, device.Bucket(uidA), key)
	r.Header.Set("Authorization", "OSS access:"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	w := httptest.NewRecorder()
	h.devices.ServeHTTP(w, r)
	return w
}

func epub(n int, seed byte) []byte { return bytes.Repeat([]byte{seed, 'b', 'o', 'o', 'k'}, n) }

// syntheticEPUB builds a minimal valid EPUB around the given metadata.
func syntheticEPUB(t *testing.T, title string, creators ...string) []byte {
	t.Helper()
	creatorsXML := ""
	for _, c := range creators {
		creatorsXML += "<dc:creator>" + c + "</dc:creator>"
	}
	container := `<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
 <rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>`
	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" xmlns:dc="http://purl.org/dc/elements/1.1/" version="3.0" unique-identifier="id">
 <metadata><dc:identifier id="id">urn:uuid:synthetic</dc:identifier><dc:title>` + title + `</dc:title>` + creatorsXML + `</metadata>
</package>`
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for name, body := range map[string]string{"META-INF/container.xml": container, "OEBPS/content.opf": opf, "mimetype": "application/epub+zip"} {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestFingerprintSamples(t *testing.T) {
	small := []byte("a small synthetic book")
	got, _ := Fingerprint(bytes.NewReader(small), int64(len(small)))
	if sum := md5.Sum(small); got != hex.EncodeToString(sum[:]) {
		t.Fatalf("small fingerprint = %s", got)
	}
	big := epub(1000, 'x')
	big[2500] = 'Z' // in the middle sample
	want := md5.Sum(append(append(append([]byte{}, big[:512]...), big[len(big)/2-256:len(big)/2+256]...), big[len(big)-512:]...))
	if got, _ = Fingerprint(bytes.NewReader(big), int64(len(big))); got != hex.EncodeToString(want[:]) {
		t.Fatalf("sampled fingerprint = %s", got)
	}
	big[1000] = 'Q' // outside every sample
	if again, _ := Fingerprint(bytes.NewReader(big), int64(len(big))); again != got {
		t.Fatal("bytes outside the samples changed the fingerprint")
	}
}

// presigning wraps a store with a fake Presigner that encodes its inputs.
type presigning struct{ blob.Store }

func (presigning) PresignGet(_ context.Context, key string, ttl time.Duration, contentType, disposition string) (string, error) {
	return "https://s3.test/" + key + "?" + url.Values{"ttl": {ttl.String()}, "type": {contentType}, "disposition": {disposition}}.Encode(), nil
}

func TestDownloadRedirectsBrowsersOnly(t *testing.T) {
	h := setup(t)
	h.devices.Objects = presigning{h.devices.Objects}
	raw := epub(2000, 'r')
	w := h.upload(0, "Walden.epub", raw)
	id := strings.TrimPrefix(w.Header().Get("Location"), "/library/")
	key := uidA + "/reader/" + id + "/book/" + id + ".epub"

	// Proxying stays the default.
	if got := h.get(0, "/library/"+id+"/download"); got.Code != 200 || !bytes.Equal(got.Body.Bytes(), raw) {
		t.Fatalf("proxied download = %d", got.Code)
	}
	h.books.server.Config.S3DownloadsRedirect = true
	got := h.get(0, "/library/"+id+"/download")
	if got.Code != 302 {
		t.Fatalf("redirect download = %d", got.Code)
	}
	target, err := url.Parse(got.Header().Get("Location"))
	if err != nil || !strings.HasPrefix(target.Path, "/boox/") {
		t.Fatalf("redirect target %q", got.Header().Get("Location"))
	}
	q := target.Query()
	if q.Get("ttl") != "15m0s" || q.Get("type") != "application/epub+zip" || !strings.Contains(q.Get("disposition"), "Walden.epub") {
		t.Fatalf("presign parameters %v", q)
	}
	// Ownership is still checked before signing.
	if got := h.get(1, "/library/"+id+"/download"); got.Code != 404 {
		t.Fatalf("bob download = %d", got.Code)
	}
	// The tablet's OSS SDK follows no redirects: OSS GETs keep proxying.
	if got := h.ossGet(key); got.Code != 200 || !bytes.Equal(got.Body.Bytes(), raw) {
		t.Fatalf("OSS GET = %d", got.Code)
	}
}

func TestUploadPublishesDownloadsAndIsolates(t *testing.T) {
	h := setup(t)
	raw := epub(2000, 'w')
	w := h.upload(0, "Walden.epub", raw)
	if w.Code != 303 || !strings.HasPrefix(w.Header().Get("Location"), "/library/") {
		t.Fatalf("upload = %d %s", w.Code, w.Header().Get("Location"))
	}
	id := strings.TrimPrefix(w.Header().Get("Location"), "/library/")
	key := uidA + "/reader/" + id + "/book/" + id + ".epub"
	fp, _ := Fingerprint(bytes.NewReader(raw), int64(len(raw)))
	doc := h.revs.docs[uidA+"#"+id]
	if doc == nil || doc["hashTag"] != fp || doc["name"] != "Walden.epub" || doc["idString"] != "/storage/emulated/0/.ksync/"+key || doc["nativeAbsolutePath"] != "/storage/emulated/0/.ksync/"+key || doc["dbId"] != uidA+"-READER_LIBRARY" || doc["modeType"] != float64(4) || doc["fetchSource"] != float64(0) {
		t.Fatalf("published record = %v", doc)
	}
	var stored string
	if err := h.db.QueryRow(`SELECT fingerprint FROM docs WHERE user_id = 'alice' AND doc_id = ?`, uidA+"#"+id).Scan(&stored); err != nil || stored != fp {
		t.Fatalf("projection fingerprint = %q, %v", stored, err)
	}
	if got := h.ossGet(key); got.Code != 200 || !bytes.Equal(got.Body.Bytes(), raw) {
		t.Fatalf("OSS GET = %d, %d bytes", got.Code, got.Body.Len())
	}
	if got := h.get(0, "/library/"+id+"/download"); got.Code != 200 || !bytes.Equal(got.Body.Bytes(), raw) || !strings.Contains(got.Header().Get("Content-Disposition"), "Walden.epub") {
		t.Fatalf("download = %d", got.Code)
	}
	if page := h.get(0, "/library/"+id); page.Code != 200 || !strings.Contains(page.Body.String(), "/library/"+id+"/download") {
		t.Fatalf("book page = %d", page.Code)
	}
	// Bob sees none of it.
	for _, target := range []string{"/library/" + id, "/library/" + id + "/download"} {
		if got := h.get(1, target); got.Code != 404 {
			t.Fatalf("bob %s = %d", target, got.Code)
		}
	}
	if list := h.get(1, "/library"); strings.Contains(list.Body.String(), "Walden") {
		t.Fatal("bob's library lists alice's book")
	}
	// The same file again is the book already there.
	if again := h.upload(0, "Walden.epub", raw); again.Header().Get("Location") != "/library?notice=conflict" {
		t.Fatalf("duplicate upload = %s", again.Header().Get("Location"))
	}
	if bad := h.upload(0, "notes.exe", raw); bad.Header().Get("Location") != "/library?notice=invalid" {
		t.Fatalf("invalid upload = %s", bad.Header().Get("Location"))
	}
}

func TestUploadReadsEPUBMetadata(t *testing.T) {
	h := setup(t)
	raw := syntheticEPUB(t, "Synthetic Title", "Jane Austen", "Another Author")
	w := h.upload(0, "synthetic.epub", raw)
	if w.Code != 303 || !strings.HasPrefix(w.Header().Get("Location"), "/library/") {
		t.Fatalf("upload = %d %s", w.Code, w.Header().Get("Location"))
	}
	id := strings.TrimPrefix(w.Header().Get("Location"), "/library/")
	doc := h.revs.docs[uidA+"#"+id]
	if doc == nil || doc["title"] != "Synthetic Title" || doc["authors"] != "Jane Austen, Another Author" || doc["name"] != "synthetic.epub" {
		t.Fatalf("published record = %v", doc)
	}
	if b, err := h.books.Get(context.Background(), "alice", id); err != nil || b.Title != "Synthetic Title" || b.Author != "Jane Austen, Another Author" {
		t.Fatalf("library book = %+v, %v", b, err)
	}
	// The web library shows the metadata.
	if page := h.get(0, "/library"); !strings.Contains(page.Body.String(), "Synthetic Title") {
		t.Fatal("library page does not show the title")
	}
	// Non-EPUB and broken files keep the filename behaviour.
	for _, bad := range []struct {
		name string
		raw  []byte
	}{
		{"notes.txt", epub(300, 't')},
		{"broken.epub", epub(300, 'b')},
	} {
		w := h.upload(0, bad.name, bad.raw)
		if w.Code != 303 || !strings.HasPrefix(w.Header().Get("Location"), "/library/") {
			t.Fatalf("upload %s = %d %s", bad.name, w.Code, w.Header().Get("Location"))
		}
		id := strings.TrimPrefix(w.Header().Get("Location"), "/library/")
		b, err := h.books.Get(context.Background(), "alice", id)
		if err != nil || b.Title != strings.TrimSuffix(bad.name, path.Ext(bad.name)) || b.Author != "" {
			t.Fatalf("fallback %s = %+v, %v", bad.name, b, err)
		}
	}
}

func TestUploadAdoptsCloudRecord(t *testing.T) {
	h := setup(t)
	raw := epub(900, 'm')
	fp, _ := Fingerprint(bytes.NewReader(raw), int64(len(raw)))
	h.ingest("cloud1", map[string]any{"modeType": 4, "title": "Moby-Dick", "authors": "Herman Melville", "hashTag": fp, "size": len(raw), "fetchSource": 19, "status": 0, "readingStatus": 1, "progress": "40/100", "nativeAbsolutePath": "/sdcard/.ksync/NetDisk/WEBDAV/moby.epub"})
	h.ingest("hl1", map[string]any{"modeType": 1, "documentId": "cloud1", "quote": "Call me Ishmael.", "status": 0})
	id, err := h.books.Upload(context.Background(), "alice", "moby.epub", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	b, err := h.books.Get(context.Background(), "alice", id)
	if err != nil || b.Title != "Moby-Dick" || b.Status != "Reading" || b.Percent != 40 {
		t.Fatalf("adopted = %+v, %v", b, err)
	}
	if h.revs.docs[uidA+"#cloud1"]["status"] != float64(1) || h.revs.docs[uidA+"#hl1"]["documentId"] != id {
		t.Fatal("replaced record not retired or highlight not re-pointed")
	}
	// A book a tablet holds from its own storage is refused.
	other := epub(700, 'o')
	ofp, _ := Fingerprint(bytes.NewReader(other), int64(len(other)))
	h.ingest("local1", map[string]any{"modeType": 4, "title": "Local", "hashTag": ofp, "size": len(other), "fetchSource": 0, "status": 0, "nativeAbsolutePath": "/sdcard/Books/local.epub"})
	if _, err = h.books.Upload(context.Background(), "alice", "local.epub", bytes.NewReader(other)); err != ErrConflict {
		t.Fatalf("local duplicate = %v", err)
	}
}

func TestLibraryFiltersSortSearchShelvesPages(t *testing.T) {
	h := setup(t)
	for i := range 30 {
		status := []int{0, 1, 2}[i%3]
		h.ingest(fmt.Sprintf("b%02d", i), map[string]any{"modeType": 4, "title": fmt.Sprintf("Book %02d", i), "authors": []any{fmt.Sprintf("Author %c", 'Z'-i)},
			"hashTag": fmt.Sprintf("%032d", i), "size": 1000 + i, "fetchSource": 0, "status": 0, "readingStatus": status,
			"createdAt": 1000 + i, "lastAccess": 5000 - i, "nativeAbsolutePath": "/sdcard/Books/b.epub"})
	}
	h.ingest("gone", map[string]any{"modeType": 4, "title": "Removed book", "status": 1, "readingStatus": 0})
	h.ingest("fiction", map[string]any{"modeType": 3, "name": "Fiction", "status": 0})
	h.ingest("m1", map[string]any{"modeType": 5, "documentUniqueId": "b01", "libraryUniqueId": "fiction", "status": 0})
	h.ingest("m2", map[string]any{"modeType": 5, "documentUniqueId": "b04", "libraryUniqueId": "fiction", "status": 0})
	list := func(f Filter) Listing {
		t.Helper()
		l, err := h.books.List(context.Background(), "alice", f)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	all := list(Filter{})
	if all.Total != 30 || len(all.Books) != 24 || all.Pager.Pages != 2 || all.Books[0].Title != "Book 00" || all.Counts["reading"] != 10 {
		t.Fatalf("all = %d books, %d shown, %v, first %q", all.Total, len(all.Books), all.Counts, all.Books[0].Title)
	}
	if p2 := list(Filter{Page: 2}); len(p2.Books) != 6 {
		t.Fatalf("page 2 = %d", len(p2.Books))
	}
	if r := list(Filter{Status: "finished", Sort: "name"}); r.Total != 10 || r.Books[0].Title != "Book 02" || r.Books[0].Status != "Finished" {
		t.Fatalf("finished = %d %q", r.Total, r.Books[0].Title)
	}
	if r := list(Filter{Sort: "author"}); r.Books[0].Title != "Book 29" || r.Books[0].Author != "Author =" {
		t.Fatalf("author sort first = %q", r.Books[0].Title)
	}
	if r := list(Filter{Sort: "size"}); r.Books[0].Title != "Book 29" {
		t.Fatalf("size sort first = %q", r.Books[0].Title)
	}
	if r := list(Filter{Query: "author x"}); r.Total != 1 || r.Books[0].Title != "Book 02" {
		t.Fatalf("author search = %d", r.Total)
	}
	if r := list(Filter{Query: "book 1"}); r.Total != 10 {
		t.Fatalf("title search = %d", r.Total)
	}
	if r := list(Filter{Query: "%"}); r.Total != 0 {
		t.Fatalf("wildcard search = %d", r.Total)
	}
	if r := list(Filter{Shelf: "fiction"}); r.Total != 2 || len(r.Shelves) != 1 || r.Shelves[0].Count != 2 {
		t.Fatalf("shelf = %d, %+v", r.Total, r.Shelves)
	}
	if r := list(Filter{Shelf: "none", Status: "reading"}); r.Total != 8 {
		t.Fatalf("no shelf reading = %d", r.Total)
	}
	// Buttons up to eight shelves, a dropdown beyond.
	if body := h.get(0, "/library").Body.String(); strings.Contains(body, `<select class="select" id="library-shelf"`) || !strings.Contains(body, "Fiction") {
		t.Fatal("shelf buttons not shown")
	}
	for i := range 8 {
		h.ingest(fmt.Sprintf("s%d", i), map[string]any{"modeType": 3, "name": fmt.Sprintf("Shelf %d", i), "status": 0})
	}
	if body := h.get(0, "/library?status=reading").Body.String(); !strings.Contains(body, `id="library-shelf"`) || !strings.Contains(body, "1–10 of 10 books") {
		t.Fatal("many shelves not shown as a dropdown")
	}
	if strings.Contains(h.get(0, "/library").Body.String(), "Statistics") {
		t.Fatal("statistics view shown before it exists")
	}
	if list(Filter{}).Total != 30 || len(list(Filter{}).Books) == 0 {
		t.Fatal("removed book listed")
	}
	if r, _ := h.books.List(context.Background(), "bob", Filter{}); r.Total != 0 {
		t.Fatalf("bob sees %d books", r.Total)
	}
}

func TestMoveAndRemove(t *testing.T) {
	h := setup(t)
	h.ingest("book", map[string]any{"modeType": 4, "title": "Walden", "status": 0, "fetchSource": 0})
	h.ingest("fiction", map[string]any{"modeType": 3, "name": "Fiction", "status": 0})
	h.ingest("essays", map[string]any{"modeType": 3, "name": "Essays", "status": 0})
	for _, shelf := range []string{"fiction", "essays"} {
		if w := h.post(0, "/library/book", url.Values{"action": {"move"}, "shelf": {shelf}}); w.Code != 303 {
			t.Fatalf("move = %d", w.Code)
		}
		if b, _ := h.books.Get(context.Background(), "alice", "book"); b.Shelf != shelf {
			t.Fatalf("shelf = %q, want %q", b.Shelf, shelf)
		}
	}
	if ids, _ := h.books.memberships(context.Background(), "alice", "book"); len(ids) != 1 {
		t.Fatalf("memberships = %v", ids)
	}
	if w := h.post(1, "/library/book", url.Values{"action": {"remove"}}); w.Code != 404 {
		t.Fatalf("bob remove = %d", w.Code)
	}
	if w := h.post(0, "/library/book", url.Values{"action": {"remove"}}); w.Code != 303 {
		t.Fatalf("remove = %d", w.Code)
	}
	if h.revs.docs[uidA+"#book"]["status"] != float64(1) {
		t.Fatal("book not moved to the recycle bin")
	}
	if w := h.get(0, "/library/book"); w.Code != 404 {
		t.Fatalf("removed book page = %d", w.Code)
	}
}

func TestTabletUploadLandsOrForwards(t *testing.T) {
	h := setup(t)
	ctx := context.Background()
	raw := epub(800, 't')
	h.ingest("tab1", map[string]any{"modeType": 4, "title": "From tablet", "status": 0, "fetchSource": 0, "nativeAbsolutePath": "/sdcard/Books/tab.epub"})
	key := uidA + "/reader/tab1/book/tab.epub"
	if err := h.devices.PutObject(ctx, "alice", key, "application/epub+zip", raw); err != nil {
		t.Fatal(err)
	}
	if w := h.get(0, "/library/tab1/download"); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), raw) {
		t.Fatalf("tablet upload download = %d", w.Code)
	}
	var forwarded []string
	h.books.SetUploadForwarder(func(_ context.Context, userID, target, filename string, r io.Reader) error {
		b, _ := io.ReadAll(r)
		forwarded = append(forwarded, userID+" "+target+" "+filename+" "+fmt.Sprint(bytes.Equal(b, raw)))
		return nil
	})
	if _, err := h.db.Exec(`UPDATE users SET upload_target = 'grimmory' WHERE id = 'alice'`); err != nil {
		t.Fatal(err)
	}
	if err := h.devices.PutObject(ctx, "alice", key, "application/epub+zip", raw); err != nil {
		t.Fatal(err)
	}
	if _, err := h.books.Upload(ctx, "alice", "web.epub", bytes.NewReader(epub(600, 'q'))); err != nil {
		t.Fatal(err)
	}
	if len(forwarded) != 1 || forwarded[0] != "alice grimmory tab.epub true" {
		t.Fatalf("forwarded = %v", forwarded)
	}
}

func TestAnnotationsMarkdown(t *testing.T) {
	h := setup(t)
	h.ingest("w1", map[string]any{"modeType": 4, "title": "Walden", "authors": "Henry David Thoreau", "status": 0, "fetchSource": 0})
	const jan1, jan2 = 1767268800000, 1767355200000 // noon UTC
	h.ingest("hl1", map[string]any{"modeType": 1, "documentId": "w1", "quote": "I went to the woods.", "chapter": "Where I Lived", "pageNumber": 90, "createdAt": jan1, "status": 0})
	h.ingest("hl2", map[string]any{"modeType": 1, "documentId": "w1", "quote": "Simplify,\nsimplify.", "note": "Thoreau's motto.", "chapter": "Economy", "pageNumber": 12, "createdAt": jan2, "status": 0})
	h.ingest("bm1", map[string]any{"modeType": 2, "documentId": "w1", "title": "Economy", "pageNumber": 3, "createdAt": jan1, "status": 0})
	if page := h.get(0, "/library/w1").Body.String(); !strings.Contains(page, "/library/w1/annotations.md") {
		t.Fatal("book page has no annotations download")
	}
	got := h.get(0, "/library/w1/annotations.md")
	want := "# Walden\n\nHenry David Thoreau\n\n## Highlights\n\n" +
		"> Simplify,\n> simplify.\n\nThoreau's motto.\n\n*Economy · p. 12 · 2 Jan 2026*\n\n" +
		"> I went to the woods.\n\n*Where I Lived · p. 90 · 1 Jan 2026*\n\n" +
		"## Bookmarks\n\n- Economy · p. 3 · 1 Jan 2026\n"
	if got.Code != 200 || got.Body.String() != want || got.Header().Get("Content-Disposition") != `attachment; filename=Walden.md` {
		t.Fatalf("%d %q\n%s", got.Code, got.Header().Get("Content-Disposition"), got.Body.String())
	}
	if got := h.get(1, "/library/w1/annotations.md"); got.Code != 404 {
		t.Fatalf("bob: %d", got.Code)
	}
}

func TestCoverPreviews(t *testing.T) {
	h := setup(t)
	// Previews come from the server even when downloads redirect.
	h.devices.Objects = presigning{h.devices.Objects}
	h.books.server.Config.S3DownloadsRedirect = true
	id := "0123456789abcdef0123456789abcdef"
	h.ingest(id, map[string]any{"modeType": 4, "title": "Walden", "name": "Walden.epub", "type": "epub", "status": 0})
	put := func(raw []byte) string {
		t.Helper()
		if err := h.devices.PutObject(context.Background(), "alice", uidA+"/reader/"+id+"/thumbnail/a.png", "image/png", raw); err != nil {
			t.Fatal(err)
		}
		l, err := h.books.List(context.Background(), "alice", Filter{})
		if err != nil || len(l.Books) != 1 || l.Books[0].CoverURL == "" {
			t.Fatalf("listing %+v, %v", l.Books, err)
		}
		return l.Books[0].CoverURL
	}
	cover := func(shade uint8) []byte {
		img := image.NewGray(image.Rect(0, 0, 384, 512))
		img.Pix[0] = shade
		var out bytes.Buffer
		if err := png.Encode(&out, img); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	const long, short = "private, max-age=31536000, immutable", "private, no-cache"

	first := put(cover(1))
	if page := h.get(0, "/library/"+id); !strings.Contains(page.Body.String(), first+"&amp;size=large") {
		t.Fatalf("book page misses %s", first)
	}
	for _, c := range []struct {
		target, cache string
		width         int
	}{{first, long, 304}, {first + "&size=large", long, 384}, {"/library/" + id + "/cover", short, 304}, {"/library/" + id + "/cover?v=0", short, 304}} {
		w := h.get(0, c.target)
		cfg, format, err := image.DecodeConfig(w.Body)
		if w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" || format != "jpeg" || cfg.Width != c.width || w.Header().Get("Cache-Control") != c.cache {
			t.Fatalf("%s: %d %s %dpx %q, %v", c.target, w.Code, format, cfg.Width, w.Header().Get("Cache-Control"), err)
		}
		r := httptest.NewRequest("GET", c.target, nil)
		r.Header.Set("If-None-Match", w.Header().Get("ETag"))
		if again := h.do(0, r); again.Code != 304 || again.Body.Len() != 0 {
			t.Fatalf("%s revalidated: %d", c.target, again.Code)
		}
		if bob := h.get(1, c.target); bob.Code != 404 || strings.Contains(bob.Header().Get("Cache-Control"), "max-age") {
			t.Fatalf("bob: %d %q", bob.Code, bob.Header().Get("Cache-Control"))
		}
	}
	if kept, _ := filepath.Glob(filepath.Join(h.books.server.Config.DataDir, "cache", "thumbs", "alice", "*.jpg")); len(kept) != 2 {
		t.Fatalf("kept previews %v", kept)
	}

	second := put(cover(200))
	if second == first {
		t.Fatal("a new cover kept its URL")
	}
	if w := h.get(0, first); w.Code != 200 || w.Header().Get("Cache-Control") != short {
		t.Fatalf("stale URL: %d %q", w.Code, w.Header().Get("Cache-Control"))
	}

	broken := []byte("\x89PNG\r\n\x1a\nnot really")
	w := h.get(0, put(broken))
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), broken) || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("Cache-Control") != "private, max-age=300" || w.Header().Get("ETag") != "" {
		t.Fatalf("broken cover: %d %v", w.Code, w.Header())
	}
}
