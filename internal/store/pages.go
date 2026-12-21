package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/depau/floox/internal/opds"
	"github.com/depau/floox/internal/web"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

const perPage = 24

type chip struct {
	Label, URL string
	Current    bool
}
type result struct {
	ID, Title, Author, Series, Source, Formats, Year, Language, Cover string
	Pages                                                             int
	InLibrary                                                         bool
}
type storeData struct {
	Base, Query          string
	Chips                []chip
	Results              []result
	Unavailable          []string
	Pager                web.Pager
	Pending              bool
	FragmentURL, FullURL string
}
type format struct {
	Index       int
	Name, Label string
}
type bookData struct {
	Base, ID, Source, Title, Author, Summary, Cover, Added string
	Formats                                                []format
	Kinds                                                  []string
	AlsoIn                                                 []chip
	Meta                                                   [][2]string
	InLibrary                                              bool
	Error                                                  string
}

// viewer resolves the browser or tablet Store session.
func (s *Service) viewer(r *http.Request) (userID, base, theme string, tablet *tabletSession) {
	if t, ok := r.Context().Value(tabletKey{}).(*tabletSession); ok {
		return t.UserID, "/store/t", "eink", t
	}
	return web.UserFrom(r.Context()).ID, "/store", "", nil
}
func (s *Service) page(r *http.Request, title string, data any) *web.Page {
	p := s.server.Page(r, title, "store", data)
	if _, _, theme, t := s.viewer(r); t != nil {
		p.Theme = theme
		p.CSRF = t.CSRF
		p.Bare = true
		// The tablet header names the account the Store adds books to.
		var name string
		if s.DB.QueryRowContext(r.Context(), "SELECT name FROM users WHERE id = ?", t.UserID).Scan(&name) == nil {
			p.User = &web.UserView{ID: t.UserID, Name: name}
		}
	}
	return p
}
func year(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return strconv.Itoa(t.Year())
}
func formats(e opds.Entry) string {
	var out []string
	for _, a := range e.Acquisitions {
		if !slices.Contains(out, a.Format) {
			out = append(out, a.Format)
		}
	}
	return strings.Join(out, " · ")
}

// languageName turns a feed's language code ("en") into its English name.
func languageName(code string) string {
	tag, err := language.Parse(code)
	if err != nil {
		return code
	}
	return cmp.Or(display.English.Languages().Name(tag), code)
}
func series(e opds.Entry) string {
	if e.Series == "" {
		return ""
	}
	if e.SeriesIndex > 0 {
		return fmt.Sprintf("%s #%g", e.Series, e.SeriesIndex)
	}
	return e.Series
}
func cover(base, id string, e opds.Entry) string {
	if e.Thumbnail == "" && e.Cover == "" {
		return ""
	}
	return base + "/cover/" + id
}
func (s *Service) inLibrary(ctx context.Context, userID, sourceID, opdsID string) (int64, error) {
	var added sql.NullInt64
	err := s.DB.QueryRowContext(ctx, "SELECT max(added_at) FROM external_books WHERE user_id = ? AND source_id = ? AND opds_id = ?", userID, sourceID, opdsID).Scan(&added)
	return added.Int64, err
}

func withQuery(u, key string) string {
	if strings.Contains(u, "?") {
		return u + "&" + key + "=1"
	}
	return u + "?" + key + "=1"
}
func (s *Service) storePage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, base, _, tablet := s.viewer(r)
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	selected := r.URL.Query().Get("source")
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if n < 1 {
		n = 1
	}
	providers, err := s.providers(ctx, userID)
	if err != nil {
		http.Error(w, "Could not load the Store.", 500)
		return
	}
	link := func(source string, page int) string {
		v := url.Values{}
		if q != "" {
			v.Set("q", q)
		}
		if source != "" {
			v.Set("source", source)
		}
		if page > 1 {
			v.Set("page", strconv.Itoa(page))
		}
		if len(v) == 0 {
			return base
		}
		return base + "?" + v.Encode()
	}
	data := storeData{Base: base, Query: q, Chips: []chip{{Label: "All sources", URL: link("", 1), Current: selected == ""}}}
	for _, p := range providers {
		data.Chips = append(data.Chips, chip{Label: p.Name, URL: link(p.ID, 1), Current: selected == p.ID})
	}
	fragment := tablet == nil && r.URL.Query().Get("fragment") == "1"
	full := r.URL.Query().Get("full") == "1"
	if tablet == nil && !fragment && !full {
		data.Pending = true
		data.FragmentURL = withQuery(link(selected, n), "fragment")
		data.FullURL = withQuery(link(selected, n), "full")
		web.Render(w, 200, "store", s.page(r, "Store", data))
		return
	}
	type found struct {
		p provider
		e opds.Entry
	}
	var all []found
	need := n*perPage + 1
	for _, p := range providers {
		if (selected != "" && selected != p.ID) || len(all) >= need {
			continue
		}
		c, err := s.client(p)
		if err == nil {
			tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			err = walk(tctx, c, q, func(e opds.Entry) (bool, error) { all = append(all, found{p, e}); return len(all) < need, nil })
			cancel()
		}
		if err != nil {
			data.Unavailable = append(data.Unavailable, p.Name)
		}
	}
	start := min((n-1)*perPage, len(all))
	end := min(start+perPage, len(all))
	for _, f := range all[start:end] {
		row, err := s.cache(ctx, f.p, f.e)
		if err != nil {
			http.Error(w, "Could not load the Store.", 500)
			return
		}
		added, err := s.inLibrary(ctx, userID, f.p.ID, row.OpdsID)
		if err != nil {
			http.Error(w, "Could not load the Store.", 500)
			return
		}
		data.Results = append(data.Results, result{ID: row.ID, Title: f.e.Title, Author: strings.Join(f.e.Authors, ", "), Series: series(f.e), Source: f.p.Name, Formats: formats(f.e), Year: year(f.e.Published), Language: languageName(f.e.Language), Pages: f.e.Pages, Cover: cover(base, row.ID, f.e), InLibrary: added > 0})
	}
	data.Pager = web.Pager{Page: n, Pages: n}
	if len(all) > end {
		data.Pager.Pages = n + 1
		data.Pager.NextURL = link(selected, n+1)
	}
	if n > 1 {
		data.Pager.PrevURL = link(selected, n-1)
	}
	page := s.page(r, "Store", data)
	if fragment {
		web.Render(w, 200, "store_fragment", page)
		return
	}
	web.Render(w, 200, "store", page)
}
func (s *Service) bookData(r *http.Request, id string) (bookData, error) {
	ctx := r.Context()
	userID, base, _, _ := s.viewer(r)
	row, e, p, err := s.cached(ctx, userID, id)
	if err != nil {
		return bookData{}, err
	}
	d := bookData{Base: base, ID: id, Source: p.Name, Title: e.Title, Author: strings.Join(e.Authors, ", "), Summary: e.Summary, Cover: cover(base, id, e)}
	added, err := s.inLibrary(ctx, userID, p.ID, row.OpdsID)
	if err != nil {
		return d, err
	}
	d.InLibrary = added > 0
	if added > 0 {
		d.Added = time.UnixMilli(added).Format("2 Jan, 15:04")
	}
	for i, a := range e.Acquisitions {
		label := a.Format
		if a.Title != "" {
			label = a.Title
			if !strings.Contains(strings.ToUpper(a.Title), strings.ToUpper(a.Format)) {
				label = a.Format + " · " + a.Title
			}
		}
		if a.Pages > 0 {
			label += " · " + strconv.Itoa(a.Pages) + " pages"
		}
		if a.Size > 0 {
			label += " · " + size(a.Size)
		}
		d.Formats = append(d.Formats, format{i, a.Format, label})
		if !slices.Contains(d.Kinds, a.Format) {
			d.Kinds = append(d.Kinds, a.Format)
		}
	}
	var others []entryRow
	if err = s.DB.NewSelect().Model(&others).Where("match_key = ? AND id <> ? AND (owner_id = '' OR owner_id = ?)", row.MatchKey, id, userID).Scan(ctx); err != nil {
		return d, err
	}
	for _, o := range others {
		if op, err := s.provider(ctx, userID, o.SourceID); err == nil && op.ID != p.ID {
			d.AlsoIn = append(d.AlsoIn, chip{Label: op.Name, URL: base + "/book/" + o.ID})
		}
	}
	add := func(k, v string) {
		if v != "" {
			d.Meta = append(d.Meta, [2]string{k, v})
		}
	}
	add("Publisher", e.Publisher)
	if !e.Published.IsZero() {
		add("Published", e.Published.Format("2 January 2006"))
	}
	add("Language", languageName(e.Language))
	add("Series", series(e))
	if e.Pages > 0 {
		add("Pages", strconv.Itoa(e.Pages))
	}
	add("Subjects", strings.Join(e.Subjects, " · "))
	add("ISBN", e.ISBN)
	return d, nil
}
func size(n int64) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", max(1, n>>10))
}
func (s *Service) renderBook(w http.ResponseWriter, r *http.Request, status int, message string) {
	d, err := s.bookData(r, r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Could not load this book.", 500)
		return
	}
	d.Error = message
	p := s.page(r, d.Title, d)
	p.Crumbs = []web.Crumb{{Label: "Store", URL: d.Base}, {Label: d.Title}}
	web.Render(w, status, "store_book", p)
}
func (s *Service) bookPage(w http.ResponseWriter, r *http.Request) { s.renderBook(w, r, 200, "") }
func (s *Service) addBook(w http.ResponseWriter, r *http.Request) {
	userID, base, _, _ := s.viewer(r)
	index, _ := strconv.Atoi(r.PostForm.Get("format"))
	if _, err := s.Add(r.Context(), userID, r.PathValue("id"), index); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		s.logError("store add failed", err)
		s.renderBook(w, r, 502, "Could not add this book. Try again later.")
		return
	}
	http.Redirect(w, r, base+"/added/"+r.PathValue("id"), 303)
}

// cover proxies the image so credentials for personal sources stay on the server.
func (s *Service) coverImage(w http.ResponseWriter, r *http.Request) {
	userID, _, _, _ := s.viewer(r)
	_, e, p, err := s.cached(r.Context(), userID, r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	u := e.Cover
	if u == "" {
		u = e.Thumbnail
	}
	c, err := s.client(p)
	if err != nil || u == "" {
		http.NotFound(w, r)
		return
	}
	img, err := c.Download(r.Context(), u)
	if err != nil {
		http.Error(w, "Cover unavailable.", 502)
		return
	}
	defer img.Body.Close()
	if !strings.HasPrefix(img.ContentType, "image/") || strings.Contains(img.ContentType, "svg") {
		http.Error(w, "Cover unavailable.", 502)
		return
	}
	w.Header().Set("Content-Type", img.ContentType)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	_, _ = io.Copy(w, io.LimitReader(img.Body, 10<<20))
}
