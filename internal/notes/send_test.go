package notes

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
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
	"github.com/depau/floox/internal/page/fixturegen"
	"github.com/depau/floox/internal/replicator"
	"github.com/depau/floox/internal/store"
	"github.com/depau/floox/internal/web"
	"github.com/uptrace/bun"
)

// sending is a server with everything "Send to…" goes through, and three users.
type sending struct {
	*testing.T
	db      *bun.DB
	dir     string
	blobs   blob.Store
	journal *journal.Journal
	rep     *replicator.Replicator
	devices *device.Service
	books   *books.Service
	notes   *Service
	handler http.Handler
	cookies map[string]*http.Cookie
	csrf    map[string]string
}

var uids = map[string]string{"alice": "aaaa1111bbbb2222cccc3333", "bob": "dddd4444eeee5555ffff6666", "carol": "777788889999000011112222"}

func setupSending(t *testing.T) *sending {
	t.Helper()
	ctx, dir := t.Context(), t.TempDir()
	h := &sending{T: t, db: dbtest.Open(t), dir: dir, blobs: blob.NewLocal(filepath.Join(dir, "blobs")), cookies: map[string]*http.Cookie{}, csrf: map[string]string{}}
	sealer, err := config.LoadSealer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := &web.Server{DB: h.db, Config: config.Config{PublicURL: "https://floox.test", DataDir: dir}, Mux: http.NewServeMux()}
	h.journal = journal.New(h.db)
	h.rep = replicator.New(h.db, h.blobs, h.journal)
	h.journal.UseRevisions(h.rep)
	h.devices = &device.Service{DB: h.db, Objects: h.blobs}
	for id, uid := range uids {
		if _, err := h.db.Exec(`INSERT INTO users (id, email, name, is_admin, boox_uid, created_at, updated_at) VALUES (?, ?, ?, FALSE, ?, 1, 1)`, id, id+"@floox.test", "Reader "+id, uid); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		if err := srv.CreateSession(ctx, rec, &auth.User{ID: id}); err != nil {
			t.Fatal(err)
		}
		h.cookies[id] = rec.Result().Cookies()[0]
		h.csrf[id] = h.text(`SELECT csrf FROM sessions WHERE user_id = ?`, id)
	}
	h.notes = Register(srv, h.journal, h.devices, h.blobs, dir)
	t.Cleanup(h.notes.Close)
	h.books = books.Register(srv, h.journal, h.devices)
	h.notes.Books = h.books
	t.Cleanup(store.Register(srv, h.books, h.journal, h.devices, sealer).Close)
	h.handler = srv.Sessions(srv.Mux)
	return h
}

func (h *sending) text(query string, args ...any) (s string) {
	h.Helper()
	if err := h.db.QueryRow(query, args...).Scan(&s); err != nil {
		h.Fatal(err)
	}
	return s
}

func (h *sending) request(ctx context.Context, user, method, target string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(h.cookies[user])
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}

func (h *sending) get(user, target string) string {
	h.Helper()
	w := h.request(h.Context(), user, "GET", target, nil)
	if w.Code != 200 {
		h.Fatalf("GET %s: %d", target, w.Code)
	}
	return w.Body.String()
}

// send posts "Send to…" and returns the notice code of the page it leads to.
func (h *sending) send(ctx context.Context, from, target, to, as string) string {
	h.Helper()
	w := h.request(ctx, from, "POST", target, url.Values{"csrf": {h.csrf[from]}, "action": {"send"}, "as": {as}, "to": {to}})
	_, notice, ok := strings.Cut(w.Header().Get("Location"), "?notice=")
	if w.Code != 303 || !ok {
		h.Fatalf("send %s: %d %s", target, w.Code, w.Body)
	}
	return notice
}

// rows returns every row, of one user or of all ("").
func (h *sending) rows(user string) []string {
	h.Helper()
	var out []string
	for _, table := range dbtest.Tables(h.T, h.db) {
		if table == "opds_cache" || strings.HasPrefix(table, "bun_") {
			continue
		}
		rows, err := h.db.Query("SELECT * FROM ?", bun.Ident(table))
		if err != nil {
			h.Fatal(err)
		}
		columns, _ := rows.Columns()
		if user != "" && !slices.Contains(columns, "user_id") {
			rows.Close()
			continue
		}
		for rows.Next() {
			values, targets := make([]any, len(columns)), make([]any, len(columns))
			for i := range values {
				targets[i] = &values[i]
			}
			if err := rows.Scan(targets...); err != nil {
				h.Fatal(err)
			}
			line, mine := table, user == ""
			for i, v := range values {
				if raw, ok := v.([]byte); ok {
					v = string(raw)
				}
				line += fmt.Sprintf(" %s=%v", columns[i], v)
				mine = mine || columns[i] == "user_id" && v == user
			}
			if mine {
				out = append(out, line)
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			h.Fatal(err)
		}
	}
	slices.Sort(out)
	return out
}

func (h *sending) same(what string, before, after []string) {
	h.Helper()
	if !reflect.DeepEqual(before, after) {
		h.Fatalf("%s changed:\n%s\nto:\n%s", what, strings.Join(before, "\n"), strings.Join(after, "\n"))
	}
}

// clean fails if anything of a recipient names the sender's account.
func (h *sending) clean(recipient, sender string) {
	h.Helper()
	for _, row := range h.rows(recipient) {
		if strings.Contains(row, uids[sender]) || strings.Contains(row, journal.ClusterLang(uids[sender])) {
			h.Fatalf("%s's row names %s: %s", recipient, sender, row)
		}
	}
}

// oss downloads a key as the user's tablet does.
func (h *sending) oss(user, key string) *httptest.ResponseRecorder {
	h.Helper()
	if _, err := h.db.NewInsert().Model(&device.Device{ID: "tablet-" + user, UserID: user, Name: "Tablet", Account: user, CreatedAt: 1}).On("CONFLICT DO NOTHING").Exec(h.Context()); err != nil {
		h.Fatal(err)
	}
	grant := &device.Grant{ID: "access-" + user, DeviceID: "tablet-" + user, Kind: "oss", Secret: "secret", SecurityToken: "token", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	if _, err := h.db.NewInsert().Model(grant).On("CONFLICT DO NOTHING").Exec(h.Context()); err != nil {
		h.Fatal(err)
	}
	r := httptest.NewRequest("GET", (&url.URL{Path: "/" + key}).String(), nil)
	date := time.Now().UTC().Format(http.TimeFormat)
	r.Header.Set("Date", date)
	r.Header.Set("X-Oss-Security-Token", "token")
	mac := hmac.New(sha1.New, []byte("secret"))
	fmt.Fprintf(mac, "GET\n\n\n%s\nx-oss-security-token:token\n/%s/%s", date, device.Bucket(uids[user]), key)
	r.Header.Set("Authorization", "OSS access-"+user+":"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	w := httptest.NewRecorder()
	h.devices.ServeHTTP(w, r)
	return w
}

func (h *sending) downloads(user, key string, want []byte) {
	h.Helper()
	if w := h.oss(user, key); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), want) {
		h.Fatalf("%s downloads %s: %d, %d bytes", user, key, w.Code, w.Body.Len())
	}
}

// sweep runs the GC as if every blob were old.
func (h *sending) sweep() {
	h.Helper()
	old := time.Now().Add(-2 * time.Hour)
	if err := filepath.Walk(filepath.Join(h.dir, "blobs"), func(path string, _ os.FileInfo, err error) error {
		return errors.Join(err, os.Chtimes(path, old, old))
	}); err != nil {
		h.Fatal(err)
	}
	if _, err := h.devices.GCSweep(h.Context()); err != nil {
		h.Fatal(err)
	}
}

func (h *sending) purge(id string) {
	h.Helper()
	if err := auth.Purge(h.Context(), h.db, h.blobs, h.dir, nil, &auth.User{ID: id}); err != nil {
		h.Fatal(err)
	}
	h.sweep()
}

// only returns the user's one book.
func (h *sending) only(user string) books.Book {
	h.Helper()
	l, err := h.books.List(h.Context(), user, books.Filter{})
	if err != nil || len(l.Books) != 1 {
		h.Fatalf("%s's library: %+v, %v", user, l.Books, err)
	}
	return l.Books[0]
}

func (h *sending) empty(user string) {
	h.Helper()
	for _, row := range h.rows(user) {
		if !strings.HasPrefix(row, "sessions ") {
			h.Fatalf("%s got %s", user, row)
		}
	}
}

// commits counts the commit points that send a user's tablets for an item.
func (h *sending) commits(user, scope, item string, commitType float64) (n int) {
	h.Helper()
	var bodies []string
	if err := h.db.NewSelect().Table("revs").Column("body").Where("user_id = ? AND seq > 0", user).Scan(h.Context(), &bodies); err != nil {
		h.Fatal(err)
	}
	for _, raw := range bodies {
		var body map[string]any
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			h.Fatal(err)
		}
		if body["documentUniqueId"] == item && body["commitType"] == commitType && body["dbId"] == uids[user]+"-"+scope && body["user"] == uids[user] {
			n++
		}
	}
	return n
}

func (h *sending) upload(user string) (string, []byte) {
	h.Helper()
	raw := bytes.Repeat([]byte("synthetic book "), 300)
	id, err := h.books.Upload(h.Context(), user, "Walden.epub", bytes.NewReader(raw))
	if err != nil {
		h.Fatal(err)
	}
	return id, raw
}

func TestSendStoredBook(t *testing.T) {
	h := setupSending(t)
	ctx := t.Context()
	id, raw := h.upload("alice")
	root := uids["alice"] + "/reader/" + id
	if err := h.devices.PutObject(ctx, "alice", root+"/thumbnail/"+id+".png", "image/png", []byte("cover")); err != nil {
		t.Fatal(err)
	}
	for doc, body := range map[string]map[string]any{
		id:      {"title": "Walden", "authors": "Henry David Thoreau", "progress": "40/100", "readingStatus": 1},
		"shelf": {"uniqueId": "shelf", "modeType": 3, "name": "Private shelf", "status": 0},
		"mark":  {"uniqueId": "mark", "modeType": 1, "documentId": id, "quote": "Private highlight", "status": 0},
	} {
		if _, err := h.journal.Publish(ctx, "alice", uids["alice"]+"#"+doc, body, "READER_LIBRARY"); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.books.MoveToShelf(ctx, "alice", id, "shelf"); err != nil {
		t.Fatal(err)
	}
	page := h.get("alice", "/library/"+id)
	if !strings.Contains(page, "Send to…") || !strings.Contains(page, `name="to" value="bob" required>Reader bob</label>`) || strings.Contains(page, `name="to" value="alice"`) || strings.Contains(page, "@floox.test</label>") {
		t.Fatal("wrong list of people on the book page")
	}

	before, everything := h.rows("alice"), h.rows("")
	for _, to := range []string{"alice", "nobody", ""} {
		if got := h.send(ctx, "alice", "/library/"+id, to, ""); got != "person" {
			t.Fatalf("send to %q: %s", to, got)
		}
	}
	if w := h.request(ctx, "alice", "POST", "/library/"+id, url.Values{"action": {"send"}, "to": {"bob"}}); w.Code != 403 {
		t.Fatalf("without CSRF token: %d", w.Code)
	}
	if w := h.request(ctx, "carol", "POST", "/library/"+id, url.Values{"csrf": {h.csrf["carol"]}, "action": {"send"}, "to": {"bob"}}); w.Code != 404 {
		t.Fatalf("someone else's book: %d", w.Code)
	}
	h.same("the database", everything, h.rows(""))

	if got := h.send(ctx, "alice", "/library/"+id, "bob", ""); got != "sent" {
		t.Fatalf("send: %s", got)
	}
	h.same("the sender", before, h.rows("alice"))
	h.clean("bob", "alice")
	h.empty("carol")
	b := h.only("bob")
	if b.ID == id || b.Title != "Walden" || b.Author != "Henry David Thoreau" || b.Filename != "Walden.epub" || b.Percent != 0 || b.Status != "Unread" || b.Shelf != "" {
		t.Fatalf("received %+v", b)
	}
	key := uids["bob"] + "/reader/" + b.ID
	h.downloads("bob", key+"/book/"+b.ID+".epub", raw)
	h.downloads("bob", key+"/thumbnail/"+b.ID+".png", []byte("cover"))
	if n := h.commits("bob", "READER_LIBRARY", b.ID, 4); n != 1 {
		t.Fatalf("%d commit points", n)
	}
	if joined := strings.Join(h.rows("bob"), "\n"); strings.Contains(joined, "Private") {
		t.Fatal("highlights or shelves were sent")
	}
	if page := h.get("bob", "/library/"+b.ID); !strings.Contains(page, "Sent by Reader alice") {
		t.Fatal("the book page doesn't say who sent it")
	}
	if strings.Contains(h.get("alice", "/library/"+id), "Sent by") {
		t.Fatal("the sender's book says it was sent")
	}

	everything = h.rows("")
	if got := h.send(ctx, "alice", "/library/"+id, "bob", ""); got != "has" {
		t.Fatalf("second send: %s", got)
	}
	h.same("the database", everything, h.rows(""))
	if !strings.Contains(h.get("alice", "/library/"+id+"?notice=has"), "already have this book") {
		t.Fatal("no refusal message")
	}

	h.purge("alice")
	h.downloads("bob", key+"/book/"+b.ID+".epub", raw)
	h.downloads("bob", key+"/thumbnail/"+b.ID+".png", []byte("cover"))
	if got := h.send(ctx, "bob", "/library/"+b.ID, "alice", ""); got != "person" {
		t.Fatalf("send to a deleted user: %s", got)
	}
	h.purge("carol")
	if strings.Contains(h.get("bob", "/library/"+b.ID), "Send to…") {
		t.Fatal("offers to send with nobody else here")
	}
}

func TestSendExternalBook(t *testing.T) {
	h := setupSending(t)
	raw := bytes.Repeat([]byte("synthetic external book "), 300)
	var fetched atomic.Int32
	var during atomic.Pointer[func()]
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "reader" || p != "opds-secret" {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/walden.epub" {
			fetched.Add(1)
			if fn := during.Load(); fn != nil {
				(*fn)()
			}
			w.Write(raw)
			return
		}
		fmt.Fprint(w, `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom"><id>root</id><title>Books</title><entry><id>urn:walden</id><title>Walden</title><author><name>Henry David Thoreau</name></author><link rel="http://opds-spec.org/acquisition" type="application/epub+zip" href="/walden.epub"/></entry></feed>`)
	}))
	defer source.Close()
	form := url.Values{"csrf": {h.csrf["alice"]}, "action": {"save"}, "name": {"Private source"}, "opds_url": {source.URL + "/opds"}, "username": {"reader"}, "password": {"opds-secret"}, "in_store": {"on"}}
	if w := h.request(t.Context(), "alice", "POST", "/settings/sources", form); w.Code != 303 {
		t.Fatalf("source: %d", w.Code)
	}
	h.get("alice", "/store?full=1")
	entry := h.text(`SELECT id FROM store_entries`)
	if w := h.request(t.Context(), "alice", "POST", "/store/book/"+entry, url.Values{"csrf": {h.csrf["alice"]}, "format": {"0"}}); w.Code != 303 {
		t.Fatalf("add: %d", w.Code)
	}
	id := h.only("alice").ID
	before := h.rows("alice")

	// The first day the book comes from the copy made for the tablet.
	n := fetched.Load()
	if got := h.send(t.Context(), "alice", "/library/"+id, "carol", ""); got != "sent" || fetched.Load() != n {
		t.Fatalf("send from the copy: %s, fetched %d times", got, fetched.Load()-n)
	}
	if err := h.blobs.Delete(t.Context(), "store/"+id); err != nil {
		t.Fatal(err)
	}
	// Then from the source, even if the browser gives up meanwhile.
	ctx, cancel := context.WithCancel(t.Context())
	giveUp := func() { cancel() }
	during.Store(&giveUp)
	if got := h.send(ctx, "alice", "/library/"+id, "bob", ""); got != "sent" || fetched.Load() != n+1 {
		t.Fatalf("send from the source: %s, fetched %d times", got, fetched.Load()-n)
	}
	h.same("the sender", before, h.rows("alice"))

	everything := h.rows("")
	source.Close()
	if _, err := h.db.Exec(`INSERT INTO users (id, email, name, is_admin, boox_uid, created_at, updated_at) VALUES ('dave', 'dave@floox.test', 'Dave', FALSE, 'eeee', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if got := h.send(t.Context(), "alice", "/library/"+id, "dave", ""); got != "source" {
		t.Fatalf("send from a dead source: %s", got)
	}
	if _, err := h.db.Exec(`DELETE FROM users WHERE id = 'dave'`); err != nil {
		t.Fatal(err)
	}
	h.same("the database", everything, h.rows(""))

	form = url.Values{"csrf": {h.csrf["alice"]}, "action": {"delete"}, "id": {h.text(`SELECT id FROM sources`)}}
	if w := h.request(t.Context(), "alice", "POST", "/settings/sources", form); w.Code != 303 {
		t.Fatalf("delete source: %d", w.Code)
	}
	if got := h.send(t.Context(), "alice", "/library/"+id, "bob", ""); got != "nofile" {
		t.Fatalf("send without a source: %s", got)
	}
	h.sweep()
	for _, user := range []string{"bob", "carol"} {
		h.clean(user, "alice")
		b := h.only(user)
		if b.Title != "Walden" || b.Author != "Henry David Thoreau" {
			t.Fatalf("received %+v", b)
		}
		h.downloads(user, uids[user]+"/reader/"+b.ID+"/book/"+b.ID+".epub", raw)
		if joined := strings.Join(h.rows(user), "\n"); strings.Contains(joined, "external_books") || strings.Contains(joined, "127.0.0.1") {
			t.Fatal("the copy refers to the sender's source")
		}
	}
}

// notebook stores a synthetic notebook as alice's tablet does.
func (h *sending) notebook(seed int64, extra map[string]any) (string, map[string][]byte) {
	h.Helper()
	f := fixturegen.Notebook(seed, 2)
	var body map[string]any
	if err := json.Unmarshal(f.Metadata, &body); err != nil {
		h.Fatal(err)
	}
	maps.Copy(body, extra)
	id := body["uniqueId"].(string)
	f.Assets[id+".png"] = []byte("cover")
	for key, raw := range f.Assets {
		if err := h.devices.PutObject(h.Context(), "alice", uids["alice"]+"/note/"+id+"/"+key, "", raw); err != nil {
			h.Fatal(err)
		}
	}
	if _, err := h.journal.Publish(h.Context(), "alice", id, body, "NOTE_TREE"); err != nil {
		h.Fatal(err)
	}
	return id, f.Assets
}

func TestSendNotebookPDF(t *testing.T) {
	h := setupSending(t)
	id, _ := h.notebook(7, map[string]any{"title": "Plans #1 " + strings.Repeat("漢", 120)})
	before := h.rows("alice")
	if got := h.send(t.Context(), "alice", "/notes/"+id, "bob", "pdf"); got != "sent-pdf" {
		t.Fatalf("send: %s", got)
	}
	h.same("the sender", before, h.rows("alice"))
	h.clean("bob", "alice")
	h.empty("carol")
	b := h.only("bob")
	if b.Title != "Plans #1 "+strings.Repeat("漢", 120) || b.Format != "PDF" {
		t.Fatalf("received %+v", b)
	}
	h.purge("alice")
	key := uids["bob"] + "/reader/" + b.ID + "/book/" + b.ID + ".pdf"
	if w := h.oss("bob", key); w.Code != 200 || !bytes.HasPrefix(w.Body.Bytes(), []byte("%PDF-")) || int64(w.Body.Len()) != b.Size {
		t.Fatalf("download: %d, %d bytes", w.Code, w.Body.Len())
	}
	if n := h.commits("bob", "READER_LIBRARY", b.ID, 4); n != 1 {
		t.Fatalf("%d commit points", n)
	}
}

func TestSendNotebookCopy(t *testing.T) {
	h := setupSending(t)
	ctx := t.Context()
	id, files := h.notebook(7, map[string]any{"parentUniqueId": "private-folder", "favorite": 1, "notePointSize": 1234567890123,
		"association": map[string]any{"associationType": 1, "associationId": "private-book"}, "thumbnailRes": map[string]any{"type": 1, "value": "private-cover"},
		"source": "/user/" + uids["alice"] + "/" + journal.ClusterLang(uids["alice"])})
	if _, err := h.journal.Publish(ctx, "alice", "tag", map[string]any{"uniqueId": "tag", "modeType": 1, "documentId": id, "content": "private-tag"}, "NOTE_TREE"); err != nil {
		t.Fatal(err)
	}
	target := "/notes/" + id
	if page := h.get("alice", target); !strings.Contains(page, "Send editable copy") || !strings.Contains(page, `<option value="bob">`) {
		t.Fatal("the notebook page doesn't offer sending")
	}
	before, everything := h.rows("alice"), h.rows("")
	for _, as := range []string{"copy", "pdf"} {
		for _, to := range []string{"alice", "nobody"} {
			if got := h.send(ctx, "alice", target, to, as); got != "person" {
				t.Fatalf("%s to %s: %s", as, to, got)
			}
		}
		if w := h.request(ctx, "alice", "POST", target, url.Values{"as": {as}, "to": {"bob"}}); w.Code != 403 {
			t.Fatalf("%s without CSRF token: %d", as, w.Code)
		}
		if w := h.request(ctx, "carol", "POST", target, url.Values{"csrf": {h.csrf["carol"]}, "as": {as}, "to": {"bob"}}); w.Code != 404 {
			t.Fatalf("%s of someone else's notebook: %d", as, w.Code)
		}
	}
	h.same("the database", everything, h.rows(""))

	// Two clicks at once send one copy.
	var wg sync.WaitGroup
	results := make([]error, 4)
	for i := range results {
		wg.Go(func() { results[i] = h.notes.SendCopy(ctx, "alice", "bob", id) })
	}
	wg.Wait()
	sent := 0
	for _, err := range results {
		if err == nil {
			sent++
		} else if !errors.Is(err, errHad) {
			t.Fatal(err)
		}
	}
	if sent != 1 {
		t.Fatalf("sent %d copies", sent)
	}

	h.same("the sender", before, h.rows("alice"))
	h.clean("bob", "alice")
	h.empty("carol")
	record, err := h.rep.Current(ctx, "bob", id)
	if err != nil || record == nil {
		t.Fatalf("record: %v, %v", record, err)
	}
	if record["user"] != uids["bob"] || record["dbId"] != uids["bob"]+"-NOTE_TREE" || record["uniqueId"] != id || record["title"] != "Fixture Notebook 7" || fmt.Sprint(record["notePointSize"]) != "1234567890123" {
		t.Fatalf("record %v", record)
	}
	if joined := strings.Join(h.rows("bob"), "\n"); strings.Contains(joined, "private") || record["favorite"] != nil {
		t.Fatal("the folder, favourite, tags or links were sent")
	}
	if n := h.commits("bob", "NOTE_TREE", id, 1); n != 1 {
		t.Fatalf("%d commit points", n)
	}
	if objects, err := h.devices.List(ctx, "bob", uids["bob"]+"/note/"+id+"/"); err != nil || len(objects) != len(files) {
		t.Fatalf("%d of %d files: %v", len(objects), len(files), err)
	}
	if page := h.get("bob", target); !strings.Contains(page, "Sent by Reader alice") || !strings.Contains(page, "Page 1 of 2") {
		t.Fatal("the recipient's page is wrong")
	}

	everything = h.rows("")
	if got := h.send(ctx, "alice", target, "bob", "copy"); got != "had" {
		t.Fatalf("second copy: %s", got)
	}
	h.same("the database", everything, h.rows(""))

	// The recipient's edits stay with them.
	if _, err := h.journal.Publish(ctx, "bob", id, map[string]any{"title": "Bob's"}, "NOTE_TREE"); err != nil {
		t.Fatal(err)
	}
	h.same("the sender", before, h.rows("alice"))
	h.purge("alice")
	for key, raw := range files {
		h.downloads("bob", uids["bob"]+"/note/"+id+"/"+key, raw)
	}
}

func TestSendNotebookRefusals(t *testing.T) {
	h := setupSending(t)
	ctx := t.Context()
	refuse := func(what, id, want string) {
		t.Helper()
		everything := h.rows("")
		if got := h.send(ctx, "alice", "/notes/"+id, "bob", "copy"); got != want {
			t.Fatalf("%s: %s, want %s", what, got, want)
		}
		h.same("the database", everything, h.rows(""))
	}

	encrypted, _ := h.notebook(1, map[string]any{"encryption": map[string]any{"encryptionType": 1, "digest": "x"}})
	refuse("encrypted", encrypted, "encrypted")
	if got := h.send(ctx, "alice", "/notes/"+encrypted, "bob", "pdf"); got != "encrypted" {
		t.Fatalf("encrypted PDF: %s", got)
	}

	incomplete, files := h.notebook(2, nil)
	for key := range files {
		if strings.HasPrefix(key, "point/p2#") {
			if err := h.devices.Delete(ctx, "alice", uids["alice"]+"/note/"+incomplete+"/"+key); err != nil {
				t.Fatal(err)
			}
		}
	}
	refuse("missing strokes", incomplete, "incomplete")

	// The recipient has it, has it in the recycle bin, deleted it for good, or
	// still has files of it.
	for seed, had := range map[int64]func(id string) error{
		3: func(id string) error {
			_, err := h.journal.Publish(ctx, "bob", uids["bob"]+"#"+id, map[string]any{"uniqueId": id, "type": 1, "status": 1}, "NOTE_TREE")
			return err
		},
		4: func(id string) error {
			_, err := h.journal.Publish(ctx, "bob", id, map[string]any{"uniqueId": id, "type": 1, "status": 0}, "NOTE_TREE")
			return err
		},
		5: func(id string) error {
			return h.journal.Ingest(ctx, "bob", journal.Doc{DocID: id, Rev: "2-gone", Deleted: true})
		},
		6: func(id string) error {
			return h.devices.PutObject(ctx, "bob", uids["bob"]+"/note/"+id+"/shape/p1#old#1.zip", "", []byte("old"))
		},
	} {
		id, _ := h.notebook(seed, nil)
		if err := had(id); err != nil {
			t.Fatal(err)
		}
		refuse(fmt.Sprintf("had %d", seed), id, "had")
	}

	// Whatever step of publishing fails, nothing stays behind.
	id, _ := h.notebook(9, nil)
	for step := range 3 {
		h.journal.UseRevisions(&failing{Replicator: h.rep, after: step})
		refuse(fmt.Sprintf("failure at step %d", step), id, "failed")
		h.journal.UseRevisions(h.rep)
	}
	if got := h.send(ctx, "alice", "/notes/"+id, "bob", "copy"); got != "sent-copy" {
		t.Fatalf("after the failures: %s", got)
	}
}

// failing stores some revisions, then breaks.
type failing struct {
	*replicator.Replicator
	after int
}

func (f *failing) Put(ctx context.Context, userID string, doc map[string]any) (string, error) {
	if f.after--; f.after < 0 {
		return "", errors.New("synthetic failure")
	}
	return f.Replicator.Put(ctx, userID, doc)
}
