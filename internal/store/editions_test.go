package store

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/depau/floox/internal/opds"
	"github.com/depau/floox/internal/web"
)

// newEditions serves one feed: "Walden" in six entries of six files each, the
// original first, and "Single" in one entry. A file's bytes are its path.
func newEditions(t *testing.T) string {
	types := []string{"application/epub+zip", "application/x-mobipocket-ebook", "application/pdf", "text/plain", "application/x-fictionbook+xml", "text/html"}
	entry := func(id, title, year, publisher string) string {
		links := ""
		for i, mime := range types {
			name := fmt.Sprintf("%s · 2.72 MB · English · %s · %s", formatOf(mime), year, publisher)
			if i > 0 {
				name = fmt.Sprintf("%s, converted from EPUB · %s · %s", formatOf(mime), year, publisher)
			}
			links += fmt.Sprintf(`<link rel="http://opds-spec.org/acquisition" type="%s" title="%s" href="/files/%s/%d"/>`, mime, name, id, i)
		}
		return fmt.Sprintf(`<entry><id>urn:%s</id><title>%s</title><author><name>Thoreau</name></author><dc:language>en</dc:language><dc:publisher>%s</dc:publisher><published>%s-01-01</published>%s</entry>`, id, title, publisher, year, links)
	}
	entries := entry("single", "Single", "1990", "Only Press")
	for i := range 6 {
		entries += entry(fmt.Sprintf("w%d", i+1), "Walden", fmt.Sprint(1981+i), fmt.Sprintf("Press %d", i+1))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/opds" {
			fmt.Fprintf(w, acquisition, "root", entries)
			return
		}
		fmt.Fprint(w, r.URL.Path)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func formatOf(mime string) string {
	return map[string]string{"application/epub+zip": "EPUB", "application/x-mobipocket-ebook": "MOBI", "application/pdf": "PDF", "text/plain": "TXT", "application/x-fictionbook+xml": "FB2", "text/html": "HTML"}[mime]
}

// setupEditions lists the feed of newEditions in the Store and returns the
// IDs of its two books.
func setupEditions(t *testing.T) (h *harness, base, walden, single string) {
	h = setup(t)
	base = newEditions(t)
	if _, err := h.store.DB.Exec(`INSERT INTO catalogues (id, name, url, username, password_enc, created_at) VALUES ('cat', 'Catalogue', ?, '', '', 1)`, base+"/opds"); err != nil {
		t.Fatal(err)
	}
	if w := h.do("GET", "/store?full=1", nil, h.cookie); strings.Count(w.Body.String(), "<h3>") != 2 {
		t.Fatalf("store = %s", w.Body)
	}
	return h, base, entryID("cat", "urn:w1"), entryID("cat", "urn:single")
}

func (h *harness) add(target, format string) {
	h.t.Helper()
	if w := h.do("POST", target, url.Values{"csrf": {h.csrf}, "format": {format}}, h.cookie); w.Code != 303 {
		h.t.Fatalf("add %s = %d %s", format, w.Code, w.Body)
	}
}

// files returns what the tablet downloads for each added book, oldest first.
func (h *harness) files() (out []string) {
	h.t.Helper()
	var rows []ExternalBook
	if err := h.store.DB.NewSelect().Model(&rows).Order("added_at").Scan(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	for _, b := range rows {
		r, err := h.devices.Open(context.Background(), h.userID, b.OssKey)
		if err != nil {
			h.t.Fatal(err)
		}
		raw, _ := io.ReadAll(r)
		r.Close()
		out = append(out, string(raw))
	}
	return out
}

func expect(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(body, s) {
			t.Fatalf("missing %q in %s", s, body)
		}
	}
}

func TestBookPageShowsOneEditionAtATime(t *testing.T) {
	h, _, walden, single := setupEditions(t)
	page := h.do("GET", "/store/book/"+walden, nil, h.cookie).Body.String()
	if strings.Count(page, "<option") != 6 || strings.Count(page, "#editions") != 6 {
		t.Fatalf("first edition = %s", page)
	}
	expect(t, page,
		`edition=1#editions" aria-current="true"><span>Press 1 · 1981 · EPUB</span>`,
		`edition=6#editions"><span>Press 6 · 1986 · EPUB</span>`,
		`<select class="select" name="format"><option value="0">EPUB · 2.72 MB · English · 1981 · Press 1</option><option value="1">MOBI, converted from EPUB`,
		`<dd>Press 1</dd>`)
	page = h.do("GET", "/store/book/"+walden+"?edition=3", nil, h.cookie).Body.String()
	expect(t, page, `name="format"><option value="12">EPUB · 2.72 MB · English · 1983`, `<dd>Press 3</dd>`, `<dd>1 January 1983</dd>`, `?edition=3">`)
	for _, bad := range []string{"0", "7", "x"} {
		expect(t, h.do("GET", "/store/book/"+walden+"?edition="+bad, nil, h.cookie).Body.String(), `<option value="0">`)
	}

	page = h.do("GET", "/store/book/"+single+"?edition=2", nil, h.cookie).Body.String()
	if strings.Contains(page, "ditions") || strings.Contains(page, "edition=") || strings.Count(page, "<option") != 6 {
		t.Fatalf("a book with one edition shows a choice: %s", page)
	}
	expect(t, page, `action="/store/book/`+single+`">`, `<option value="0">EPUB · 2.72 MB`, `<dd>Only Press</dd>`)
}

func TestTabletSwitchesEditionsWithLinks(t *testing.T) {
	h, _, walden, _ := setupEditions(t)
	now := time.Now().UnixMilli()
	if _, err := h.store.DB.Exec(`INSERT INTO devices (id, user_id, name, mac, account, login_hash, companion_hash, bearer_hash, created_at, last_seen_at) VALUES ('dev1', ?, 'Tablet', 'aa', 'acct', 'x', 'x', 'z', ?, ?)`, h.userID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec(`INSERT INTO store_sessions (token_hash, device_id, csrf, expires_at) VALUES (?, 'dev1', 'c', ?)`, web.TokenHash("tok"), now+60_000); err != nil {
		t.Fatal(err)
	}
	session := &http.Cookie{Name: "floox_store", Value: "tok"}
	page := h.do("GET", "/store/t/book/"+walden+"?edition=2", nil, session).Body.String()
	expect(t, page, "theme-eink", `<a href="/store/t/book/`+walden+`?edition=3#editions">`, `<option value="6">`)
	if w := h.do("POST", "/store/t/book/"+walden+"?edition=2", url.Values{"csrf": {"c"}, "format": {"6"}}, session); w.Code != 303 {
		t.Fatalf("add = %d %s", w.Code, w.Body)
	}
	expect(t, h.do("GET", "/store/t/added/"+walden, nil, session).Body.String(), `edition=2#editions" aria-current="true"`, "Added ")
}

func TestAddSameFormatOfTwoEditions(t *testing.T) {
	h, _, walden, _ := setupEditions(t)
	post := "/store/book/" + walden
	h.add(post, "6")
	page := h.do("GET", "/store/added/"+walden, nil, h.cookie).Body.String()
	expect(t, page, `edition=2#editions" aria-current="true"`, `<span class="meta">In library</span>`, "Added ")
	if strings.Contains(page, "Add to library") {
		t.Fatal("the added edition can be added again")
	}
	expect(t, h.do("GET", post+"?edition=1", nil, h.cookie).Body.String(), "Add to library")
	time.Sleep(2 * time.Millisecond) // added_at orders the books
	h.add(post, "0")
	time.Sleep(2 * time.Millisecond)
	h.add(post, "12")
	// Adding any of them again changes nothing.
	for _, format := range []string{"0", "6", "12"} {
		h.add(post, format)
	}
	if got, want := h.files(), []string{"/files/w2/0", "/files/w1/0", "/files/w3/0"}; !slices.Equal(got, want) {
		t.Fatalf("files = %q, want %q", got, want)
	}
	expect(t, h.do("GET", "/store?full=1", nil, h.cookie).Body.String(), "In library")
	// A book removed from the library can be added again from the same edition.
	var docID string
	if err := h.store.DB.NewRaw("SELECT doc_id FROM docs WHERE doc_id LIKE '%#' || (SELECT doc_id FROM external_books ORDER BY added_at DESC LIMIT 1)").Scan(context.Background(), &docID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.journal.Publish(context.Background(), h.userID, docID, map[string]any{"status": 1}, "READER_LIBRARY"); err != nil {
		t.Fatal(err)
	}
	h.add(post, "12")
	var live int
	if err := h.store.DB.NewRaw("SELECT count(*) FROM docs WHERE doc_id LIKE '%#%' AND status = '0'").Scan(context.Background(), &live); err != nil || live != 3 {
		t.Fatalf("library records = %d %v", live, err)
	}
	if got := h.files(); len(got) != 3 || got[2] != "/files/w3/0" {
		t.Fatalf("after adding again: %q", got)
	}
}

func TestMirrorKeepsAChosenEdition(t *testing.T) {
	h := setup(t)
	base := newEditions(t)
	if _, err := h.store.DB.Exec(`INSERT INTO sources (id, user_id, name, opds_url, username, password_enc, in_library, in_store, kosync_enabled, kosync_url, kosync_username, kosync_password_enc, created_at) VALUES ('src', ?, 'S', ?, '', '', ?, ?, ?, '', '', '', 1)`, h.userID, base+"/opds", false, true, false); err != nil {
		t.Fatal(err)
	}
	h.do("GET", "/store?full=1", nil, h.cookie)
	h.add("/store/book/"+entryID("src", "urn:w1"), "6")
	// Only now, or the mirror that runs at startup could add the first edition before.
	if _, err := h.store.DB.Exec(`UPDATE sources SET in_library = ?`, true); err != nil {
		t.Fatal(err)
	}
	if err := h.store.MirrorSource(context.Background(), "src"); err != nil {
		t.Fatal(err)
	}
	got := h.files()
	slices.Sort(got)
	if want := []string{"/files/single/0", "/files/w2/0"}; !slices.Equal(got, want) {
		t.Fatalf("files = %q, want %q", got, want)
	}
}

// Entries cached and books added by the version that had no editions.
func TestBooksFromBeforeEditions(t *testing.T) {
	h, base, walden, _ := setupEditions(t)
	ctx := context.Background()
	row, e, _, err := h.store.cached(ctx, h.userID, walden)
	if err != nil {
		t.Fatal(err)
	}
	// The older version reads the new metadata as it did its own.
	var old struct {
		ID, Publisher string
		Acquisitions  []struct{ Href string }
	}
	if err := json.Unmarshal([]byte(row.Metadata), &old); err != nil || old.ID != "urn:w1" || old.Publisher != "Press 1" || len(old.Acquisitions) != 36 || old.Acquisitions[6].Href != base+"/files/w2/0" {
		t.Fatalf("metadata = %+v %v", old, err)
	}

	h.add("/store/book/"+walden, "6")
	// Its row was keyed by the merged entry, whatever edition the file was from.
	var b ExternalBook
	if err := h.store.DB.NewSelect().Model(&b).Scan(ctx); err != nil || b.OpdsID != "urn:w1" || b.ID != entryID(h.userID+"cat", "urn:w1\x00EPUB") {
		t.Fatalf("row = %+v %v", b, err)
	}
	expect(t, h.do("GET", "/store/book/"+walden, nil, h.cookie).Body.String(), `edition=2#editions" aria-current="true"`)

	e.Editions = nil
	raw, _ := json.Marshal(e)
	if strings.Contains(string(raw), "Editions") {
		t.Fatalf("a book with one edition stores them: %s", raw)
	}
	if _, err := h.store.DB.Exec("UPDATE store_entries SET metadata = ? WHERE id = ?", string(raw), walden); err != nil {
		t.Fatal(err)
	}
	page := h.do("GET", "/store/book/"+walden, nil, h.cookie).Body.String()
	expect(t, page, "In library")
	if strings.Contains(page, "#editions") || strings.Count(page, `<span class="block">`) != 36 {
		t.Fatalf("old metadata = %s", page)
	}
	h.add("/store/book/"+walden, "13")
	if got := h.files(); len(got) != 2 || !slices.Contains(got, "/files/w3/1") {
		t.Fatalf("files = %q", got)
	}

	// The source moved its files: the old book is still the first of its format.
	if _, err := h.store.DB.Exec("UPDATE external_books SET download_url = 'https://old.test/' || id"); err != nil {
		t.Fatal(err)
	}
	h.add("/store/book/"+walden, "0")
	if got := h.files(); len(got) != 2 {
		t.Fatalf("moved book added twice: %q", got)
	}
}

func TestEditionLabels(t *testing.T) {
	type ed struct {
		publisher, year, title string
		size                   int64
	}
	for _, c := range []struct {
		name string
		eds  []ed
		want []string
	}{
		{"year", []ed{{"P", "1985", "EPUB", 0}, {"P", "1990", "EPUB", 0}}, []string{"P · 1985 · EPUB", "P · 1990 · EPUB"}},
		{"title that repeats the publisher", []ed{{"P", "1985", "EPUB · 1 MB · 1985 · P", 0}, {"P", "1985", "EPUB · 2 MB · 1985 · P", 0}, {"Q", "1985", "x", 0}}, []string{"EPUB · 1 MB · 1985 · P", "EPUB · 2 MB · 1985 · P", "Q · 1985 · EPUB"}},
		{"same formats twice", []ed{{"", "1854", "EPUB3 (E-readers)", 9}, {"", "1854", "EPUB (no images)", 9}}, []string{"EPUB3 (E-readers)", "EPUB (no images)"}},
		{"size", []ed{{"", "", "", 2 << 20}, {"", "", "", 3 << 20}}, []string{"2.0 MB · EPUB", "3.0 MB · EPUB"}},
		{"one without details", []ed{{"P", "", "EPUB", 0}, {"", "", "EPUB", 0}}, []string{"P · EPUB", "EPUB"}},
		{"nothing", []ed{{}, {}}, []string{"Edition 1 · EPUB", "Edition 2 · EPUB"}},
	} {
		var e opds.Entry
		for i, d := range c.eds {
			published, _ := time.Parse("2006", d.year)
			e.Editions = append(e.Editions, opds.Edition{Files: 2, Publisher: d.publisher, Published: published})
			e.Acquisitions = append(e.Acquisitions, opds.Acquisition{Format: "EPUB", Title: d.title, Size: d.size, Href: fmt.Sprint(i)}, opds.Acquisition{Format: "MOBI"})
		}
		if got := editionLabels(e); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
