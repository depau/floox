package books

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/thumb"
	"github.com/depau/floox/internal/web"
)

// StatisticsURL shows the Books/Statistics switch when reading statistics
// register their view.
var StatisticsURL string

// ReadingSummary, when set by reading statistics, returns the book page's
// "Started … · N h M min read" line ("" hides it).
var ReadingSummary func(ctx context.Context, userID, bookID string, loc *time.Location) (string, error)

// Register installs the Library as the landing page.
func Register(srv *web.Server, j *journal.Journal, devices *device.Service) *Service {
	s := New(srv.DB, j, devices)
	limited := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, maxBook+1<<20)
			next.ServeHTTP(w, r)
		})
	}
	srv.Register(web.RailItem{Key: "library", Label: "Library", URL: "/library"},
		web.Route{Pattern: "GET /library", Handler: srv.Require(http.HandlerFunc(s.library))},
		web.Route{Pattern: "POST /library", Handler: limited(srv.Require(http.HandlerFunc(s.upload)))},
		web.Route{Pattern: "POST /library/selected", Handler: srv.Require(http.HandlerFunc(s.selected))},
		web.Route{Pattern: "POST /library/{id}/file", Handler: limited(srv.Require(http.HandlerFunc(s.addFile)))},
		web.Route{Pattern: "GET /library/{id}", Handler: srv.Require(http.HandlerFunc(s.book))},
		web.Route{Pattern: "POST /library/{id}", Handler: srv.Require(http.HandlerFunc(s.change))},
		web.Route{Pattern: "GET /library/{id}/download", Handler: srv.Require(http.HandlerFunc(s.download))},
		web.Route{Pattern: "GET /library/{id}/annotations.md", Handler: srv.Require(http.HandlerFunc(s.downloadAnnotations))},
		web.Route{Pattern: "GET /library/{id}/cover", Handler: srv.Require(http.HandlerFunc(s.coverImage))})
	s.server = srv
	return s
}

type libraryView struct {
	Listing
	Statistics, Notice string
	UndoFrom, UndoTo   string // of a removal just done
	ManyShelves        bool
	People             []web.Person
}

// shelfDialog and sendDialog are the "Move to shelf" and "Send to…" dialogs.
type shelfDialog struct {
	Shelves []Shelf
	Current string
	Any     bool // the books can be on different shelves: none is preselected
}
type sendDialog struct {
	People   []web.Person
	Note     string
	Required bool // not in the Library, whose other buttons submit the same form
}

func (v libraryView) ShelfDialog() shelfDialog { return shelfDialog{v.Shelves, "", true} }
func (v bookView) ShelfDialog() shelfDialog    { return shelfDialog{v.Shelves, v.Shelf, false} }
func (v libraryView) SendDialog() sendDialog {
	return sendDialog{v.People, "They get their own copies. You can't take them back.", false}
}
func (v bookView) SendDialog() sendDialog {
	return sendDialog{v.People, "They get their own copy. You can't take it back.", true}
}

func (s *Service) library(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	query := q.Get("q")
	if len(query) > 200 {
		query = query[:200]
	}
	l, err := s.List(r.Context(), web.UserFrom(r.Context()).ID, Filter{Status: q.Get("status"), Shelf: q.Get("shelf"), Query: query, Sort: q.Get("sort"), Page: page})
	if err != nil {
		http.Error(w, "Could not load the library.", 500)
		return
	}
	v := libraryView{Listing: l, Statistics: StatisticsURL, Notice: libraryNotice(q), ManyShelves: len(l.Shelves) > 8}
	if q.Get("notice") == "removed" {
		v.UndoFrom, v.UndoTo = q.Get("from"), q.Get("to")
	}
	if v.People, err = web.People(r.Context(), s.db, web.UserFrom(r.Context()).ID); err != nil {
		http.Error(w, "Could not load the library.", 500)
		return
	}
	p := s.server.Page(r, "Library", "library", v)
	p.Crumbs = []web.Crumb{{Label: "Library"}, {Label: "Books"}}
	web.Render(w, 200, "library", p)
}

func (s *Service) upload(w http.ResponseWriter, r *http.Request) {
	file, header, err := r.FormFile("book")
	notice := "invalid"
	if err == nil {
		defer file.Close()
		var id string
		id, err = s.Upload(r.Context(), web.UserFrom(r.Context()).ID, path.Base(header.Filename), file)
		switch {
		case err == nil:
			http.Redirect(w, r, "/library/"+url.PathEscape(id), http.StatusSeeOther)
			return
		case errors.Is(err, ErrConflict):
			notice = "conflict"
		case errors.Is(err, ErrUnavailable):
			notice = "unavailable"
		case !errors.Is(err, ErrInvalid):
			http.Error(w, "Could not upload the book.", 500)
			return
		}
	}
	http.Redirect(w, r, "/library?notice="+notice, http.StatusSeeOther)
}

// addFile stores the file of a book only a tablet had.
func (s *Service) addFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	file, _, err := r.FormFile("book")
	if err != nil {
		err = ErrInvalid
	} else {
		defer file.Close()
		var raw []byte
		if raw, err = io.ReadAll(file); err == nil {
			var added string
			if added, err = s.AddFile(r.Context(), web.UserFrom(r.Context()).ID, id, raw); added != "" {
				id = added
			}
		}
	}
	notice := "fileadded"
	switch {
	case errors.Is(err, ErrOtherFile):
		notice = "otherfile"
	case errors.Is(err, ErrInvalid):
		notice = "invalid"
	case errors.Is(err, ErrConflict):
		notice = "conflict"
	case errors.Is(err, ErrUnavailable):
		notice = "unavailable"
	case err != nil:
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/library/"+url.PathEscape(id)+"?notice="+notice, http.StatusSeeOther)
}

type mark struct{ Quote, Note, Title, Meta string }
type bookView struct {
	Book
	Shelves                       []Shelf
	ShelfName, Reading, Notice    string
	FileProblem                   string
	Highlights, Bookmarks         []mark
	HighlightCount, BookmarkCount int
	HighlightPager, BookmarkPager web.Pager
	People                        []web.Person
	SentBy                        string
}

const markPage = 50

func (s *Service) book(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), web.UserFrom(r.Context()).ID
	b, err := s.Get(ctx, user, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	notice := r.URL.Query().Get("notice")
	v := bookView{Book: b, Notice: cmp.Or(sendNotices[notice], map[string]string{"moved": "Moved.", "fileadded": "File added.",
		"shelf": ErrShelfName.Error(), "unavailable": ErrUnavailable.Error()}[notice])}
	if !b.Downloadable() {
		v.FileProblem = map[string]string{"otherfile": "This isn't the same file as the one on your tablet. Choose " + b.Filename + ".",
			"invalid": ErrInvalid.Error(), "conflict": ErrConflict.Error()}[notice]
	}
	if v.People, err = web.People(ctx, s.db, user); err == nil {
		v.SentBy, err = web.SentBy(ctx, s.db, user, b.ID)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if v.Shelves, err = s.Shelves(ctx, user); err != nil {
		s.fail(w, r, err)
		return
	}
	for _, sh := range v.Shelves {
		if sh.ID == b.Shelf {
			v.ShelfName = sh.Name
		}
	}
	if ReadingSummary != nil {
		if v.Reading, err = ReadingSummary(ctx, user, b.ID, web.Location(r)); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	q := r.URL.Query()
	q.Del("notice")
	for _, list := range []struct {
		mode, key  string
		out        *[]mark
		count      *int
		pagerField *web.Pager
	}{{"1", "highlights", &v.Highlights, &v.HighlightCount, &v.HighlightPager}, {"2", "bookmarks", &v.Bookmarks, &v.BookmarkCount, &v.BookmarkPager}} {
		number, _ := strconv.Atoi(r.URL.Query().Get(list.key))
		number = max(min(number, 1000000), 1)
		*list.out, *list.count, err = s.marks(ctx, user, b.ID, list.mode, number, web.Location(r))
		if err != nil {
			s.fail(w, r, err)
			return
		}
		*list.pagerField = pager(number, *list.count, markPage, b.URL+"?"+q.Encode()+"#"+list.key, list.key)
	}
	p := s.server.Page(r, b.Title, "library", v)
	p.Crumbs = []web.Crumb{{Label: "Library", URL: "/library"}, {Label: b.Title}}
	web.Render(w, 200, "book", p)
}

// marks pages a book's live annotations (mode 1) or bookmarks (mode 2).
func (s *Service) marks(ctx context.Context, userID, book, mode string, page int, loc *time.Location) ([]mark, int, error) {
	where := "user_id = ? AND parent = ? AND " + s.live("docs", mode)
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM docs WHERE "+where, userID, book).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT body FROM docs WHERE "+where+" ORDER BY updated_at DESC, doc_id LIMIT ? OFFSET ?", userID, book, markPage, (page-1)*markPage)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []mark
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			return nil, 0, err
		}
		m, err := decode([]byte(raw))
		if err != nil {
			return nil, 0, err
		}
		meta := ""
		if p := text(m, "pageNumber"); p != "" {
			meta = "p. " + p + " · "
		}
		if at := number(m, "updatedAt"); at > 0 {
			meta += time.UnixMilli(at).In(loc).Format("2 Jan 2006")
		}
		out = append(out, mark{Quote: text(m, "quote"), Note: text(m, "note"), Title: text(m, "title"), Meta: meta})
	}
	return out, total, rows.Err()
}

func annotationsName(b Book) string {
	return strings.NewReplacer("/", "_", "\\", "_").Replace(b.Title) + ".md"
}

func (s *Service) downloadAnnotations(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), web.UserFrom(r.Context()).ID
	b, err := s.get(ctx, user, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	text, _, err := s.annotations(ctx, user, b, web.Location(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": annotationsName(b)}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	io.WriteString(w, text)
}

// annotations writes the book's highlights, notes and bookmarks as Markdown,
// in page order, and counts them.
func (s *Service) annotations(ctx context.Context, user string, b Book, loc *time.Location) (string, int, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT body FROM docs WHERE user_id = ? AND parent = ? AND "+s.live("docs", "1", "2"), user, b.ID)
	if err != nil {
		return "", 0, err
	}
	defer rows.Close()
	var marks []map[string]any
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			return "", 0, err
		}
		m, err := decode([]byte(raw))
		if err != nil {
			return "", 0, err
		}
		marks = append(marks, m)
	}
	if err = rows.Err(); err != nil {
		return "", 0, err
	}
	at := func(m map[string]any) int64 {
		if t := number(m, "createdAt"); t > 0 {
			return t
		}
		return number(m, "updatedAt")
	}
	sort.SliceStable(marks, func(i, j int) bool {
		if a, b := number(marks[i], "pageNumber"), number(marks[j], "pageNumber"); a != b {
			return a < b
		}
		return at(marks[i]) < at(marks[j])
	})
	meta := func(m map[string]any, first string) string {
		var parts []string
		for _, p := range []string{first, text(m, "chapter")} {
			if p != "" && (len(parts) == 0 || parts[0] != p) {
				parts = append(parts, p)
			}
		}
		if p := text(m, "pageNumber"); p != "" {
			parts = append(parts, "p. "+p)
		}
		if t := at(m); t > 0 {
			parts = append(parts, time.UnixMilli(t).In(loc).Format("2 Jan 2006"))
		}
		return strings.Join(parts, " · ")
	}
	var out, bookmarks strings.Builder
	fmt.Fprintf(&out, "# %s\n\n", b.Title)
	if b.Author != "" {
		fmt.Fprintf(&out, "%s\n\n", b.Author)
	}
	highlights := false
	for _, m := range marks {
		if text(m, "modeType") == "2" {
			fmt.Fprintf(&bookmarks, "- %s\n", meta(m, text(m, "title")))
			continue
		}
		if !highlights {
			out.WriteString("## Highlights\n\n")
			highlights = true
		}
		if q := strings.TrimSpace(text(m, "quote")); q != "" {
			fmt.Fprintf(&out, "> %s\n\n", strings.ReplaceAll(q, "\n", "\n> "))
		}
		if n := strings.TrimSpace(text(m, "note")); n != "" {
			fmt.Fprintf(&out, "%s\n\n", n)
		}
		if line := meta(m, ""); line != "" {
			fmt.Fprintf(&out, "*%s*\n\n", line)
		}
	}
	if bookmarks.Len() > 0 {
		fmt.Fprintf(&out, "## Bookmarks\n\n%s", bookmarks.String())
	}
	return out.String(), len(marks), nil
}

func (s *Service) change(w http.ResponseWriter, r *http.Request) {
	ctx, user, id := r.Context(), web.UserFrom(r.Context()).ID, r.PathValue("id")
	var err error
	target := "/library/" + url.PathEscape(id) + "?notice=moved"
	switch r.PostForm.Get("action") {
	case "move":
		var shelf string
		if shelf, err = s.chosenShelf(ctx, user, r.PostForm); err == nil {
			err = s.MoveToShelf(ctx, user, id, shelf)
		} else if errors.Is(err, ErrShelfName) {
			target, err = "/library/"+url.PathEscape(id)+"?notice=shelf", nil
		}
	case "remove":
		var b Book
		if b, err = s.get(ctx, user, id); err == nil {
			var undo url.Values
			undo, err = s.removeAll(ctx, user, []Book{b})
			target = "/library?notice=removed&" + undo.Encode()
		}
	case "send":
		// A slow source can outlast the browser's patience: the book is sent anyway.
		err = s.Send(context.WithoutCancel(ctx), user, r.PostForm.Get("to"), id)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		notice := sendNotice(err)
		if notice == "failed" || notice == "source" {
			slog.Warn("sending a book failed", "error", err)
		}
		target, err = "/library/"+url.PathEscape(id)+"?notice="+notice, nil
	default:
		http.Error(w, "Unknown action.", 400)
		return
	}
	if errors.Is(err, ErrUnavailable) {
		target = "/library/" + url.PathEscape(id) + "?notice=unavailable"
	} else if err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Service) download(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), web.UserFrom(r.Context()).ID
	b, err := s.Get(ctx, user, r.PathValue("id"))
	if err == nil && (b.key == "" || s.device == nil) {
		err = sql.ErrNoRows
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	name := fileName(b, b.key)
	contentType, disposition := downloadType(name), mime.FormatMediaType("attachment", map[string]string{"filename": name})
	if s.redirectDownloads(w, r, b.key, contentType, disposition) {
		return
	}
	body, err := s.device.Open(ctx, user, b.key)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	io.Copy(w, body)
}

// redirectDownloads answers a presigned-GET 302 when downloads are configured
// to redirect and the store can presign; it reports whether it answered.
// Tablet OSS endpoints never come here: their SDK follows no redirects.
func (s *Service) redirectDownloads(w http.ResponseWriter, r *http.Request, key, contentType, disposition string) bool {
	if s.server == nil || !s.server.Config.S3DownloadsRedirect || s.device == nil {
		return false
	}
	url, ok, err := s.device.PresignObject(r.Context(), web.UserFrom(r.Context()).ID, key, contentType, disposition, 15*time.Minute)
	if err != nil {
		s.fail(w, r, err)
		return true
	}
	if ok {
		http.Redirect(w, r, url, http.StatusFound)
		return true
	}
	return false
}

// downloadType never lets an uploaded page run in the browser.
func downloadType(name string) string {
	switch format(name) {
	case "html", "htm", "md", "txt":
		return "application/octet-stream"
	}
	return contentType(name)
}

func (s *Service) coverImage(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), web.UserFrom(r.Context()).ID
	b, err := s.get(ctx, user, r.PathValue("id"))
	if err == nil {
		err = s.cover(ctx, user, &b)
	}
	if err == nil && (b.coverVersion == "" || s.device == nil) {
		err = sql.ErrNoRows
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	thumb.Serve(w, r, s.server.Config.DataDir, thumb.Image{UserID: user, Version: b.coverVersion, ContentType: b.coverType,
		Open: func(ctx context.Context) (io.ReadCloser, error) {
			return s.device.OpenVersion(ctx, user, b.coverVersion)
		}})
}

func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	http.Error(w, "Could not load the book.", 500)
}
