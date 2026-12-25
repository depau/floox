package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/depau/floox/internal/opds"
	"github.com/depau/floox/internal/web"
	"github.com/uptrace/bun"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

const perPage = 24

// feedTimeout bounds what a page waits for one feed. A page can need several
// from a catalogue; pageTimeout bounds them together, below the 60 seconds
// many reverse proxies allow.
var (
	feedTimeout = 20 * time.Second
	pageTimeout = 55 * time.Second
)

type chip struct {
	Label, URL string
	Current    bool
}
type result struct {
	ID, Title, Author, Series, Source, Formats, Year, Language, Cover string
	Pages                                                             int
	// Pending marks a card shown before its book's feed arrived.
	InLibrary, Pending bool
}
type storeData struct {
	Base, Query                                  string
	Chips                                        []chip
	Results                                      []result
	Unavailable                                  []string
	Pager                                        web.Pager
	Pending                                      bool
	FragmentURL, FullURL, DetailsURL, RefreshURL string
	// Focus opens the search field, from the tablet's Search banner.
	Focus bool
}
type format struct {
	Index       int
	Name, Label string
}
type edition struct {
	chip
	InLibrary bool
}
type bookData struct {
	Base, ID, Source, Title, Author, Summary, Cover, Added, RefreshURL string
	// Editions is empty for a book with one; Edition is the shown one's number.
	Editions  []edition
	Edition   int
	Formats   []format
	Kinds     []string
	AlsoIn    []chip
	Meta      [][2]string
	InLibrary bool
	Error     string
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

// coverURL is the entry's image the Store proxies; inline data: images are
// catalogue icons, not covers.
func coverURL(e opds.Entry) string {
	for _, u := range []string{e.Cover, e.Thumbnail} {
		if u != "" && !strings.HasPrefix(u, "data:") {
			return u
		}
	}
	return ""
}
func cover(base, id string, e opds.Entry) string {
	if coverURL(e) == "" {
		return ""
	}
	return base + "/cover/" + id
}

// refreshEvery is how often one user may make the Store bypass its feed cache.
var refreshEvery = 30 * time.Second

func (s *Service) refreshAllowed(userID string) bool {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if s.refreshed == nil {
		s.refreshed = map[string]time.Time{}
	}
	now := time.Now()
	if now.Sub(s.refreshed[userID]) < refreshEvery {
		return false
	}
	s.refreshed[userID] = now
	return true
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
	data := storeData{Base: base, Query: q, Focus: tablet != nil && r.URL.Query().Get("focus") == "search", Chips: []chip{{Label: "All sources", URL: link("", 1), Current: selected == ""}}}
	for _, p := range providers {
		data.Chips = append(data.Chips, chip{Label: p.Name, URL: link(p.ID, 1), Current: selected == p.ID})
	}
	if data.Focus && q == "" {
		// The Search banner opens on the search field alone.
		web.Render(w, 200, "store", s.page(r, "Store", data))
		return
	}
	fragment := tablet == nil && r.URL.Query().Get("fragment") == "1"
	full := r.URL.Query().Get("full") == "1"
	refresh := r.URL.Query().Get("refresh") == "1"
	if tablet == nil {
		data.RefreshURL = withQuery(link(selected, n), "refresh")
	}
	if tablet == nil && !fragment && !full {
		data.Pending = true
		data.FragmentURL = withQuery(link(selected, n), "fragment")
		data.FullURL = withQuery(link(selected, n), "full")
		if refresh {
			// A refresh loads the complete page in one request.
			data.FragmentURL = withQuery(withQuery(data.FragmentURL, "details"), "refresh")
			data.FullURL = withQuery(data.FullURL, "refresh")
		}
		web.Render(w, 200, "store", s.page(r, "Store", data))
		return
	}
	// The first fragment shows cards from the listing alone; store.js then
	// asks for the details, which need one feed per book on some catalogues.
	shallow := fragment && r.URL.Query().Get("details") != "1"
	refresh = refresh && !shallow && s.refreshAllowed(userID)
	type found struct {
		p provider
		e opds.Entry
	}
	need := n*perPage + 1
	if selected != "" {
		providers = slices.DeleteFunc(providers, func(p provider) bool { return p.ID != selected })
	}
	lists, errs := make([][]found, len(providers)), make([]error, len(providers))
	var wg sync.WaitGroup
	for i, p := range providers {
		wg.Go(func() {
			c, err := s.client(p)
			if err == nil {
				c.Refresh, c.Wait = refresh, feedTimeout
				tctx, cancel := context.WithTimeout(ctx, pageTimeout)
				defer cancel()
				err = walk(tctx, c, q, shallow, func(e opds.Entry) (bool, error) {
					lists[i] = append(lists[i], found{p, e})
					return len(lists[i]) < need, nil
				})
			}
			errs[i] = err
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			data.Unavailable = append(data.Unavailable, providers[i].Name)
			if ctx.Err() == nil {
				slog.Warn("catalogue unavailable", "name", providers[i].Name, "error", feedProblem(err))
			}
		}
	}
	// The catalogues take turns, or the first one would fill every page.
	var all []found
	for i, more := 0, true; more && len(all) < need; i++ {
		more = false
		for _, list := range lists {
			if i < len(list) {
				all, more = append(all, list[i]), true
			}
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
		res := result{ID: row.ID, Title: f.e.Title, Author: strings.Join(f.e.Authors, ", "), Series: series(f.e), Source: f.p.Name, Formats: formats(f.e), Year: year(f.e.Published), Language: languageName(f.e.Language), Pages: f.e.Pages, Cover: cover(base, row.ID, f.e), InLibrary: added > 0}
		if len(f.e.Acquisitions) == 0 && !f.e.Free {
			res.Pending = true
			// gutenberg.org puts a listed book's author in its text.
			if res.Author == "" && len(f.e.Summary) <= 80 {
				res.Author = f.e.Summary
			}
			data.DetailsURL = withQuery(withQuery(link(selected, n), "fragment"), "details")
		}
		data.Results = append(data.Results, res)
	}
	// Catalogues don't say how many books they have. One that ran out of time
	// has more: what it sent so far is kept, so the next page gets further.
	late := end > start && slices.ContainsFunc(errs, func(err error) bool { return errors.Is(err, context.DeadlineExceeded) })
	data.Pager = web.Pager{Page: n, Pages: n, URL: link(selected, 1)}
	if len(all) > end || late {
		data.Pager.Pages, data.Pager.Open = n+1, true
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
	refresh := r.URL.Query().Get("refresh") == "1" && s.refreshAllowed(userID)
	var unreachable error
	if e, unreachable = s.fill(ctx, p, e, refresh); unreachable != nil {
		s.logError("store book details failed", unreachable)
	}
	d := bookData{Base: base, ID: id, Source: p.Name, Title: e.Title, Author: strings.Join(e.Authors, ", "), Summary: e.Summary, Cover: cover(base, id, e), RefreshURL: r.URL.Path + "?refresh=1"}
	if unreachable != nil && len(e.Acquisitions) == 0 {
		d.Error = "Could not reach " + p.Name + "."
	} else if len(e.Acquisitions) == 0 {
		d.Error = "This book has no file to download."
	}
	hrefs := make([]string, len(e.Acquisitions))
	for i, a := range e.Acquisitions {
		hrefs[i] = a.Href
	}
	var rows []ExternalBook
	if err = s.DB.NewSelect().Model(&rows).Where("user_id = ? AND source_id = ? AND (opds_id = ? OR download_url IN (?))", userID, p.ID, row.OpdsID, bun.In(hrefs)).Order("added_at").Scan(ctx); err != nil {
		return d, err
	}
	// The page opens on the edition added last, else on the first.
	eds, shown := editions(e), 0
	added := make([]int64, len(eds))
	for _, b := range rows {
		shown = editionOf(eds, fileOf(e, b))
		added[shown] = b.AddedAt
	}
	if len(eds) > 1 {
		if n, err := strconv.Atoi(r.URL.Query().Get("edition")); err == nil && n > 0 && n <= len(eds) {
			shown = n - 1
		}
		d.Edition = shown + 1
		d.RefreshURL = fmt.Sprintf("%s?edition=%d&refresh=1", r.URL.Path, d.Edition)
		for i, label := range editionLabels(e) {
			d.Editions = append(d.Editions, edition{chip{Label: label, URL: fmt.Sprintf("%s/book/%s?edition=%d#editions", base, id, i+1), Current: i == shown}, added[i] > 0})
		}
	}
	ed, first := eds[shown], 0
	for _, before := range eds[:shown] {
		first += before.Files
	}
	d.InLibrary = added[shown] > 0
	if d.InLibrary {
		d.Added = time.UnixMilli(added[shown]).In(web.Location(r)).Format("2 Jan, 15:04")
	}
	for i, a := range e.Acquisitions[first : first+ed.Files] {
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
		d.Formats = append(d.Formats, format{first + i, a.Format, label})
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
	add("Publisher", ed.Publisher)
	if !ed.Published.IsZero() {
		add("Published", ed.Published.Format("2 January 2006"))
	}
	add("Language", languageName(e.Language))
	add("Series", series(e))
	if ed.Pages > 0 {
		add("Pages", strconv.Itoa(ed.Pages))
	}
	add("Subjects", strings.Join(e.Subjects, " · "))
	add("ISBN", ed.ISBN)
	return d, nil
}

// editionOf returns which edition holds the file at index file.
func editionOf(eds []opds.Edition, file int) int {
	for i, ed := range eds {
		if file < ed.Files {
			return i
		}
		file -= ed.Files
	}
	return 0
}

// editionLabels names each edition of e by the first details that tell it from
// the others: publisher and year, then its first file's title, then its size.
func editionLabels(e opds.Entry) []string {
	eds := editions(e)
	details := make([][4]string, len(eds))
	formats := make([]string, len(eds))
	file := 0
	for i, ed := range eds {
		a := e.Acquisitions[file]
		file += ed.Files
		formats[i] = a.Format
		details[i] = [4]string{join(ed.Publisher, year(ed.Published)), a.Title, "", fmt.Sprintf("Edition %d", i+1)}
		if a.Size > 0 {
			details[i][2] = size(a.Size)
		}
	}
	labels := make([]string, len(eds))
	for k := range details[0] {
		next := slices.Clone(labels)
		for i := range eds {
			alone, differs := true, false
			for j := range eds {
				if j != i && labels[j] == labels[i] {
					alone = false
					differs = differs || details[j][k] != details[i][k]
				}
			}
			if !differs && !(alone && labels[i] == "") {
				continue
			}
			detail := details[i][k]
			next[i] = join(labels[i], detail)
			// A link title can repeat the publisher and the year.
			missing := func(part string) bool { return !strings.Contains(detail, part) }
			if detail != "" && !slices.ContainsFunc(strings.Split(labels[i], " · "), missing) {
				next[i] = detail
			}
		}
		labels = next
	}
	for i, f := range formats {
		if !strings.Contains(strings.ToUpper(labels[i]), strings.ToUpper(f)) {
			labels[i] = join(labels[i], f)
		}
	}
	return labels
}

func join(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + " · " + b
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
	if message != "" {
		d.Error = message
	}
	p := s.page(r, d.Title, d)
	p.Crumbs = []web.Crumb{{Label: "Store", URL: d.Base}, {Label: d.Title}}
	web.Render(w, status, "store_book", p)
}
func (s *Service) bookPage(w http.ResponseWriter, r *http.Request) { s.renderBook(w, r, 200, "") }
func (s *Service) addBook(w http.ResponseWriter, r *http.Request) {
	userID, base, _, _ := s.viewer(r)
	index, _ := strconv.Atoi(r.PostForm.Get("format"))
	// A slow source can outlast the browser's or a proxy's patience: the book is
	// added anyway.
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	if _, err := s.Add(ctx, userID, r.PathValue("id"), index); err != nil {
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
	u := coverURL(e)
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
