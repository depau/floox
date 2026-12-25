package opds

import (
	"encoding/json"
	"errors"
	"html"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// typePublication is an OPDS 2.0 document describing one publication.
const typePublication = "application/opds-publication+json"

// IsPublication reports whether an entry's link leads to the OPDS 2.0 document
// of that one book, which holds the files its feed left out.
func (l Link) IsPublication() bool { return strings.HasPrefix(l.Type, typePublication) }

// document is an OPDS 2.0 feed, a group in one, or a publication: they share
// their shape and differ in the collections they have.
type document struct {
	Metadata                  *metadata
	Links, Images, Navigation []jsonLink
	Publications, Groups      []document
}

type metadata struct {
	Identifier, AltIdentifier, Title, Author, Publisher, Language, Subject texts
	Published, Modified, Description, NumberOfPages, NumberOfItems         texts
	BelongsTo                                                              struct{ Series any }
}

type jsonLink struct {
	Href, Type, Title string
	Rel, Length, Size texts
	Properties        any
}

// texts reads the shapes the specification allows for a text: a string, an
// object with a name, one text per language, or an array of those.
type texts []string

func (t *texts) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*t = textsOf(v)
	return nil
}

func textsOf(v any) (out texts) {
	switch v := v.(type) {
	case string:
		if v = strings.TrimSpace(v); v != "" {
			out = texts{v}
		}
	case float64:
		out = texts{strconv.FormatFloat(v, 'f', -1, 64)}
	case []any:
		for _, item := range v {
			out = append(out, textsOf(item)...)
		}
	case map[string]any:
		for _, key := range append([]string{"name", "value"}, slices.Sorted(maps.Keys(v))...) {
			if out = textsOf(v[key]); len(out) > 0 {
				return out[:1]
			}
		}
	}
	return out
}

func (t texts) first() string {
	if len(t) == 0 {
		return ""
	}
	return t[0]
}

func (t texts) int() int64 {
	n, _ := strconv.ParseInt(t.first(), 10, 64)
	return max(n, 0)
}

// dig returns the value at path. Archive.org wraps objects in arrays.
func dig(v any, path ...string) any {
	if len(path) == 0 {
		return v
	}
	switch v := v.(type) {
	case map[string]any:
		return dig(v[path[0]], path[1:]...)
	case []any:
		for _, item := range v {
			if found := dig(item, path...); found != nil {
				return found
			}
		}
	}
	return nil
}

// parseJSON reads an OPDS 2.0 feed or publication document. Books without a
// file to download are left out. login says the catalogue has an account, so
// files that ask for one are fine.
func parseJSON(base *url.URL, body []byte, login bool) (*Feed, error) {
	var d document
	var shape *json.UnmarshalTypeError // one odd field; the rest is read
	if err := json.Unmarshal(body, &d); err != nil && !errors.As(err, &shape) {
		return nil, err
	}
	if d.Metadata == nil {
		return nil, errors.New("no OPDS metadata")
	}
	f := &Feed{
		Title:        d.Metadata.Title.first(),
		TotalResults: int(d.Metadata.NumberOfItems.int()),
		JSON:         true,
		Publication:  d.Publications == nil && d.Navigation == nil && d.Groups == nil,
	}
	for _, l := range d.Links {
		switch {
		case slices.Contains(l.Rel, relNext) && f.NextURL == "":
			f.NextURL = resolve(base, l.Href)
		case slices.Contains(l.Rel, relSelf) && f.SelfURL == "":
			f.SelfURL = resolve(base, l.Href)
		case slices.Contains(l.Rel, relSearch) && strings.Contains(l.Href, "{"):
			f.SearchTemplate = searchTemplate(base, l.Href)
		case slices.Contains(l.Rel, relSearch):
			f.SearchURL = resolve(base, l.Href)
		}
	}
	f.ID = f.SelfURL
	add := func(p document) {
		if e, ok := p.entry(base, login, !f.Publication); ok {
			f.Entries = append(f.Entries, e)
		}
	}
	section := func(l jsonLink) bool {
		abs := resolve(base, l.Href)
		feed := l.Type == "" || strings.Contains(l.Type, "opds+json") || strings.Contains(l.Type, "application/atom+xml")
		if !feed || strings.Contains(l.Href, "{") || !sameSite(base, abs) {
			return false
		}
		f.Navigation = append(f.Navigation, Link{Rel: l.Rel.first(), Type: l.Type, Href: abs, Title: l.Title})
		return true
	}
	if f.Publication {
		add(d)
		return f, nil
	}
	for _, p := range d.Publications {
		add(p)
	}
	navigation := d.Navigation
	for _, g := range d.Groups {
		for _, p := range g.Publications {
			add(p)
		}
		// A group shows the first books of a longer list.
		for _, rel := range []string{relNext, relSelf} {
			if i := slices.IndexFunc(g.Links, func(l jsonLink) bool { return slices.Contains(l.Rel, rel) }); i >= 0 && section(g.Links[i]) {
				break
			}
		}
		navigation = append(navigation, g.Navigation...)
	}
	for _, l := range navigation {
		section(l)
	}
	return f, nil
}

// entry converts a publication, or returns false when it has no file to offer.
// With follow, one that lists no way to get it at all keeps a link to its own
// document, which may.
func (d document) entry(base *url.URL, login, follow bool) (Entry, bool) {
	m := d.Metadata
	if m == nil {
		return Entry{}, false
	}
	e := Entry{
		Feed:      base.String(),
		ID:        m.Identifier.first(),
		Title:     m.Title.first(),
		Authors:   m.Author,
		Language:  m.Language.first(),
		Published: parseTime(m.Published.first()),
		Updated:   parseTime(m.Modified.first()),
		Publisher: m.Publisher.first(),
		Subjects:  m.Subject,
		Summary:   plainText(m.Description.first()),
		Pages:     int(m.NumberOfPages.int()),
		Series:    textsOf(m.BelongsTo.Series).first(),
	}
	e.SeriesIndex, _ = dig(m.BelongsTo.Series, "position").(float64)
	for _, id := range slices.Concat(m.Identifier, m.AltIdentifier) {
		id = strings.ReplaceAll(strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(id), "urn:"), "isbn:"), "-", "")
		if e.ISBN == "" && reISBN.MatchString(id) {
			e.ISBN = strings.ToUpper(id)
		}
	}
	for _, l := range d.Images {
		if e.Cover == "" && !strings.Contains(l.Type, "svg") && !strings.HasPrefix(l.Href, "data:") {
			e.Cover = resolve(base, l.Href)
		}
	}
	var self, other []Link // the documents to read, one at most
	offers, others := false, false
	for _, l := range d.Links {
		abs := resolve(base, l.Href)
		isSelf := slices.Contains(l.Rel, relSelf)
		if isSelf && e.ID == "" {
			e.ID = abs
		}
		if slices.ContainsFunc(l.Rel, func(rel string) bool { return strings.HasPrefix(rel, relAcquisition) }) {
			offers = true
			if l.free(login) && strings.HasPrefix(abs, "http") && !behindPage(base, abs) {
				e.Acquisitions = append(e.Acquisitions, Acquisition{Type: l.Type, Format: formatName(l.Type), Href: abs, Size: max(l.Length.int(), l.Size.int()), Title: l.Title, Pages: e.Pages})
			}
			continue
		}
		doc := Link{Type: l.Type, Href: abs, Title: l.Title}
		if !doc.IsPublication() || strings.Contains(l.Href, "{") {
			continue
		}
		if isSelf {
			self = []Link{doc}
			continue
		}
		others = true
		// Open Library says in the link what the other document offers, and whose
		// file it is.
		rel, known := dig(l.Properties, "edition", "offer", "rel").(string)
		kind, _ := dig(l.Properties, "edition", "@type").(string)
		if (!known || openAccess(rel)) && !strings.Contains(kind, "Audiobook") && dig(l.Properties, "edition", "distributor") != "Standard Ebooks" {
			// ponytail: only the first document, to ask the servers once per book.
			if len(other) == 0 {
				other, e.Free = []Link{doc}, known
			}
		}
	}
	if len(e.Acquisitions) > 0 {
		return e, true
	}
	if offers || !follow {
		return e, false
	}
	if !others {
		other = self
	}
	e.Navigation = other
	return e, len(other) > 0
}

func openAccess(rel string) bool {
	return rel == relAcquisition || rel == relAcquisition+"/open-access"
}

// bookFormats are the files a tablet reads. Anything else in OPDS 2.0 is a web
// reader, an audiobook, a licence (LCP, Adobe) or a document leading to one.
var bookFormats = []string{"EPUB", "PDF", "MOBI", "AZW", "TXT", "CBZ", "CBR", "FB2", "ZIP"}

// free reports whether an acquisition link is a file anyone can download now,
// or anyone with the catalogue's login.
func (l jsonLink) free(login bool) bool {
	state := dig(l.Properties, "availability", "state")
	if state == nil {
		state = dig(l.Properties, "availability")
	}
	return slices.ContainsFunc(l.Rel, openAccess) &&
		slices.Contains(bookFormats, formatName(l.Type)) &&
		!strings.Contains(l.Href, "{") &&
		dig(l.Properties, "price") == nil &&
		(login || dig(l.Properties, "authenticate") == nil) &&
		state != "unavailable" && state != "reserved"
}

var (
	reISBN     = regexp.MustCompile(`^(97[89])?\d{9}[\dx]$`)
	reTemplate = regexp.MustCompile(`\{([+#./;?&]?)([^}]*)\}`)
	reBlockTag = regexp.MustCompile(`(?i)</?(p|br|div|li|h[1-6])\b[^>]*>`)
	reTag      = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)
)

// plainText strips the HTML some catalogues put in descriptions.
func plainText(s string) string {
	s = reTag.ReplaceAllString(reBlockTag.ReplaceAllString(s, " "), "")
	return strings.Join(strings.Fields(html.UnescapeString(s)), " ")
}

// searchTemplate turns a search link's URI template (RFC 6570) into an
// absolute URL with {searchTerms} for the query and no other parameter. It
// returns "" when the template takes no query.
func searchTemplate(base *url.URL, href string) string {
	const terms = "SEARCH-TERMS"
	found := false
	href = reTemplate.ReplaceAllStringFunc(href, func(expr string) string {
		m := reTemplate.FindStringSubmatch(expr)
		for name := range strings.SplitSeq(m[2], ",") {
			name, _, _ = strings.Cut(strings.TrimSuffix(name, "*"), ":")
			if found || !slices.Contains([]string{"query", "q", "search", "searchTerms"}, name) {
				continue
			}
			found = true
			switch m[1] {
			case "?", "&", ";":
				return m[1] + name + "=" + terms
			case "+":
				return terms
			}
			return m[1] + terms
		}
		return ""
	})
	if !found {
		return ""
	}
	return strings.Replace(resolve(base, href), terms, "{searchTerms}", 1)
}
