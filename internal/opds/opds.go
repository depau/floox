// Package opds is a client for OPDS 1.2 (Atom) and 2.0 (JSON) catalogs: it
// fetches navigation and acquisition feeds, searches them, follows rel="next"
// pagination, downloads publications, and reads entry metadata including the
// series and page-count extensions used by calibre and Calibre-Web.
package opds

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Link relation values from the OPDS 1.2 specification.
const (
	relAcquisition = "http://opds-spec.org/acquisition"
	relImage       = "http://opds-spec.org/image"
	relImageThumb  = "http://opds-spec.org/image/thumbnail"
	relAcqCover    = "http://opds-spec.org/cover"
	relAcqThumb    = "http://opds-spec.org/thumbnail"
	relNext        = "next"
	relSearch      = "search"
	relSelf        = "self"
	relSubsection  = "subsection"
)

// Client fetches OPDS feeds from one catalog with optional Basic auth.
// The zero value is not usable; use New.
type Client struct {
	// CatalogURL is the root feed the user configured.
	CatalogURL string
	// Username and Password feed the Authorization header, when set.
	Username, Password string

	HTTP *http.Client
	// Cache, when set, keeps successful feed responses.
	Cache *Cache
	// Scope tags cached feeds so Cache.Forget can drop them with their catalogue.
	Scope string
	// Refresh revalidates cached feeds with the server before serving them.
	Refresh bool
	// Offline serves cached feeds only and returns ErrNotCached for the rest.
	Offline bool
	// Wait, when set, bounds how long each feed may take.
	Wait time.Duration
}

// New returns a client for a catalog. catalogURL is used as given: a trailing
// slash is part of the path on servers such as gutenberg.org.
func New(catalogURL, username, password string) *Client {
	return &Client{
		CatalogURL: catalogURL,
		Username:   username,
		Password:   password,
		HTTP:       http.DefaultClient,
	}
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// maxFeedBody bounds a feed document read into memory.
const maxFeedBody = 32 << 20

// get returns the body of the feed at u and the URL its relative links
// resolve against. With a Cache, a stale copy is served at once while one
// background request revalidates it.
func (c *Client) get(ctx context.Context, u string, kind Kind) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	caller := ctx
	if c.Wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Wait)
		defer cancel()
	}
	if c.Cache == nil {
		if c.Offline {
			return nil, "", ErrNotCached
		}
		e, err := c.fetch(ctx, u, kind, nil)
		if err != nil {
			return nil, "", err
		}
		return e.body, e.base, nil
	}
	key := c.cacheKey(u)
	old := c.Cache.lookup(ctx, key)
	if old != nil && !c.Refresh {
		if c.Cache.now().After(old.expires()) {
			c.Cache.background(key, func(ctx context.Context) (*cacheEntry, error) { return c.fetch(ctx, u, kind, old) })
		}
		return old.body, old.base, nil
	}
	if old == nil && c.Offline {
		return nil, "", ErrNotCached
	}
	e, err := c.Cache.join(ctx, key, func() (*cacheEntry, error) { return c.fetch(ctx, u, kind, old) })
	if err != nil {
		if old != nil && caller.Err() == nil {
			// A refresh that fails keeps the copy we have.
			return old.body, old.base, nil
		}
		return nil, "", err
	}
	return e.body, e.base, nil
}

// site is all an error says of an address: catalogues put keys in the query,
// and some in the path.
func site(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return "an invalid address"
	}
	return u.Scheme + "://" + u.Host
}

// private cuts the address in an error of net/http or net/url down to its site.
func private(err error) error {
	var e *url.Error
	if errors.As(err, &e) {
		e.URL = site(e.URL)
	}
	return err
}

// fetch downloads the feed at u, conditionally when old is set, and caches
// the answer.
func (c *Client) fetch(ctx context.Context, u string, kind Kind, old *cacheEntry) (*cacheEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, private(err)
	}
	req.Header.Set("Accept", "application/atom+xml;profile=opds-catalog,application/atom+xml,application/xml,text/xml,*/*")
	if c.Username != "" || c.Password != "" {
		req.SetBasicAuth(c.Username, c.Password)
	}
	if old != nil {
		kind = old.kind
		if old.etag != "" {
			req.Header.Set("If-None-Match", old.etag)
		}
		if old.lastModified != "" {
			req.Header.Set("If-Modified-Since", old.lastModified)
		}
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, private(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && old != nil {
		e := *old
		e.fetched = c.Cache.now()
		c.Cache.touch(ctx, &e)
		return &e, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		text := strings.TrimSpace(string(body))
		if asked := req.URL.RequestURI(); asked != "/" { // some servers repeat it
			text = strings.ReplaceAll(text, asked, "/…")
		}
		return nil, &StatusError{Site: site(u), Status: resp.Status, Body: text}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxFeedBody {
		return nil, fmt.Errorf("opds: GET %s: feed larger than %d bytes", site(u), maxFeedBody)
	}
	e := &cacheEntry{key: c.cacheKey(u), scope: c.Scope, base: resp.Request.URL.String(), body: body, etag: resp.Header.Get("ETag"), lastModified: resp.Header.Get("Last-Modified"), kind: kind}
	if c.Cache != nil && !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		e.fetched = c.Cache.now()
		c.Cache.put(ctx, e)
	}
	return e, nil
}

// StatusError is a feed request answered with something other than 200.
type StatusError struct{ Site, Status, Body string }

func (e *StatusError) Error() string {
	return fmt.Sprintf("opds: GET %s: %s: %s", e.Site, e.Status, e.Body)
}

// Link is an atom:link.
type Link struct {
	Rel    string `xml:"rel,attr"`
	Type   string `xml:"type,attr"`
	Href   string `xml:"href,attr"`
	Title  string `xml:"title,attr"`
	Length string `xml:"length,attr"`
}

// Author is an atom:author or atom:contributor.
type Author struct {
	Name string `xml:"name"`
	URI  string `xml:"uri"`
}

// rawEntry mirrors the XML shapes this client reads; field extraction into
// Entry happens in parse.
type rawEntry struct {
	ID           string   `xml:"id"`
	Title        string   `xml:"title"`
	Updated      string   `xml:"updated"`
	Published    string   `xml:"published"`
	Summary      string   `xml:"summary"`
	Content      string   `xml:"content"`
	Authors      []Author `xml:"author"`
	Contributors []Author `xml:"contributor"`

	// Dublin Core terms. dc:publisher is commonly emitted as
	// <publisher> or <dc:publisher>; the namespace-less tag matches both
	// because encoding/xml ignores the namespace for unprefixed field tags.
	Publisher string `xml:"publisher"`
	Language  string `xml:"language"`

	// calibre's series extensions, in both namespaces seen in the wild:
	// http://calibre.kovidgoyal.net/2009/metadata (Calibre-Web) and
	// https://calibre-ebook.com (calibre's own XML). Local names match both.
	Series     string `xml:"series"`
	SeriesIdx  string `xml:"series_index"`
	BelongsTo  string `xml:"belongsToCollection"`
	Collection string `xml:"isPartOf"`

	// Page count: schema.org numberOfPages or a numeric dcterms:extent.
	NumberOfPages string `xml:"numberOfPages"`
	Extent        string `xml:"extent"`

	// dc:identifier urn:isbn.
	Identifier string `xml:"identifier"`

	Categories []category `xml:"category"`
	Links      []Link     `xml:"link"`
}

type category struct {
	Scheme string `xml:"scheme,attr"`
	Term   string `xml:"term,attr"`
	Label  string `xml:"label,attr"`
}

// rawFeed mirrors the atom:feed document.
type rawFeed struct {
	XMLName  xml.Name   `xml:"feed"`
	ID       string     `xml:"id"`
	Title    string     `xml:"title"`
	Subtitle string     `xml:"subtitle"`
	Updated  string     `xml:"updated"`
	Entries  []rawEntry `xml:"entry"`
	Links    []Link     `xml:"link"`

	// TotalResults comes from the opensearch namespace.
	TotalResults int `xml:"totalResults"`
}

// Entry is the metadata of one publication, extracted from the raw XML.
type Entry struct {
	// ID is the entry's atom:id.
	ID string
	// Title is the entry's atom:title.
	Title string
	// Authors holds every author and contributor name, in document order.
	Authors []string
	// Series and SeriesIndex come from calibre:series /
	// calibre:series_index, belongsToCollection, or dcterms:isPartOf.
	// SeriesIndex is 0 when absent.
	Series      string
	SeriesIndex float64
	// Language is the BCP-47 code from dc:language.
	Language string
	// Published is the publication date.
	Published time.Time
	// Publisher is dc:publisher.
	Publisher string
	// Subjects lists the entry's category terms.
	Subjects []string
	// Summary is the plain-text description: atom:summary, or atom:content
	// when type is text. When content is xhtml, the Summary remains empty
	// and ContentXHTML holds the raw div.
	Summary string
	// ContentXHTML holds raw xhtml content when present.
	ContentXHTML string
	// Cover and Thumbnail are absolute image URLs, empty when the entry
	// has none.
	Cover, Thumbnail string
	// Acquisitions lists the downloadable formats.
	Acquisitions []Acquisition
	// Navigation contains links to child Atom feeds, resolved against this feed.
	Navigation []Link
	// Free says that the book has no Acquisitions because they are in the OPDS
	// 2.0 document its Navigation links, and that the feed promises a free one.
	Free bool `json:",omitempty"`
	// Pages is the page count: schema:numberOfPages or a numeric
	// dcterms:extent; 0 when unknown.
	Pages int
	// ISBN, when the entry declares urn:isbn.
	ISBN string
	// Editions splits Acquisitions by the feed entry that offered them. The
	// Store sets it when it merges entries; empty means they are one edition.
	Editions []Edition `json:",omitempty"`
	// Updated is the entry's atom:updated.
	Updated time.Time
	// Feed is the URL of the feed page the entry was read from.
	Feed string
}

// Edition is one feed entry of several shown as one book.
type Edition struct {
	// Files counts the edition's Acquisitions. They follow those of the
	// editions before it.
	Files     int
	Publisher string
	Published time.Time
	ISBN      string
	Pages     int
}

// Acquisition is one downloadable format of an entry.
type Acquisition struct {
	// Type is the MIME type of the download.
	Type string
	// Format is the short format name derived from Type ("EPUB", "PDF", …).
	Format string
	// Href is the absolute download URL.
	Href string
	// Size is the link's length attribute in bytes, 0 when absent.
	Size int64
	// Title is the link's title, which tells files of one format apart
	// (gutenberg.org: "EPUB (older e-readers, no images)").
	Title string
	// Pages is the page count of the entry that offered this file, 0 when
	// unknown; editions merged into one entry keep their own count.
	Pages int
}

// Feed is a parsed catalog page.
type Feed struct {
	// ID is the feed's atom:id.
	ID string
	// Title and Subtitle describe the page.
	Title, Subtitle string
	// Entries are the page's items, in document order.
	Entries []Entry
	// NextURL is the rel="next" page, empty on the last page.
	NextURL string
	// SearchURL is the rel="search" link to an OpenSearch description, when
	// the catalog declares one.
	SearchURL string
	// SearchTemplate is the search URL with {searchTerms} for the query, which
	// OPDS 2.0 feeds link without a description.
	SearchTemplate string
	// TotalResults is the opensearch:totalResults hint, 0 when absent.
	TotalResults int
	// SelfURL is the feed's rel="self" link, empty when absent.
	SelfURL string
	// Navigation contains the feed's own rel="subsection" links to other Atom
	// feeds; a root feed may offer its sections this way, without entries.
	Navigation []Link
	// JSON marks an OPDS 2.0 feed. Its Entries are the books with a free file,
	// so a page can have none although more pages follow.
	JSON bool
	// Publication marks the OPDS 2.0 document of a single book.
	Publication bool
}

func parseFeed(base *url.URL, rf rawFeed) (*Feed, error) {
	f := &Feed{
		ID:           rf.ID,
		Title:        rf.Title,
		Subtitle:     rf.Subtitle,
		TotalResults: rf.TotalResults,
	}
	for _, l := range rf.Links {
		abs := resolve(base, l.Href)
		switch l.Rel {
		case relNext:
			f.NextURL = abs
		case relSearch:
			// BookOrbit also links its search template itself, which is no description.
			if !strings.Contains(l.Href, "{") {
				f.SearchURL = abs
			}
		case relSelf:
			f.SelfURL = abs
		case relSubsection:
			if strings.Contains(l.Type, "application/atom+xml") && sameSite(base, abs) {
				l.Href = abs
				f.Navigation = append(f.Navigation, l)
			}
		}
	}
	for _, re := range rf.Entries {
		f.Entries = append(f.Entries, *parseEntry(base, re))
	}
	return f, nil
}

func parseEntry(base *url.URL, re rawEntry) *Entry {
	e := &Entry{
		Feed:    base.String(),
		ID:      re.ID,
		Title:   strings.TrimSpace(re.Title),
		Series:  strings.TrimSpace(firstNonEmpty(re.Series, re.BelongsTo, re.Collection)),
		Updated: parseTime(re.Updated),
	}
	if idx, err := strconv.ParseFloat(strings.TrimSpace(re.SeriesIdx), 64); err == nil {
		e.SeriesIndex = idx
	}
	if p := parseTime(re.Published); !p.IsZero() {
		e.Published = p
	}
	e.Language = strings.TrimSpace(re.Language)
	e.Publisher = strings.TrimSpace(re.Publisher)
	if s := strings.TrimSpace(re.Summary); s != "" {
		e.Summary = s
	} else if strings.Contains(re.Content, "<") {
		e.ContentXHTML = re.Content
	} else if s := strings.TrimSpace(re.Content); s != "" {
		e.Summary = s
	}
	for _, a := range re.Authors {
		if a.Name != "" {
			e.Authors = append(e.Authors, strings.TrimSpace(a.Name))
		}
	}
	for _, a := range re.Contributors {
		if a.Name != "" {
			e.Authors = append(e.Authors, strings.TrimSpace(a.Name))
		}
	}
	for _, c := range re.Categories {
		if c.Term != "" {
			e.Subjects = append(e.Subjects, c.Term)
		}
	}
	if isISBN(re.Identifier) {
		e.ISBN = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(re.Identifier)), "urn:isbn:")
	}
	if n, err := strconv.Atoi(strings.TrimSpace(re.NumberOfPages)); err == nil && n > 0 {
		e.Pages = n
	} else if ext := strings.TrimSpace(re.Extent); ext != "" {
		if n, err := strconv.Atoi(ext); err == nil && n > 0 {
			e.Pages = n
		}
	}
	for _, l := range re.Links {
		abs := resolve(base, l.Href)
		switch l.Rel {
		case relImage, relAcqCover:
			if e.Cover == "" {
				e.Cover = abs
			}
		case relImageThumb, relAcqThumb:
			if e.Thumbnail == "" {
				e.Thumbnail = abs
			}
		}
		if strings.Contains(l.Type, "application/atom+xml") && (l.Rel == "" || l.Rel == relSubsection) && sameSite(base, abs) {
			l.Href = abs
			e.Navigation = append(e.Navigation, l)
		}
		if strings.HasPrefix(l.Rel, relAcquisition) && !behindPage(base, abs) {
			a := Acquisition{Type: l.Type, Href: abs, Title: strings.TrimSpace(l.Title), Pages: e.Pages}
			if n, err := strconv.ParseInt(l.Length, 10, 64); err == nil {
				a.Size = n
			}
			a.Format = formatName(l.Type)
			e.Acquisitions = append(e.Acquisitions, a)
		}
	}
	return e
}

// isISBN reports whether an identifier looks like urn:isbn:<code> or a bare
// ISBN.
func isISBN(s string) bool {
	s = strings.TrimSpace(strings.ToLower(s))
	return strings.HasPrefix(s, "urn:isbn:")
}

// formatName maps a MIME type to the short format name shown in the Store.
func formatName(mimeType string) string {
	mt, _, err := mime.ParseMediaType(strings.TrimSpace(mimeType))
	if err != nil {
		return strings.ToUpper(mimeType)
	}
	switch mt {
	case "application/epub+zip":
		return "EPUB"
	case "application/pdf":
		return "PDF"
	case "application/x-mobipocket-ebook":
		return "MOBI"
	case "application/vnd.amazon.ebook":
		return "AZW"
	case "text/html":
		return "HTML"
	case "text/plain":
		return "TXT"
	case "application/vnd.comicbook+zip":
		return "CBZ"
	case "application/vnd.comicbook-rar":
		return "CBR"
	case "application/x-fictionbook+xml":
		return "FB2"
	default:
		return strings.ToUpper(strings.TrimPrefix(mt, "application/"))
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func parseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02", "2006-01-02T15:04:05", "2006"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// resolve makes href absolute against the feed's own URL.
func resolve(base *url.URL, href string) string {
	if href == "" {
		return ""
	}
	if strings.HasPrefix(href, "data:") {
		return href
	}
	ref, err := url.Parse(href)
	if err != nil {
		return href
	}
	return base.ResolveReference(ref).String()
}

// GetFeed fetches and parses the catalogue page at u, which must be absolute.
func (c *Client) GetFeed(ctx context.Context, u string) (*Feed, error) {
	return c.GetFeedKind(ctx, u, KindCatalog)
}

// GetFeedKind fetches and parses the feed at u, caching it as kind.
func (c *Client) GetFeedKind(ctx context.Context, u string, kind Kind) (*Feed, error) {
	body, baseURL, err := c.get(ctx, u, kind)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, private(err)
	}
	// The content tells the formats apart; archive.org calls some of its
	// feeds application/json.
	if json := bytes.TrimLeft(body, "\ufeff \t\r\n"); bytes.HasPrefix(json, []byte("{")) {
		f, err := parseJSON(base, json, c.Username != "")
		if err != nil {
			return nil, fmt.Errorf("opds: parsing feed at %s: %w", site(u), err)
		}
		return f, nil
	}
	var rf rawFeed
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = false
	if err := dec.Decode(&rf); err != nil {
		return nil, fmt.Errorf("opds: parsing feed at %s: %w", site(u), err)
	}
	if rf.XMLName.Local == "" {
		return nil, fmt.Errorf("opds: %s: no feed element", site(u))
	}
	return parseFeed(base, rf)
}

// GetPublication fetches the document of one book, linked from an OPDS 2.0
// feed. It can be on another site, which must not see the catalogue's login.
func (c *Client) GetPublication(ctx context.Context, u string) (*Feed, error) {
	if base, err := url.Parse(c.CatalogURL); err != nil || !sameSite(base, u) {
		other := *c
		other.Username, other.Password = "", ""
		c = &other
	}
	return c.GetFeedKind(ctx, u, KindBook)
}

// Root fetches the catalog's root feed.
func (c *Client) Root(ctx context.Context) (*Feed, error) {
	return c.GetFeed(ctx, c.CatalogURL)
}

// Next returns the page after f, or nil when f is the last page.
func (c *Client) Next(ctx context.Context, f *Feed) (*Feed, error) {
	if f.NextURL == "" {
		return nil, nil
	}
	return c.GetFeed(ctx, f.NextURL)
}

// openSearchDescription mirrors an OpenSearch description document.
type openSearchDescription struct {
	XMLName     xml.Name `xml:"OpenSearchDescription"`
	ShortName   string   `xml:"ShortName"`
	Description string   `xml:"Description"`
	Urls        []struct {
		Type     string `xml:"type,attr"`
		Template string `xml:"template,attr"`
	} `xml:"Url"`
}

// SearchTemplate fills the catalog's search template with query and returns
// the search feed's URL. It discovers the template through the root feed's
// rel="search" link: an OPDS 2.0 URI template, or an OpenSearch description,
// preferring its templates that return Atom.
func (c *Client) SearchTemplate(ctx context.Context, query string) (string, error) {
	if u, err := url.Parse(c.CatalogURL); err == nil && knownSearch[u.Host] != "" {
		return fillSearchTemplate(knownSearch[u.Host], query)
	}
	root, err := c.Root(ctx)
	if err != nil {
		return "", err
	}
	if root.SearchTemplate != "" {
		return strings.ReplaceAll(root.SearchTemplate, "{searchTerms}", strings.ReplaceAll(url.QueryEscape(query), "+", "%20")), nil
	}
	osdURL := root.SearchURL
	if osdURL == "" {
		return "", errors.New("opds: catalog declares no search link")
	}
	body, _, err := c.get(ctx, osdURL, KindCatalog)
	if err != nil {
		return "", err
	}
	var osd openSearchDescription
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = false
	if err := dec.Decode(&osd); err != nil {
		return "", fmt.Errorf("opds: parsing OpenSearch description at %s: %w", site(osdURL), err)
	}
	var template string
	for _, u := range osd.Urls {
		if strings.Contains(u.Type, "atom") || strings.Contains(u.Type, "xml") {
			template = u.Template
			break
		}
	}
	if template == "" && len(osd.Urls) > 0 {
		template = osd.Urls[0].Template
	}
	if template == "" {
		return "", fmt.Errorf("opds: OpenSearch description at %s has no URL template", site(osdURL))
	}
	abs, err := resolveTemplate(osdURL, template)
	if err != nil {
		return "", err
	}
	return fillSearchTemplate(abs, query)
}

// knownSearch holds search templates for catalogs whose declared search does
// not do: gutenberg.org links a description that 404s, and most results of
// archive.org and openlibrary.org are books to borrow unless asked for free ones.
// openlibrary.org also prefers the editions of Standard Ebooks (see behindPage).
// ponytail: hard-coded per host; a per-catalogue template setting if more turn up.
var knownSearch = map[string]string{
	"www.gutenberg.org": "https://www.gutenberg.org/ebooks/search.opds/?query={searchTerms}",
	"gutenberg.org":     "https://www.gutenberg.org/ebooks/search.opds/?query={searchTerms}",
	"archive.org":       "https://archive.org/services/opds/catalog?type=search&query=%28{searchTerms}%29+AND+NOT+access-restricted-item%3Atrue",
	"openlibrary.org":   "https://openlibrary.org/opds/search?query={searchTerms}&mode=open_access&prefer_provider=ia",
}

// Search runs a catalog search and returns the first results page.
func (c *Client) Search(ctx context.Context, query string) (*Feed, error) {
	u, err := c.SearchTemplate(ctx, query)
	if err != nil {
		return nil, err
	}
	return c.GetFeedKind(ctx, u, KindSearch)
}

// resolveTemplate makes a template URL absolute against the description URL.
func resolveTemplate(osdURL, template string) (string, error) {
	tu, err := url.Parse(template)
	if err != nil {
		return "", fmt.Errorf("opds: invalid search template: %w", private(err))
	}
	base, err := url.Parse(osdURL)
	if err != nil {
		return "", private(err)
	}
	return base.ResolveReference(tu).String(), nil
}

// fillSearchTemplate replaces the template's parameters with the query:
// required {searchTerms} gets the escaped query, the common optional
// parameters get sensible fixed values, and any other optional parameter
// (trailing "?") is dropped, as OpenSearch allows.
func fillSearchTemplate(template, query string) (string, error) {
	u, err := url.Parse(template)
	if err != nil {
		return "", fmt.Errorf("opds: invalid search template: %w", private(err))
	}
	q := url.QueryEscape(query)
	out := strings.NewReplacer(
		"{searchTerms}", q,
		"{searchTerms?}", q,
		"{count}", "25",
		"{startIndex}", "1",
		"{startPage}", "1",
		"{language}", "*",
		"{inputEncoding}", "UTF-8",
		"{outputEncoding}", "UTF-8",
	).Replace(u.String())
	out = reOptionalParam.ReplaceAllString(out, "")
	return out, nil
}

// reOptionalParam matches an OpenSearch optional parameter left in a URL
// after substitution, like "{count?}" or "&amp;name={count?}".
var reOptionalParam = regexp.MustCompile(`([?&])[A-Za-z0-9_]+=\{[^}?]*\?\}`)

// DownloadResult is an open download stream.
type DownloadResult struct {
	// Body streams the publication bytes.
	Body io.ReadCloser
	// Size is the Content-Length, 0 when the server does not send it.
	Size int64
	// ContentType is the declared MIME type.
	ContentType string
}

// Download opens a streaming download of u with the client's auth. The caller
// must close Body.
func (c *Client) Download(ctx context.Context, u string) (*DownloadResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, private(err)
	}
	if c.Username != "" || c.Password != "" {
		req.SetBasicAuth(c.Username, c.Password)
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, private(err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("opds: download %s: %s", site(u), resp.Status)
	}
	ct := resp.Header.Get("Content-Type")
	if mt, _, err := mime.ParseMediaType(ct); err == nil {
		ct = mt
	}
	return &DownloadResult{
		Body:        resp.Body,
		Size:        resp.ContentLength,
		ContentType: ct,
	}, nil
}

// Resolve makes href absolute against the feed page it came from. Exported
// for the mirroring loop, which stores absolute URLs.
func Resolve(baseURL, href string) string {
	base, err := url.Parse(baseURL)
	if err != nil {
		return href
	}
	return resolve(base, href)
}

// sameSite reports whether a section is on its catalog's host. gutenberg.org
// lists its Facebook, Bluesky and Mastodon pages as sections.
func sameSite(base *url.URL, address string) bool {
	u, err := url.Parse(address)
	bare := func(host string) string { return strings.TrimPrefix(strings.ToLower(host), "www.") }
	return err == nil && bare(u.Hostname()) == bare(base.Hostname())
}

// behindPage reports whether another catalogue links a file of Standard Ebooks,
// which gives it out on a page asking for donations, not to programs.
func behindPage(base *url.URL, address string) bool {
	return sameSite(standardEbooks, address) && !sameSite(standardEbooks, base.String())
}

var standardEbooks = &url.URL{Scheme: "https", Host: "standardebooks.org"}

// ValidateURL checks a catalog URL a user typed into Settings. A trailing slash
// stays: gutenberg.org answers 404 without it.
func ValidateURL(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("opds: invalid catalog URL: %w", private(err))
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("opds: catalog URL must be http or https")
	}
	if u.Host == "" {
		return "", fmt.Errorf("opds: catalog URL has no host")
	}
	return u.String(), nil
}
