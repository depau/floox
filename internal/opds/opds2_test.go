package opds

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func parse2(t *testing.T, body string, login bool) *Feed {
	t.Helper()
	base, _ := url.Parse("https://books.example.org/opds/")
	f, err := parseJSON(base, []byte(body), login)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestParseJSONFeed(t *testing.T) {
	f := parse2(t, `{
  "metadata": {"title": {"fr": "Rayon", "en": "Shelf"}, "numberOfItems": 120},
  "links": [
    {"rel": ["self", "http://opds-spec.org/sort/popular"], "href": "?page=1"},
    {"rel": "next", "href": "?page=2", "type": "application/opds+json"},
    {"rel": "search", "href": "search{?query,language}", "templated": true}],
  "navigation": [
    {"title": "New", "href": "new", "type": "application/opds+json"},
    {"title": "By author", "href": "author{?name}", "type": "application/opds+json", "templated": true},
    {"title": "Website", "href": "/", "type": "text/html"},
    {"title": "Friends", "href": "https://elsewhere.example.org/opds", "type": "application/opds+json"}],
  "facets": [{"metadata": {"title": "Language"}, "links": [{"href": "?l=fr", "type": "application/opds+json"}]}],
  "publications": [{
    "metadata": {
      "title": "Un titre", "identifier": "urn:x:1", "altIdentifier": ["urn:isbn:978-2-07-036002-4"],
      "author": ["First Author", {"name": "Second Author", "sortAs": "Author, Second"}, {"name": {"fr": "Troisième"}}],
      "language": ["fr", "en"], "publisher": {"name": "The Press"}, "published": "1878", "numberOfPages": "210",
      "description": "<p>One &amp; two.</p><p>The <i>end</i>.</p>", "subject": ["Sea", {"name": "Travel", "code": "t"}],
      "belongsTo": {"series": {"name": "Voyages", "position": 3}}},
    "links": [{"rel": "http://opds-spec.org/acquisition/open-access", "href": "/files/1.epub", "type": "application/epub+zip", "length": 1234}],
    "images": [{"href": "data:image/png;base64,AA", "type": "image/png"}, {"href": "1.svg", "type": "image/svg+xml"}, {"href": "1.jpg", "type": "image/jpeg"}]}],
  "groups": [{
    "metadata": {"title": "Popular"},
    "links": [{"rel": "self", "href": "popular", "type": "application/opds+json"}],
    "publications": [{
      "metadata": {"title": "Grouped", "author": "Only Author", "language": "en"},
      "links": [{"rel": "self", "href": "book/2", "type": "application/opds-publication+json"},
        {"rel": "http://opds-spec.org/acquisition", "href": "/files/2.pdf", "type": "application/pdf"}]}]}]}`, false)
	if f.Title != "Shelf" || f.TotalResults != 120 || f.Publication || f.NextURL != "https://books.example.org/opds/?page=2" || f.SelfURL != "https://books.example.org/opds/?page=1" {
		t.Errorf("feed = %+v", f)
	}
	if f.SearchTemplate != "https://books.example.org/opds/search?query={searchTerms}" {
		t.Errorf("search = %q", f.SearchTemplate)
	}
	var sections []string
	for _, l := range f.Navigation {
		sections = append(sections, l.Href)
	}
	if want := []string{"https://books.example.org/opds/popular", "https://books.example.org/opds/new"}; !slices.Equal(sections, want) {
		t.Errorf("sections = %q, want %q", sections, want)
	}
	if len(f.Entries) != 2 {
		t.Fatalf("entries = %+v", f.Entries)
	}
	e := f.Entries[0]
	if !slices.Equal(e.Authors, []string{"First Author", "Second Author", "Troisième"}) || !slices.Equal(e.Subjects, []string{"Sea", "Travel"}) {
		t.Errorf("authors = %q, subjects = %q", e.Authors, e.Subjects)
	}
	if e.ID != "urn:x:1" || e.ISBN != "9782070360024" || e.Language != "fr" || e.Publisher != "The Press" || e.Published.Year() != 1878 || e.Pages != 210 || e.Series != "Voyages" || e.SeriesIndex != 3 {
		t.Errorf("entry = %+v", e)
	}
	if e.Summary != "One & two. The end." || e.Cover != "https://books.example.org/opds/1.jpg" {
		t.Errorf("summary = %q, cover = %q", e.Summary, e.Cover)
	}
	if a := e.Acquisitions[0]; a.Href != "https://books.example.org/files/1.epub" || a.Format != "EPUB" || a.Size != 1234 || a.Pages != 210 {
		t.Errorf("file = %+v", a)
	}
	if e = f.Entries[1]; e.ID != "https://books.example.org/opds/book/2" || !slices.Equal(e.Authors, []string{"Only Author"}) || e.Acquisitions[0].Format != "PDF" {
		t.Errorf("grouped = %+v", e)
	}
}

func TestParseJSONOnlyFreeFiles(t *testing.T) {
	const doc = `{"rel": "%", "href": "https://lender.example.org/doc", "type": "application/opds-publication+json"$}`
	link := func(rel, typ, properties string) string {
		if properties != "" {
			properties = `, "properties": ` + properties
		}
		return `{"rel": "http://opds-spec.org/acquisition` + rel + `", "href": "/f", "type": "` + typ + `"` + properties + `}`
	}
	document := func(rel, properties string) string {
		return strings.NewReplacer("%", rel, "$", properties).Replace(doc)
	}
	const epub = "application/epub+zip"
	for _, tc := range []struct {
		name, links string
		files, docs int
	}{
		{"open access", link("/open-access", epub, `{"availability": {"state": "available"}}`), 1, 0},
		{"open access, text state", link("/open-access", epub, `[{"availability": "available"}]`), 1, 0},
		{"generic", link("", "application/pdf", ""), 1, 0},
		{"borrow", link("/borrow", epub, ""), 0, 0},
		{"buy", link("/buy", epub, ""), 0, 0},
		{"subscribe", link("/subscribe", epub, ""), 0, 0},
		{"sample", link("/sample", epub, ""), 0, 0},
		{"preview", link("/preview", epub, ""), 0, 0},
		{"priced", link("", epub, `{"price": {"value": 5, "currency": "EUR"}}`), 0, 0},
		{"on loan", link("/open-access", epub, `{"availability": {"state": "unavailable"}}`), 0, 0},
		{"needs a login", link("/open-access", epub, `[{"authenticate": {"href": "/auth", "type": "application/opds-authentication+json"}}]`), 0, 0},
		{"LCP licence", link("", "application/vnd.readium.lcp.license.v1.0+json", `{"indirectAcquisition": [{"type": "application/epub+zip"}]}`), 0, 0},
		{"LCP file", link("/open-access", "application/pdf+lcp", ""), 0, 0},
		{"Adobe DRM", link("", "application/vnd.adobe.adept+xml", `{"indirectAcquisition": [{"type": "application/epub+zip"}]}`), 0, 0},
		{"web reader", link("/open-access", "text/html", ""), 0, 0},
		{"audiobook", link("/open-access", "application/audiobook+json", ""), 0, 0},
		{"one of three", link("/sample", "text/html", "") + "," + link("/borrow", epub, "") + "," + link("/open-access", "application/pdf", ""), 1, 0},
		{"own document", document("self", ""), 0, 1},
		{"lent, with own document", document("self", "") + "," + link("/borrow", epub, ""), 0, 0},
		{"other document", document("self", "") + "," + document("alternate", ""), 0, 1},
		{"other document lends", document("self", "") + "," + document("alternate", `, "properties": {"edition": {"offer": {"rel": "http://opds-spec.org/acquisition/borrow"}}}`), 0, 0},
		{"second document is free", document("alternate", `, "properties": {"edition": {"offer": {"rel": "http://opds-spec.org/acquisition/borrow"}}}`) + "," + document("alternate", `, "properties": {"edition": {"@type": "http://schema.org/Book", "offer": {"rel": "http://opds-spec.org/acquisition/open-access"}}}`), 0, 1},
		{"document of an audiobook", document("alternate", `, "properties": {"edition": {"@type": "http://schema.org/Audiobook", "offer": {"rel": "http://opds-spec.org/acquisition/open-access"}}}`), 0, 0},
		{"nothing", "", 0, 0},
	} {
		f := parse2(t, `{"metadata": {"title": "x"}, "publications": [{"metadata": {"title": "Book"}, "links": [`+tc.links+`]}]}`, false)
		files, docs := 0, 0
		if len(f.Entries) > 0 {
			files, docs = len(f.Entries[0].Acquisitions), len(f.Entries[0].Navigation)
		}
		if files != tc.files || docs != tc.docs || len(f.Entries) != files+docs {
			t.Errorf("%s: %d entries, %d files, %d documents", tc.name, len(f.Entries), files, docs)
		}
	}
	// The catalogue's account opens files that ask for a login.
	own := `{"metadata": {"title": "x"}, "links": [` + link("", epub, `{"authenticate": {"href": "/auth"}}`) + `]}`
	if f := parse2(t, own, true); !f.Publication || len(f.Entries) != 1 {
		t.Errorf("own library = %+v", f)
	}
}

func TestSearchTemplateForms(t *testing.T) {
	base, _ := url.Parse("https://books.example.org/opds/")
	for href, want := range map[string]string{
		"/find{?query}":                     "https://books.example.org/find?query={searchTerms}",
		"/find{?query,title,author}":        "https://books.example.org/find?query={searchTerms}",
		"/find{?language,q*}":               "https://books.example.org/find?q={searchTerms}",
		"/find{?query}&type=search":         "https://books.example.org/find?query={searchTerms}&type=search",
		"find?type=book{&query,page}":       "https://books.example.org/opds/find?type=book&query={searchTerms}",
		"find?searchTerms={searchTerms}":    "https://books.example.org/opds/find?searchTerms={searchTerms}",
		"https://q.example.org/s/{query}/1": "https://q.example.org/s/{searchTerms}/1",
		"find{/search:30}{?lang}":           "https://books.example.org/opds/find/{searchTerms}",
		"/find{?isbn}":                      "",
	} {
		if got := searchTemplate(base, href); got != want {
			t.Errorf("%s = %q, want %q", href, got, want)
		}
	}
}

func TestJSONCatalog(t *testing.T) {
	var login []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login = append(login, r.Header.Get("Authorization"))
		io.WriteString(w, `{"metadata": {"title": "Book"}, "links": []}`)
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/opds":
			w.Header().Set("Content-Type", "application/json") // the content decides
			io.WriteString(w, "\ufeff\n"+`{"metadata": {"title": "Root"}, "links": [{"rel": "search", "href": "/s{?query}", "templated": true}], "navigation": []}`)
		case "/s":
			io.WriteString(w, `{"metadata": {"title": "`+r.URL.Query().Get("query")+`"}, "links": 7, "publications": []}`)
		case "/login":
			io.WriteString(w, `{"id": "x", "title": "Sign in", "authentication": []}`)
		}
	}))
	defer srv.Close()
	c := New(srv.URL+"/opds", "reader", "secret")
	if f, err := c.Search(t.Context(), "sea & sky"); err != nil || f.Title != "sea & sky" {
		t.Errorf("search = %+v, %v", f, err)
	}
	if _, err := c.GetFeed(t.Context(), srv.URL+"/login"); err == nil {
		t.Error("an authentication document passed for a feed")
	}
	if _, err := c.GetPublication(t.Context(), strings.Replace(other.URL, "127.0.0.1", "localhost", 1)); err != nil || len(login) != 1 || login[0] != "" {
		t.Errorf("another site got the login %q, %v", login, err)
	}
}

// Standard Ebooks gives its files out on a page, so only its own catalogue
// offers them.
func TestStandardEbooksOnlyFromItsOwnCatalogue(t *testing.T) {
	const file = "https://standardebooks.org/ebooks/a/downloads/a.epub"
	edition := func(distributor, href string) string {
		return `{"rel": "alternate", "href": "` + href + `", "type": "application/opds-publication+json", "properties": {"edition": {"distributor": "` + distributor + `", "offer": {"rel": "http://opds-spec.org/acquisition/open-access"}}}}`
	}
	list := func(links string) *Feed {
		return parse2(t, `{"metadata": {"title": "x"}, "publications": [{"metadata": {"title": "Book"}, "links": [`+links+`]}]}`, false)
	}
	if f := list(edition("Standard Ebooks", "/1")); len(f.Entries) != 0 {
		t.Errorf("only there: %+v", f.Entries)
	}
	if f := list(edition("Standard Ebooks", "/1") + "," + edition("Internet Archive", "/2")); len(f.Entries) != 1 || !f.Entries[0].Free || !strings.HasSuffix(f.Entries[0].Navigation[0].Href, "/2") {
		t.Errorf("also elsewhere: %+v", f.Entries)
	}
	if f := list(`{"rel": "http://opds-spec.org/acquisition/open-access", "type": "application/epub+zip", "href": "` + file + `"}`); len(f.Entries) != 0 {
		t.Errorf("direct link: %+v", f.Entries)
	}
	atom := mustRawFeed(t, []byte(`<feed xmlns="http://www.w3.org/2005/Atom"><entry><title>Book</title><link rel="http://opds-spec.org/acquisition/open-access" type="application/epub+zip" href="`+file+`"/></entry></feed>`))
	for base, want := range map[string]int{"https://standardebooks.org/feeds/opds": 1, "https://books.example.org/opds": 0} {
		if got := len(parseFeedAbs(base, atom).Entries[0].Acquisitions); got != want {
			t.Errorf("%s: %d files, want %d", base, got, want)
		}
	}
}
