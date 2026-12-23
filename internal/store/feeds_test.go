package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/depau/floox/internal/opds"
	"github.com/depau/floox/internal/web"
)

// gutenberg is a synthetic catalogue shaped like gutenberg.org: search
// results and the popular list link one feed per book, and each book feed
// holds two editions. Book feeds wait for open to be closed.
type gutenberg struct {
	*httptest.Server
	requests, books atomic.Int32
	open            chan struct{}
}

func newGutenberg(t *testing.T) *gutenberg {
	g := &gutenberg{open: make(chan struct{})}
	listing := func(w http.ResponseWriter, ids ...int) {
		var entries string
		for _, id := range ids {
			entries += fmt.Sprintf(`<entry><id>%[1]s/book/%[2]d</id><title>Book %[2]d</title><content type="text">Author %[2]d</content><link type="application/atom+xml;profile=opds-catalog" rel="subsection" href="/book/%[2]d"/><link type="image/png" rel="http://opds-spec.org/image/thumbnail" href="data:image/png;base64,AAAA"/></entry>`, g.URL, id)
		}
		fmt.Fprintf(w, acquisition, "list", entries)
	}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.requests.Add(1)
		switch {
		case r.URL.Path == "/opds":
			fmt.Fprintf(w, acquisition, "root", `<link rel="search" type="application/opensearchdescription+xml" href="/osd.xml"/><entry><id>popular</id><title>Popular</title><link type="application/atom+xml;profile=opds-catalog" rel="subsection" href="/search?sort=downloads"/></entry>`)
		case r.URL.Path == "/osd.xml":
			fmt.Fprint(w, `<OpenSearchDescription xmlns="http://a9.com/-/spec/opensearch/1.1/"><Url type="application/atom+xml" template="/search?q={searchTerms}"/></OpenSearchDescription>`)
		case r.URL.Path == "/search" && r.URL.Query().Get("q") != "":
			listing(w, 1, 2, 3)
		case r.URL.Path == "/search":
			listing(w, 4, 5)
		case strings.HasPrefix(r.URL.Path, "/book/"):
			g.books.Add(1)
			<-g.open
			id := strings.TrimPrefix(r.URL.Path, "/book/")
			edition := func(kind string) string {
				return fmt.Sprintf(`<entry><title>Book %[1]s</title><author><name>Author %[1]s</name></author><dc:language>en</dc:language><published>1854-01-01</published><link rel="http://opds-spec.org/image" type="image/jpeg" href="/covers/%[1]s.jpg"/><link rel="http://opds-spec.org/acquisition" type="application/epub+zip" href="/files/%[1]s.%[2]s.epub"/></entry>`, id, kind)
			}
			fmt.Fprintf(w, acquisition, "book", edition("images")+edition("noimages"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.Close)
	return g
}

func (h *harness) addCatalogue(g *gutenberg) string {
	if _, err := h.store.DB.Exec(`INSERT INTO catalogues (id, name, url, username, password_enc, created_at) VALUES ('pg', 'Gutenberg', ?, '', '', 1)`, g.URL+"/opds"); err != nil {
		h.t.Fatal(err)
	}
	return "pg"
}

// within runs the request in the background and fails when it takes longer than d.
func (h *harness) within(d time.Duration, target string) *httptest.ResponseRecorder {
	h.t.Helper()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- h.do("GET", target, nil, h.cookie) }()
	select {
	case w := <-done:
		return w
	case <-time.After(d):
		h.t.Fatalf("%s did not answer within %v", target, d)
		return nil
	}
}

func TestStoreShowsCardsBeforeBookFeeds(t *testing.T) {
	h := setup(t)
	g := newGutenberg(t)
	cat := h.addCatalogue(g)
	w := h.within(5*time.Second, "/store?q=walden&fragment=1")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "Book 1") || !strings.Contains(body, "Author 1") || strings.Count(body, "skeleton-line") != 6 || !strings.Contains(body, `data-details-url="/store?q=walden&amp;fragment=1&amp;details=1"`) {
		t.Fatalf("first fragment = %d %s", w.Code, body)
	}
	if strings.Contains(body, "data:image") || strings.Contains(body, "EPUB") {
		t.Fatalf("stub shows details it cannot know yet: %s", body)
	}
	stub := entryID(cat, g.URL+"/book/1")
	if !strings.Contains(body, "/store/book/"+stub) {
		t.Fatalf("stub card links elsewhere than %s: %s", stub, body)
	}
	close(g.open)
	w = h.within(5*time.Second, "/store?q=walden&fragment=1&details=1")
	body = w.Body.String()
	if strings.Contains(body, "skeleton") || strings.Count(body, "EPUB") != 3 || !strings.Contains(body, "1854 · English") || !strings.Contains(body, "/store/book/"+stub) || strings.Contains(body, "data-details-url") {
		t.Fatalf("details fragment = %s", body)
	}
	_, e, _, err := h.store.cached(context.Background(), h.userID, stub)
	if err != nil || len(e.Acquisitions) != 2 || e.ID != g.URL+"/book/1" {
		t.Fatalf("stub row not completed with both editions: %+v %v", e, err)
	}
	// Book feeds are cached now: the first fragment is already complete.
	before := g.books.Load()
	if body = h.do("GET", "/store?q=walden&fragment=1", nil, h.cookie).Body.String(); strings.Contains(body, "skeleton") || g.books.Load() != before {
		t.Fatalf("cached first fragment fetched %d book feeds: %s", g.books.Load()-before, body)
	}
}

func TestStallTransport(t *testing.T) {
	const wait = 300 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/silent" {
			<-r.Context().Done()
			return
		}
		for range 6 { // twice as long as wait in all
			fmt.Fprint(w, "x")
			w.(http.Flusher).Flush()
			time.Sleep(wait / 3)
		}
		if r.URL.Path == "/stalls" {
			<-r.Context().Done()
		}
	}))
	t.Cleanup(srv.Close)
	client := &http.Client{Transport: stallTransport{http.DefaultTransport, wait}}
	for path, stalls := range map[string]bool{"/steady": false, "/stalls": true, "/silent": true} {
		resp, err := client.Get(srv.URL + path)
		var body []byte
		if err == nil {
			body, err = io.ReadAll(resp.Body)
			resp.Body.Close()
		}
		if errors.Is(err, errStalled) != stalls || !stalls && (err != nil || len(body) != 6) {
			t.Errorf("%s: %q, %v", path, body, err)
		}
	}
}

func TestAddOutlivesTheRequest(t *testing.T) {
	h := setup(t)
	src := h.addSource(newCatalog(t), nil)
	h.do("GET", "/store?full=1", nil, h.cookie)
	r := httptest.NewRequest("POST", "/store/book/"+entryID(src.ID, "urn:walden"), strings.NewReader(url.Values{"csrf": {h.csrf}, "format": {"0"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetPathValue("id", entryID(src.ID, "urn:walden"))
	r.AddCookie(h.cookie)
	h.handler = web.Gzip((&web.Server{DB: h.store.DB, Mux: http.NewServeMux()}).Sessions(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		cancel() // the browser is gone
		h.store.addBook(w, r.WithContext(ctx))
	})))
	h.handler.ServeHTTP(httptest.NewRecorder(), r)
	if n, err := h.store.DB.NewSelect().Model((*ExternalBook)(nil)).Count(t.Context()); err != nil || n != 1 {
		t.Fatalf("books added after the browser left: %d %v", n, err)
	}
}

// A root feed may have no entries and link its sections itself.
func TestWalkFollowsFeedSections(t *testing.T) {
	const sections = `<link rel="search" type="application/opensearchdescription+xml" href="/osd.xml"/><link rel="subsection" type="application/atom+xml;profile=opds-catalog;kind=acquisition" title="Popular" href="/popular"/>`
	book := func(id string) string {
		return `<entry><id>` + id + `</id><title>` + id + `</title><link rel="http://opds-spec.org/acquisition" type="application/epub+zip" href="/files/` + id + `.epub"/></entry>`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/opds":
			fmt.Fprintf(w, acquisition, "root", sections)
		case "/osd.xml":
			fmt.Fprint(w, `<OpenSearchDescription xmlns="http://a9.com/-/spec/opensearch/1.1/"><Url type="application/atom+xml" template="/search?q={searchTerms}"/></OpenSearchDescription>`)
		case "/search":
			fmt.Fprintf(w, acquisition, "results", sections+book("match"))
		case "/popular": // links back to itself
			fmt.Fprintf(w, acquisition, "popular", sections+book("popular-1")+book("popular-2"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	for query, want := range map[string]string{"": "popular-1 popular-2", "x": "match"} {
		var got []string
		err := walk(t.Context(), opds.New(srv.URL+"/opds", "", ""), query, false, func(e opds.Entry) (bool, error) {
			got = append(got, e.Title)
			return true, nil
		})
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("query %q: got %q, want %q (%v)", query, got, want, err)
		}
	}
}

func TestStoreBookPageCompletesStub(t *testing.T) {
	h := setup(t)
	g := newGutenberg(t)
	cat := h.addCatalogue(g)
	go func() { time.Sleep(50 * time.Millisecond); close(g.open) }()
	h.do("GET", "/store?q=walden&fragment=1", nil, h.cookie)
	if n := g.books.Load(); n != 0 {
		t.Fatalf("first fragment fetched %d book feeds", n)
	}
	w := h.do("GET", "/store/book/"+entryID(cat, g.URL+"/book/2"), nil, h.cookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Add to library") || !strings.Contains(w.Body.String(), "Author 2") || g.books.Load() != 1 {
		t.Fatalf("stub book page = %d, %d book feeds: %s", w.Code, g.books.Load(), w.Body)
	}
}

func TestStoreRefreshBypassesCacheOncePerInterval(t *testing.T) {
	h := setup(t)
	g := newGutenberg(t)
	close(g.open)
	h.addCatalogue(g)
	h.do("GET", "/store?q=walden&full=1", nil, h.cookie)
	cached := g.requests.Load()
	if h.do("GET", "/store?q=walden&full=1", nil, h.cookie); g.requests.Load() != cached {
		t.Fatalf("cached load made %d requests", g.requests.Load()-cached)
	}
	shell := h.do("GET", "/store?q=walden&refresh=1", nil, h.cookie).Body.String()
	if !strings.Contains(shell, `data-fragment-url="/store?q=walden&amp;fragment=1&amp;details=1&amp;refresh=1"`) || !strings.Contains(shell, `href="/store?q=walden&amp;refresh=1">Refresh</a>`) {
		t.Fatalf("refresh shell = %s", shell)
	}
	if g.requests.Load() != cached {
		t.Fatal("the shell fetched feeds")
	}
	if w := h.do("GET", "/store?q=walden&fragment=1&details=1&refresh=1", nil, h.cookie); w.Code != 200 || g.requests.Load() <= cached {
		t.Fatalf("refresh = %d, requests %d -> %d", w.Code, cached, g.requests.Load())
	}
	refreshed := g.requests.Load()
	if w := h.do("GET", "/store?q=walden&full=1&refresh=1", nil, h.cookie); w.Code != 200 || !strings.Contains(w.Body.String(), "Book 1") || g.requests.Load() != refreshed {
		t.Fatalf("second refresh within %v made %d requests", refreshEvery, g.requests.Load()-refreshed)
	}
}

func TestWarmFillsLandingPage(t *testing.T) {
	h := setup(t)
	g := newGutenberg(t)
	close(g.open)
	cat := h.addCatalogue(g)
	if err := h.store.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g.books.Load() != 2 {
		t.Fatalf("warming fetched %d book feeds, want the landing page's 2", g.books.Load())
	}
	warmed := g.requests.Load()
	w := h.do("GET", "/store?fragment=1", nil, h.cookie)
	if body := w.Body.String(); !strings.Contains(body, "Book 4") || !strings.Contains(body, "Book 5") || strings.Contains(body, "skeleton") || g.requests.Load() != warmed {
		t.Fatalf("landing after warming made %d requests: %s", g.requests.Load()-warmed, body)
	}
	if _, e, _, err := h.store.cached(context.Background(), h.userID, entryID(cat, g.URL+"/book/4")); err != nil || len(e.Acquisitions) == 0 {
		t.Fatalf("warmed entry = %+v %v", e, err)
	}
}

// A page may need several slow feeds; only one that stays silent is given up on.
func TestStoreWaitsPerFeed(t *testing.T) {
	defer func(d time.Duration) { feedTimeout = d }(feedTimeout)
	feedTimeout = time.Second
	for _, hang := range []bool{false, true} {
		t.Run(fmt.Sprintf("hang=%v", hang), func(t *testing.T) {
			h := setup(t)
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := 1
				fmt.Sscanf(r.URL.Path, "/opds/%d", &n)
				if hang && n == 2 {
					<-release
					return
				}
				time.Sleep(400 * time.Millisecond)
				body := fmt.Sprintf(`<link rel="next" type="application/atom+xml" href="/opds/%d"/>`, n+1)
				for i := range 8 {
					body += fmt.Sprintf(`<entry><id>b%[1]d-%[2]d</id><title>Book %[1]d-%[2]d</title><link rel="http://opds-spec.org/acquisition" type="application/epub+zip" href="/files/%[1]d-%[2]d.epub"/></entry>`, n, i)
				}
				fmt.Fprintf(w, acquisition, "list", body)
			}))
			t.Cleanup(srv.Close)
			t.Cleanup(func() { close(release) })
			if _, err := h.store.DB.Exec(`INSERT INTO catalogues (id, name, url, username, password_enc, created_at) VALUES ('slow', 'Slow books', ?, '', '', 1)`, srv.URL+"/opds"); err != nil {
				t.Fatal(err)
			}
			body := h.within(10*time.Second, "/store?fragment=1&details=1").Body.String()
			books, failed, next := strings.Count(body, `href="/store/book/`), strings.Contains(body, "Could not reach Slow books"), strings.Contains(body, `rel="next"`)
			if hang {
				if books < 8 || !failed {
					t.Fatalf("silent feed: books=%d failed=%v", books, failed)
				}
			} else if books < perPage || failed || !next {
				t.Fatalf("slow feeds: books=%d failed=%v next=%v", books, failed, next)
			}
		})
	}
}
