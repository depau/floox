package opds

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixtureServer serves files from testdata with optional Basic auth checking,
// recording every request.
type fixtureServer struct {
	*httptest.Server
	requests []string
	username string
	password string
}

func serveFixtures(t *testing.T, username, password string) *fixtureServer {
	t.Helper()
	fs := &fixtureServer{username: username, password: password}
	fs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fs.requests = append(fs.requests, r.Method+" "+r.URL.Path)
		if fs.username != "" {
			user, pass, ok := r.BasicAuth()
			if !ok || user != fs.username || pass != fs.password {
				w.Header().Set("WWW-Authenticate", `Basic realm="opds"`)
				w.WriteHeader(401)
				return
			}
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		switch name {
		case "":
			name = "nav.xml"
		case "opensearch.xml":
			name = "opensearch.xml"
		case "opds/search":
			if r.URL.Query().Get("page") == "2" {
				name = "search-page2.xml"
			} else {
				name = "search.xml"
			}
		case "opds/new.xml":
			name = "search.xml" // reuse: any acquisition feed
		case "download/1.epub", "download/2.pdf", "download/3.txt", "relative.epub":
			w.Header().Set("Content-Type", "application/epub+zip")
			fmt.Fprintf(w, "bytes of %s", filepath.Base(name))
			return
		default:
			if strings.HasPrefix(name, "covers/") {
				w.Header().Set("Content-Type", "image/jpeg")
				io.WriteString(w, "jpeg")
				return
			}
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/atom+xml;profile=opds-catalog")
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Errorf("fixture %s: %v", name, err)
			w.WriteHeader(500)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(fs.Close)
	return fs
}

func mustFeed(t *testing.T, data []byte) *Feed {
	t.Helper()
	var rf rawFeed
	if err := xml.Unmarshal(data, &rf); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return parseFeedAbs("http://example.test/opds/root.xml", rf)
}

// parseFeedAbs parses an already-decoded feed against a string base URL.
func parseFeedAbs(base string, rf rawFeed) *Feed {
	b, err := url.Parse(base)
	if err != nil {
		panic(err)
	}
	f, err := parseFeed(b, rf)
	if err != nil {
		panic(err)
	}
	return f
}

func TestParseSyntheticSearchFeed(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "search.xml"))
	if err != nil {
		t.Fatal(err)
	}
	f := mustFeed(t, b)
	if got, want := f.Title, "Search: wolf"; got != want {
		t.Errorf("title = %q", got)
	}
	if f.TotalResults != 2 {
		t.Errorf("totalResults = %d", f.TotalResults)
	}
	if f.NextURL != "http://example.test/opds/search?query=wolf&page=2" {
		t.Errorf("next = %q", f.NextURL)
	}
	if len(f.Entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(f.Entries))
	}

	book1 := f.Entries[0]
	if book1.Title != "The Weir of Hermiston" {
		t.Errorf("title = %q", book1.Title)
	}
	if len(book1.Authors) != 2 || book1.Authors[0] != "Robert Louis Stevenson" || book1.Authors[1] != "Illustrator Doe" {
		t.Errorf("authors = %q", book1.Authors)
	}
	if book1.Series != "Stevenson romances" {
		t.Errorf("series = %q", book1.Series)
	}
	if book1.SeriesIndex != 3.5 {
		t.Errorf("series index = %v", book1.SeriesIndex)
	}
	if book1.Publisher != "Chatto & Windus" {
		t.Errorf("publisher = %q", book1.Publisher)
	}
	if book1.Language != "en" {
		t.Errorf("language = %q", book1.Language)
	}
	if !book1.Published.Equal(mustTime("1896-01-01T00:00:00Z")) {
		t.Errorf("published = %v", book1.Published)
	}
	if book1.Pages != 288 {
		t.Errorf("pages = %d", book1.Pages)
	}
	if book1.ISBN != "9780141439460" {
		t.Errorf("isbn = %q", book1.ISBN)
	}
	if len(book1.Subjects) != 2 || book1.Subjects[0] != "Fiction" {
		t.Errorf("subjects = %q", book1.Subjects)
	}
	if book1.Summary != "An unfinished novel." {
		t.Errorf("summary = %q", book1.Summary)
	}
	if book1.Cover != "http://example.test/covers/1.jpg" {
		t.Errorf("cover = %q", book1.Cover)
	}
	if book1.Thumbnail != "http://example.test/covers/1-small.jpg" {
		t.Errorf("thumbnail = %q", book1.Thumbnail)
	}
	if len(book1.Acquisitions) != 2 {
		t.Fatalf("acquisitions = %d", len(book1.Acquisitions))
	}
	a := book1.Acquisitions[0]
	if a.Format != "EPUB" || a.Type != "application/epub+zip" {
		t.Errorf("acq[0] = %+v", a)
	}
	if a.Size != 390266 {
		t.Errorf("size = %d", a.Size)
	}
	if a.Href != "http://example.test/download/1.epub" {
		t.Errorf("href = %q", a.Href)
	}
	if got := book1.Acquisitions[1].Format; got != "MOBI" {
		t.Errorf("acq[1] format = %q", got)
	}

	book2 := f.Entries[1]
	// dcterms:extent is non-numeric ("400 pages") and schema:numberOfPages is
	// not a number either: pages fall back to 0.
	if book2.Pages != 0 {
		t.Errorf("book2 pages = %d, want 0 (non-numeric extents ignored)", book2.Pages)
	}
	// summary wins, content holds the longer text.
	if book2.Summary != "Kimball O'Hara's journeys." {
		t.Errorf("summary = %q", book2.Summary)
	}
	if got := book2.Acquisitions[0].Format; got != "PDF" {
		t.Errorf("pdf format = %q", got)
	}
	if got := book2.Acquisitions[0].Size; got != 0 {
		t.Errorf("missing length should be 0, got %d", got)
	}

	book3 := f.Entries[2]
	if book3.ContentXHTML == "" || book3.Summary != "" {
		t.Errorf("xhtml content: %+v", book3)
	}
	if book3.Acquisitions[0].Format != "TXT" {
		t.Errorf("txt format = %q", book3.Acquisitions[0].Format)
	}
}

func TestParseRelativeAcquisitionAndBelongsTo(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "search-page2.xml"))
	if err != nil {
		t.Fatal(err)
	}
	f := mustFeed(t, b)
	if len(f.Entries) != 1 {
		t.Fatalf("entries = %d", len(f.Entries))
	}
	e := f.Entries[0]
	// belongsToCollection in the https://calibre-ebook.com namespace, with a
	// relative href resolved against the feed's base URL.
	if e.Series != "The Second Series" {
		t.Errorf("series = %q", e.Series)
	}
	if e.Acquisitions[0].Href != "http://example.test/opds/relative.epub" {
		t.Errorf("href = %q", e.Acquisitions[0].Href)
	}
}

func TestParseNavigationFeed(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "nav.xml"))
	if err != nil {
		t.Fatal(err)
	}
	f := mustFeed(t, b)
	if got, want := f.Title, "Floox Test Catalog"; got != want {
		t.Errorf("title = %q", got)
	}
	if f.SearchURL != "http://example.test/opensearch.xml" {
		t.Errorf("search = %q", f.SearchURL)
	}
	if len(f.Entries) != 2 {
		t.Fatalf("entries = %d", len(f.Entries))
	}
	for i, want := range []string{"http://example.test/opds/new.xml", "http://example.test/opds/authors.xml"} {
		if nav := f.Entries[i].Navigation; len(nav) != 1 || nav[0].Href != want {
			t.Errorf("entry %d navigation = %+v, want %s", i, nav, want)
		}
	}
}

func TestGetFeedFollowsNextPage(t *testing.T) {
	srv := serveFixtures(t, "", "")
	c := New(srv.URL, "", "")
	ctx := context.Background()
	f, err := c.GetFeed(ctx, srv.URL+"/opds/search?query=wolf")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Entries) != 3 {
		t.Fatalf("page 1 entries = %d", len(f.Entries))
	}
	f2, err := c.Next(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if f2 == nil {
		t.Fatal("expected a second page")
	}
	if len(f2.Entries) != 1 || f2.Entries[0].Title != "The Belonging Collection" {
		t.Errorf("page 2 = %+v", f2.Entries)
	}
	if f2.NextURL != "" {
		t.Errorf("page 2 should be last, has next %q", f2.NextURL)
	}
	f3, err := c.Next(ctx, f2)
	if err != nil || f3 != nil {
		t.Errorf("Next on last page = %v, %v", f3, err)
	}
}

func TestBasicAuthSent(t *testing.T) {
	srv := serveFixtures(t, "alice", "secret")
	c := New(srv.URL, "alice", "secret")
	// The fixture server answers 401 for anything but the exact header, so
	// a successful root fetch proves the header was sent.
	if _, err := c.Root(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(srv.requests) == 0 || !strings.HasSuffix(srv.requests[0], "/") {
		t.Errorf("requests = %v", srv.requests)
	}

	// Wrong credentials are refused by the server.
	c2 := New(srv.URL, "alice", "wrong")
	if _, err := c2.Root(context.Background()); err == nil {
		t.Fatal("expected an auth error")
	}
}

func TestSearchTemplateAndSearch(t *testing.T) {
	srv := serveFixtures(t, "", "")
	c := New(srv.URL, "", "")
	ctx := context.Background()

	u, err := c.SearchTemplate(ctx, "wolf & co")
	if err != nil {
		t.Fatal(err)
	}
	// {searchTerms} is percent-escaped; the optional {count?} parameter
	// OpenSearch allows stays empty.
	want := srv.URL + "/opds/search?query=" + escape("wolf & co")
	if u != want {
		t.Errorf("template = %q, want %q", u, want)
	}

	f, err := c.Search(ctx, "wolf")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Entries) != 3 {
		t.Errorf("search entries = %d", len(f.Entries))
	}
}

func TestSearchDescriptionBeforeTemplate(t *testing.T) {
	f := mustFeed(t, []byte(`<feed xmlns="http://www.w3.org/2005/Atom"><id>x</id><title>x</title>
<link rel="search" type="application/opensearchdescription+xml" href="/opds/search.xml"/>
<link rel="search" type="application/atom+xml" href="/opds/catalog?q={searchTerms}"/></feed>`))
	if !strings.HasSuffix(f.SearchURL, "/opds/search.xml") {
		t.Fatalf("search = %q", f.SearchURL)
	}
}

func TestSearchTemplateHTMLFallback(t *testing.T) {
	// A description with only an HTML template still yields a usable URL.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			io.WriteString(w, `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom"><id>x</id><title>t</title>
<link rel="search" type="application/opensearchdescription+xml" href="/osd.xml"/></feed>`)
		case "/osd.xml":
			io.WriteString(w, `<?xml version="1.0"?><OpenSearchDescription xmlns="http://a9.com/-/spec/opensearch/1.1/">
<Url type="text/html" template="/html?q={searchTerms}"/></OpenSearchDescription>`)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "", "")
	u, err := c.SearchTemplate(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}
	if u != srv.URL+"/html?q=x" {
		t.Errorf("template = %q", u)
	}
}

func TestSearchKnownTemplateWhenDescriptionMissing(t *testing.T) {
	// gutenberg.org: the root lives at a path with a trailing slash and
	// declares an OpenSearch description that answers 404.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ebooks.opds/":
			io.WriteString(w, `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom"><id>x</id><title>t</title>
<link rel="search" type="application/opensearchdescription+xml" href="/osd.xml"/></feed>`)
		case "/search.opds/":
			io.WriteString(w, `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom"><id>s</id><title>`+r.URL.Query().Get("query")+`</title></feed>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	knownSearch[host] = srv.URL + "/search.opds/?query={searchTerms}"
	defer delete(knownSearch, host)
	f, err := New(srv.URL+"/ebooks.opds/", "", "").Search(context.Background(), "thoreau")
	if err != nil {
		t.Fatal(err)
	}
	if f.Title != "thoreau" {
		t.Errorf("search feed title = %q", f.Title)
	}
}

func TestGutenbergSearchFixture(t *testing.T) {
	// A real recorded Project Gutenberg search response for "thoreau"
	// (public-domain metadata), fetched 2026-12-21.
	b, err := os.ReadFile(filepath.Join("testdata", "gutenberg-search-thoreau.opds"))
	if err != nil {
		t.Fatal(err)
	}
	f := parseFeedAbs("https://www.gutenberg.org/ebooks/search.opds/?query=thoreau", mustRawFeed(t, b))
	if len(f.Entries) == 0 {
		t.Fatal("no entries parsed")
	}
	var walden *Entry
	for i := range f.Entries {
		if strings.Contains(f.Entries[i].Title, "Walden, and On The Duty Of Civil Disobedience") {
			walden = &f.Entries[i]
			break
		}
	}
	if walden == nil {
		t.Fatalf("Walden not found among %d entries: %v", len(f.Entries), titles(f.Entries))
	}
	// Search-result entries carry no structured author and no acquisition
	// links: the author is the plain-text content ("Henry David Thoreau"),
	// and the book's own feed (see TestGutenbergDetailFixture) holds the
	// full metadata. The cover is an inline data: URI, kept as-is.
	if len(walden.Authors) != 0 {
		t.Errorf("search entry authors = %q, want none", walden.Authors)
	}
	if walden.Summary != "Henry David Thoreau" {
		t.Errorf("content = %q, want the author line", walden.Summary)
	}
	if walden.Thumbnail == "" || !strings.HasPrefix(walden.Thumbnail, "data:image/png;base64,") {
		t.Errorf("thumbnail = %.40q…, want the data URI kept", walden.Thumbnail)
	}
	if walden.ID != "https://www.gutenberg.org/ebooks/205.opds" {
		t.Errorf("id = %q", walden.ID)
	}
	// Pagination is declared with start_index.
	if f.NextURL == "" {
		t.Error("no next page")
	}
	if !strings.Contains(f.NextURL, "start_index=26") {
		t.Errorf("next = %q", f.NextURL)
	}
}

func TestGutenbergDetailFixture(t *testing.T) {
	// A real recorded Project Gutenberg per-book feed for Walden (ebook
	// 205), fetched 2026-12-21.
	b, err := os.ReadFile(filepath.Join("testdata", "gutenberg-205.opds"))
	if err != nil {
		t.Fatal(err)
	}
	f := parseFeedAbs("https://www.gutenberg.org/ebooks/205.opds", mustRawFeed(t, b))
	if len(f.Entries) == 0 {
		t.Fatal("no entries")
	}
	var walden *Entry
	for i := range f.Entries {
		if f.Entries[i].ID == "urn:gutenberg:205:2" {
			walden = &f.Entries[i]
			break
		}
	}
	if walden == nil {
		t.Fatalf("entry 205:2 not found among %v", titles(f.Entries))
	}
	if len(walden.Authors) != 1 || walden.Authors[0] != "Thoreau, Henry David" {
		t.Errorf("authors = %q", walden.Authors)
	}
	if walden.Language != "en" {
		t.Errorf("language = %q", walden.Language)
	}
	if !strings.Contains(strings.Join(walden.Subjects, "; "), "Civil disobedience") {
		t.Errorf("subjects = %q", walden.Subjects)
	}
	if !walden.Published.Equal(mustTime("1995-01-01T00:00:00Z")) {
		t.Errorf("published = %v", walden.Published)
	}
	if walden.Cover != "https://www.gutenberg.org/cache/epub/205/pg205.cover.medium.jpg" {
		t.Errorf("cover = %q", walden.Cover)
	}
	if walden.Thumbnail != "https://www.gutenberg.org/cache/epub/205/pg205.cover.small.jpg" {
		t.Errorf("thumbnail = %q", walden.Thumbnail)
	}
	if len(walden.Acquisitions) != 2 {
		t.Fatalf("acquisitions = %d, want 2", len(walden.Acquisitions))
	}
	a := walden.Acquisitions[0]
	if a.Format != "EPUB" || a.Size != 390266 {
		t.Errorf("acq[0] = %+v", a)
	}
	if a.Href != "https://www.gutenberg.org/ebooks/205.epub.noimages" {
		t.Errorf("href = %q", a.Href)
	}
	if walden.ISBN != "" {
		t.Errorf("isbn = %q, want empty", walden.ISBN)
	}
}

func mustRawFeed(t *testing.T, b []byte) rawFeed {
	t.Helper()
	var rf rawFeed
	dec := xml.NewDecoder(strings.NewReader(string(b)))
	dec.Strict = false
	if err := dec.Decode(&rf); err != nil {
		t.Fatalf("decode gutenberg: %v", err)
	}
	return rf
}

func titles(es []Entry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Title
	}
	return out
}

func TestDownload(t *testing.T) {
	srv := serveFixtures(t, "alice", "secret")
	c := New(srv.URL, "alice", "secret")
	dr, err := c.Download(context.Background(), srv.URL+"/download/1.epub")
	if err != nil {
		t.Fatal(err)
	}
	defer dr.Body.Close()
	body, err := io.ReadAll(dr.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "1.epub") {
		t.Errorf("body = %q", body)
	}
	if dr.ContentType != "application/epub+zip" {
		t.Errorf("content type = %q", dr.ContentType)
	}
}

func TestDownloadServerError(t *testing.T) {
	srv := serveFixtures(t, "", "")
	c := New(srv.URL, "", "")
	if _, err := c.Download(context.Background(), srv.URL+"/nope"); err == nil {
		t.Fatal("expected 404 error")
	}
}

// Catalogues put keys in the query or, like Kavita, in the path; errors end up in the log.
func TestErrorsHoldNoKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/feed") {
			fmt.Fprint(w, "not a feed")
			return
		}
		http.Error(w, "no answer for "+r.URL.RequestURI(), http.StatusBadGateway)
	}))
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	for _, base := range []string{srv.URL + "/opds/sEcret", srv.URL + "/opds/sEcret/feed", gone.URL + "/opds/sEcret", "http://[sEcret"} {
		u := base + "?key=sEcret"
		_, feed := New(u, "", "").Root(context.Background())
		_, file := New(u, "", "").Download(context.Background(), u)
		if feed == nil || file == nil && !strings.HasSuffix(base, "/feed") {
			t.Fatalf("%s: no error", base)
		}
		for _, err := range []error{feed, file} {
			if err != nil && strings.Contains(err.Error(), "sEcret") {
				t.Errorf("error holds the key: %v", err)
			}
		}
	}
}

func TestValidateURL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://gutenberg.org/ebooks.opds/", "https://gutenberg.org/ebooks.opds/"},
		{"http://127.0.0.1:8000/opds", "http://127.0.0.1:8000/opds"},
	} {
		got, err := ValidateURL(tc.in)
		if err != nil {
			t.Errorf("%s: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, in := range []string{"", "gutenberg.org", "ftp://x"} {
		if _, err := ValidateURL(in); err == nil {
			t.Errorf("%q: expected an error", in)
		}
	}
}

func TestFormatNameParameters(t *testing.T) {
	// Gutenberg sends "application/atom+xml;profile=opds-catalog" style
	// parameters on types; acquisition types may carry charset parameters.
	if got := formatName("application/pdf; charset=utf-8"); got != "PDF" {
		t.Errorf("parameterised pdf = %q", got)
	}
	if got := formatName("APPLICATION/EPUB+ZIP"); got != "EPUB" {
		t.Errorf("case-insensitive epub = %q", got)
	}
}

func TestISBNOnlyMatchesUrnISBN(t *testing.T) {
	// A bare UUID identifier must not become an ISBN.
	if isISBN("urn:uuid:1234") {
		t.Error("uuid counted as isbn")
	}
	if !isISBN("urn:isbn:9780141439460") {
		t.Error("urn:isbn not counted")
	}
}

func mustTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}
func escape(s string) string { return url.QueryEscape(s) }
