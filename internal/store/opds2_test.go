package store

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// lender is a synthetic OPDS 2.0 catalogue that mostly lends its books: the
// root shows a long list of loans before the list of all books, where two in
// ten are free. Search results link a document per book on another server.
type lender struct {
	*httptest.Server
	docs                   *httptest.Server
	feeds, books, busy, at atomic.Int32
	hang                   chan struct{} // when set, page 3 of the list waits for it
}

func newLender(t *testing.T) *lender {
	l := &lender{}
	const loan = `{"metadata": {"title": "Loan %s"}, "links": [{"rel": "http://opds-spec.org/acquisition/borrow", "href": "/lend", "type": "application/opds-publication+json"}]}`
	const epub = `{"rel": "http://opds-spec.org/acquisition/open-access", "href": "%s/files/%s.epub", "type": "application/epub+zip"}`
	page := func(w http.ResponseWriter, r *http.Request, pages int, book func(int) string) {
		n, _ := strconv.Atoi(r.URL.Query().Get("page"))
		n = max(n, 1)
		var items []string
		for i := range 10 {
			items = append(items, book(n*10+i))
		}
		next := ""
		if n < pages {
			next = fmt.Sprintf(`{"rel": "next", "href": "%s?page=%d", "type": "application/opds+json"}`, r.URL.Path, n+1)
		}
		fmt.Fprintf(w, `{"metadata": {"title": "List"}, "links": [%s], "publications": [%s]}`, next, strings.Join(items, ","))
	}
	file := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/epub+zip")
		_, _ = io.WriteString(w, "PK"+strings.Repeat(r.URL.Path, 300))
	}
	l.docs = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/files/") {
			file(w, r)
			return
		}
		l.books.Add(1)
		busy := l.busy.Add(1)
		defer l.busy.Add(-1)
		l.at.Store(max(l.at.Load(), busy))
		time.Sleep(5 * time.Millisecond)
		id := strings.TrimPrefix(r.URL.Path, "/doc/")
		link := fmt.Sprintf(epub, l.docs.URL, id)
		if id == "3" {
			link = `{"rel": "http://opds-spec.org/acquisition/open-access", "href": "/read", "type": "text/html"}`
		}
		fmt.Fprintf(w, `{"metadata": {"title": "The found: %s", "publisher": "Free Press", "published": "1901"}, "links": [%s]}`, id, link)
	}))
	l.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.feeds.Add(1)
		w.Header().Set("Content-Type", "application/opds+json")
		if strings.HasPrefix(r.URL.Path, "/files/") {
			file(w, r)
			return
		}
		switch r.URL.Path {
		case "/opds":
			fmt.Fprint(w, `{"metadata": {"title": "Lender"},
				"links": [{"rel": "search", "href": "/search{?query}", "type": "application/opds+json", "templated": true}],
				"navigation": [{"title": "All", "href": "/all", "type": "application/opds+json"}],
				"groups": [{"metadata": {"title": "Loans"}, "links": [{"rel": "self", "href": "/loans", "type": "application/opds+json"}], "publications": [`+fmt.Sprintf(loan, "of the day")+`]}]}`)
		case "/loans":
			page(w, r, 30, func(i int) string { return fmt.Sprintf(loan, strconv.Itoa(i)) })
		case "/all":
			if l.hang != nil && r.URL.Query().Get("page") == "3" {
				<-l.hang
				return
			}
			page(w, r, 30, func(i int) string {
				if i%5 > 0 {
					return fmt.Sprintf(loan, strconv.Itoa(i))
				}
				return fmt.Sprintf(`{"metadata": {"title": "Free %[1]d.", "identifier": "urn:free:%[1]d"}, "links": [`+epub+`]}`, i, "", strconv.Itoa(i))
			})
		case "/search":
			var items []string
			offer := ""
			if r.URL.Query().Get("query") == "promised" {
				offer = `, "properties": {"edition": {"offer": {"rel": "http://opds-spec.org/acquisition/open-access"}}}`
			}
			for i := range 9 {
				items = append(items, fmt.Sprintf(`{"metadata": {"title": "Found %[1]d", "author": "Author %[1]d"}, "links": [{"rel": "self", "href": "/work/%[1]d", "type": "application/opds-publication+json"}, {"rel": "alternate", "href": "%[2]s/doc/%[1]d", "type": "application/opds-publication+json"%[3]s}]}`, i, l.docs.URL, offer))
			}
			fmt.Fprintf(w, `{"metadata": {"title": "Results"}, "links": [], "publications": [%s]}`, strings.Join(items, ","))
		}
	}))
	t.Cleanup(l.docs.Close)
	t.Cleanup(l.Server.Close)
	return l
}

func (h *harness) addLender(l *lender) {
	h.t.Helper()
	if _, err := h.store.DB.Exec(`INSERT INTO catalogues (id, name, url, username, password_enc, created_at) VALUES ('len', 'Lender', ?, '', '', 1)`, l.URL+"/opds"); err != nil {
		h.t.Fatal(err)
	}
}

func TestStoreFillsPagesFromALender(t *testing.T) {
	h := setup(t)
	l := newLender(t)
	h.addLender(l)
	total := 0
	for i, want := range []int{24, 24, 12} {
		page := i + 1
		body := h.do("GET", fmt.Sprintf("/store?full=1&page=%d", page), nil, h.cookie).Body.String()
		books := strings.Count(body, `href="/store/book/`)
		if next := strings.Contains(body, `rel="next"`); books != want || next != (page < 3) || strings.Contains(body, "Loan") || strings.Contains(body, "Could not reach") {
			t.Errorf("page %d: %d books, next=%v", page, books, next)
		}
		total += books
		// The root, 13 pages with the free books, and one of loans.
		if feeds := l.feeds.Load(); page == 1 && feeds != 15 {
			t.Errorf("the first page took %d feeds, want 15", feeds)
		}
	}
	if feeds := l.feeds.Load(); total != 60 || feeds > 61 {
		t.Errorf("%d books from %d feeds", total, feeds)
	}
}

func TestStoreBookDocuments(t *testing.T) {
	h := setup(t)
	l := newLender(t)
	h.addLender(l)
	body := h.do("GET", "/store?q=x&fragment=1", nil, h.cookie).Body.String()
	if strings.Count(body, "<h3>Found") != 9 || !strings.Contains(body, "data-details-url") || l.books.Load() != 0 {
		t.Fatalf("cards took %d documents: %s", l.books.Load(), body)
	}
	body = h.do("GET", "/store?q=x&fragment=1&details=1", nil, h.cookie).Body.String()
	if strings.Count(body, "<h3>Found") != 8 || strings.Contains(body, "Found 3") || strings.Count(body, "EPUB") != 8 || strings.Contains(body, "skeleton") || l.at.Load() > 4 {
		t.Fatalf("%d documents at once: %s", l.at.Load(), body)
	}
	id := entryID("len", l.URL+"/work/2")
	fetched := l.books.Load()
	body = h.do("GET", "/store/book/"+id, nil, h.cookie).Body.String()
	if !strings.Contains(body, "Found 2") || !strings.Contains(body, "Author 2") || !strings.Contains(body, "Free Press") || !strings.Contains(body, "Add to library") || l.books.Load() != fetched {
		t.Fatalf("book page: %s", body)
	}
	if h.do("GET", "/store/book/"+id+"?refresh=1", nil, h.cookie); l.books.Load() != fetched+1 {
		t.Errorf("refresh read %d documents", l.books.Load()-fetched)
	}
	if w := h.do("POST", "/store/book/"+id, url.Values{"csrf": {h.csrf}, "format": {"0"}}, h.cookie); w.Code != 303 {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	var b ExternalBook
	if err := h.store.DB.NewSelect().Model(&b).Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, _, _, ok, err := h.store.OpenExternal(t.Context(), h.userID, b.OssKey)
	if err != nil || !ok || b.Format != "EPUB" || b.Title != "Found 2" {
		t.Fatalf("%+v: %v", b, err)
	}
	defer r.Close()
	if file, _ := io.ReadAll(r); !strings.HasPrefix(string(file), "PK") {
		t.Errorf("tablet got %.20q", file)
	}
}

// openlibrary.org says in its lists which books are free.
func TestStoreTrustsPromisedBooks(t *testing.T) {
	h := setup(t)
	l := newLender(t)
	h.addLender(l)
	body := h.do("GET", "/store?q=promised&full=1", nil, h.cookie).Body.String()
	if strings.Count(body, "<h3>Found") != 9 || strings.Contains(body, "skeleton") || strings.Contains(body, "data-details-url") || l.books.Load() != 0 {
		t.Fatalf("list read %d documents: %s", l.books.Load(), body)
	}
	for i, want := range map[int]string{2: "Add to library", 3: "This book has no file to download."} {
		if body = h.do("GET", "/store/book/"+entryID("len", fmt.Sprintf("%s/work/%d", l.URL, i)), nil, h.cookie).Body.String(); !strings.Contains(body, want) {
			t.Errorf("book %d: want %q in %s", i, want, body)
		}
	}
	body = h.do("GET", "/store?q=promised&full=1", nil, h.cookie).Body.String()
	if strings.Count(body, "<h3>Found") != 8 || strings.Contains(body, "Found 3") || strings.Count(body, "EPUB") != 1 || l.books.Load() != 2 {
		t.Errorf("list after opening two books, %d documents: %s", l.books.Load(), body)
	}
}

func TestStoreOutOfTimeIsNotTheEnd(t *testing.T) {
	defer func(d time.Duration) { feedTimeout = d }(feedTimeout)
	feedTimeout = 200 * time.Millisecond
	h := setup(t)
	l := newLender(t)
	l.hang = make(chan struct{})
	t.Cleanup(func() { close(l.hang) })
	h.addLender(l)
	body := h.within(10*time.Second, "/store?full=1").Body.String()
	if books := strings.Count(body, `href="/store/book/`); books != 4 || !strings.Contains(body, `rel="next"`) || !strings.Contains(body, "Could not reach Lender") {
		t.Errorf("%d books: %s", books, body)
	}
}

func TestMirrorJSONSource(t *testing.T) {
	h := setup(t)
	l := newLender(t)
	src := Source{ID: "own", UserID: h.userID, Name: "Own", OpdsURL: l.URL + "/search?query=promised", InLibrary: true}
	if _, err := h.store.DB.NewInsert().Model(&src).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := h.store.MirrorSource(t.Context(), src.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := h.store.DB.NewSelect().Model((*ExternalBook)(nil)).Count(t.Context()); err != nil || n != 8 {
		t.Fatalf("%d books, want 8: %v", n, err)
	}
}

func TestAddRefusesAWebPage(t *testing.T) {
	h := setup(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/opds" {
			fmt.Fprint(w, `{"metadata": {"title": "x"}, "publications": [{"metadata": {"title": "Behind a login", "identifier": "urn:b"}, "links": [{"rel": "http://opds-spec.org/acquisition/open-access", "href": "/b.epub", "type": "application/epub+zip"}]}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "\n<!DOCTYPE html><title>Sign in</title>")
	}))
	defer srv.Close()
	if _, err := h.store.DB.Exec(`INSERT INTO catalogues (id, name, url, username, password_enc, created_at) VALUES ('c', 'C', ?, '', '', 1)`, srv.URL+"/opds"); err != nil {
		t.Fatal(err)
	}
	h.do("GET", "/store?full=1", nil, h.cookie)
	w := h.do("POST", "/store/book/"+entryID("c", "urn:b"), url.Values{"csrf": {h.csrf}, "format": {"0"}}, h.cookie)
	if w.Code != 502 || !strings.Contains(w.Body.String(), "Could not add this book") {
		t.Errorf("add = %d", w.Code)
	}
}
