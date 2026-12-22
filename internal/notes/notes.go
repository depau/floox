// Derived from Aragonite Alexandria Server internal/boox/library_browser.go, Apache-2.0.
package notes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/page"
	"github.com/depau/floox/internal/web"
)

// Register installs Notes and observes journal changes and native object uploads.
func Register(srv *web.Server, j *journal.Journal, devices *device.Service, blobs blob.Store, dataDir string) *Service {
	if devices == nil {
		devices = &device.Service{DB: srv.DB, Objects: blobs}
	}
	s := &Service{server: srv, device: devices, journal: j, root: filepath.Join(dataDir, "cache", "pages"), pending: make(map[string]*time.Timer)}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	if j != nil {
		j.OnChange(s.changed)
	}
	devices.OnUpload(s.uploaded)
	srv.Register(web.RailItem{Key: "notes", Label: "Notes", URL: "/notes"},
		web.Route{Pattern: "GET /notes", Handler: srv.Require(http.HandlerFunc(s.list))},
		web.Route{Pattern: "GET /notes/{id}", Handler: srv.Require(http.HandlerFunc(s.viewer))},
		web.Route{Pattern: "POST /notes/{id}", Handler: srv.Require(http.HandlerFunc(s.send))},
		web.Route{Pattern: "GET /notes/{id}/download.pdf", Handler: srv.Require(http.HandlerFunc(s.download))},
		web.Route{Pattern: "GET /notes/{id}/pages/{file}", Handler: srv.Require(http.HandlerFunc(s.image))})
	return s
}

type entry struct {
	ID, Title, URL, Image, Updated string
	Count                          int
	Folder                         bool
}
type listing struct {
	Folders, Notebooks []entry
	Pager              web.Pager
}
type thumb struct {
	Number     int
	URL, Image string
	Current    bool
}
type notebook struct {
	Title, URL, Image, Download string
	Thumbs                      []thumb
	Pager                       web.Pager
	PDFBackground               bool
	Notice, SentBy              string
	People                      []web.Person
}

func pageNumber(r *http.Request) int {
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if n < 1 || n > 1000000 {
		return 1
	}
	return n
}
func imageURL(id string, n, w int, version string) string {
	return fmt.Sprintf("/notes/%s/pages/%d@%d.png?v=%s", url.PathEscape(id), n, w, version)
}

// Entry is a Notes folder or notebook. Count is a folder's notebooks or a
// notebook's pages.
type Entry struct {
	ID, Title string
	Folder    bool
	Count     int
	UpdatedAt int64
	version   string
}

// Notebooks lists one page (24 entries, folders first) of a folder ("" for
// the top level) and how many entries the folder holds.
func (s *Service) Notebooks(ctx context.Context, user, folder string, number int) ([]Entry, int, error) {
	// Native NOTE_TREE status 1 is live; type 0 represents folders, type 1 notebooks.
	const predicate = `user_id = ? AND db_id LIKE '%-NOTE_TREE' AND deleted = FALSE AND status = '1' AND type IN ('0','1') AND parent = ?`
	var total int
	if err := s.server.DB.QueryRowContext(ctx, `SELECT count(*) FROM docs WHERE `+predicate, user, folder).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.server.DB.QueryContext(ctx, `SELECT doc_id,title,type,body,updated_at FROM docs WHERE `+predicate+` ORDER BY type ASC,updated_at DESC,doc_id LIMIT 24 OFFSET ?`, user, folder, (number-1)*24)
	if err != nil {
		return nil, 0, err
	}
	var entries []Entry
	for rows.Next() {
		var e Entry
		var typ, body string
		if err = rows.Scan(&e.ID, &e.Title, &typ, &body, &e.UpdatedAt); err != nil {
			break
		}
		e.Folder = typ == "0"
		if e.Title == "" {
			e.Title = "Untitled"
		}
		if !e.Folder {
			var meta page.Metadata
			meta, err = page.ParseMetadata([]byte(body))
			if err != nil {
				break
			}
			e.Count = len(page.PageIDs(meta.PageNameList))
		}
		entries = append(entries, e)
	}
	readErr := rows.Err()
	rows.Close()
	if err = errors.Join(err, readErr); err != nil {
		return nil, 0, err
	}
	for i, e := range entries {
		if e.Folder {
			err = s.server.DB.QueryRowContext(ctx, `SELECT count(*) FROM docs WHERE user_id = ? AND parent = ? AND db_id LIKE '%-NOTE_TREE' AND type = '1' AND status = '1' AND deleted = FALSE`, user, e.ID).Scan(&entries[i].Count)
		} else if e.Count > 0 {
			var n snapshot
			n, err = s.snapshot(ctx, user, e.ID)
			entries[i].Count, entries[i].version = len(n.ids), n.version
		}
		if err != nil {
			return nil, 0, err
		}
	}
	return entries, total, nil
}

// PagePNG renders (or reads from the cache) one notebook page, numbered from 1.
func (s *Service) PagePNG(ctx context.Context, user, id string, number, width int) ([]byte, error) {
	n, err := s.snapshot(ctx, user, id)
	if err != nil {
		return nil, err
	}
	if number < 1 || number > len(n.ids) {
		return nil, sql.ErrNoRows
	}
	if err = s.ensure(n, n.ids[number-1]); err != nil {
		return nil, err
	}
	return os.ReadFile(s.cachePath(n, n.ids[number-1], width))
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	user := web.UserFrom(r.Context()).ID
	folder := r.URL.Query().Get("folder")
	number := pageNumber(r)
	entries, total, err := s.Notebooks(r.Context(), user, folder, number)
	if err != nil {
		http.Error(w, "Could not load notes.", 500)
		return
	}
	data := listing{}
	loc := web.Location(r)
	thisYear := time.Now().In(loc).Year()
	for _, n := range entries {
		updated, layout := time.UnixMilli(n.UpdatedAt).In(loc), "2 Jan 2006"
		if updated.Year() == thisYear {
			layout = "2 Jan"
		}
		e := entry{ID: n.ID, Title: n.Title, Count: n.Count, Folder: n.Folder, Updated: updated.Format(layout)}
		if e.Folder {
			e.URL = "/notes?folder=" + url.QueryEscape(e.ID)
			data.Folders = append(data.Folders, e)
		} else {
			e.URL = "/notes/" + url.PathEscape(e.ID)
			if e.Count > 0 {
				e.Image = imageURL(e.ID, 1, 468, n.version)
			}
			data.Notebooks = append(data.Notebooks, e)
		}
	}
	pages := (total + 23) / 24
	if pages < 1 {
		pages = 1
	}
	data.Pager = web.Pager{Page: number, Pages: pages}
	values := url.Values{}
	if folder != "" {
		values.Set("folder", folder)
	}
	if number > 1 {
		values.Set("page", strconv.Itoa(number-1))
		data.Pager.PrevURL = "/notes?" + values.Encode()
	}
	if number < pages {
		values.Set("page", strconv.Itoa(number+1))
		data.Pager.NextURL = "/notes?" + values.Encode()
	}
	p := s.server.Page(r, "Notes", "notes", data)
	p.Crumbs = []web.Crumb{{Label: "Notes"}, {Label: "Notebooks"}}
	if folder != "" {
		var title string
		if err = s.server.DB.QueryRowContext(r.Context(), `SELECT title FROM docs WHERE user_id = ? AND doc_id = ? AND type = '0' AND status = '1' AND deleted = FALSE`, user, folder).Scan(&title); err != nil {
			s.fail(w, r, err)
			return
		}
		p.Crumbs = []web.Crumb{{Label: "Notes", URL: "/notes"}, {Label: title}}
	}
	web.Render(w, 200, "notes", p)
}

func (s *Service) viewer(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), web.UserFrom(r.Context()).ID
	n, err := s.snapshot(ctx, user, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	current := pageNumber(r)
	if current > len(n.ids) && len(n.ids) > 0 {
		http.NotFound(w, r)
		return
	}
	base := "/notes/" + url.PathEscape(n.id)
	data := notebook{Title: n.meta.Title, URL: base, Pager: web.Pager{Page: current, Pages: len(n.ids)}, Notice: sendNotices[r.URL.Query().Get("notice")]}
	if s.Books != nil {
		if data.People, err = web.People(ctx, s.server.DB, user); err == nil {
			data.SentBy, err = web.SentBy(ctx, s.server.DB, user, n.meta.UniqueID)
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if current > 1 {
		data.Pager.PrevURL = base + "?page=" + strconv.Itoa(current-1)
	}
	if current < len(n.ids) {
		data.Pager.NextURL = base + "?page=" + strconv.Itoa(current+1)
	}
	if len(n.ids) > 0 {
		data.Image = imageURL(n.id, current, 936, n.version)
		data.Download = base + "/download.pdf"
		data.PDFBackground = page.HasPDFBackground(n.meta, n.ids, n.keys, n.load)
	}
	for i := range n.ids {
		data.Thumbs = append(data.Thumbs, thumb{Number: i + 1, URL: base + "?page=" + strconv.Itoa(i+1), Image: imageURL(n.id, i+1, 468, n.version), Current: i+1 == current})
	}
	p := s.server.Page(r, n.meta.Title, "notes", data)
	p.Crumbs = []web.Crumb{{Label: "Notes", URL: "/notes"}, {Label: n.meta.Title}}
	web.Render(w, 200, "notebook", p)
}

func (s *Service) image(w http.ResponseWriter, r *http.Request) {
	file := strings.TrimSuffix(r.PathValue("file"), ".png")
	number, width, ok := strings.Cut(file, "@")
	num, e1 := strconv.Atoi(number)
	size, e2 := strconv.Atoi(width)
	if !ok || e1 != nil || e2 != nil || num < 1 || (size != 468 && size != 936) || !strings.HasSuffix(r.PathValue("file"), ".png") {
		http.NotFound(w, r)
		return
	}
	n, err := s.snapshot(r.Context(), web.UserFrom(r.Context()).ID, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if num > len(n.ids) {
		http.NotFound(w, r)
		return
	}
	if v := r.URL.Query().Get("v"); v != "" && v != n.version {
		http.Redirect(w, r, imageURL(n.id, num, size, n.version), http.StatusTemporaryRedirect)
		return
	}
	if err = s.ensure(n, n.ids[num-1]); err != nil {
		http.Error(w, "Could not render page.", 503)
		return
	}
	f, err := os.Open(s.cachePath(n, n.ids[num-1], size))
	if err != nil {
		http.Error(w, "Could not load page.", 500)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.Error(w, "Could not load page.", 500)
		return
	}
	if r.URL.Query().Get("v") == n.version {
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("ETag", `"`+n.version+`"`)
	http.ServeContent(w, r, file, info.ModTime(), f)
}

// pdf writes the notebook as one PDF to a temporary file, for closeTemp, and
// returns it with its size, ready to read.
func (s *Service) pdf(n snapshot, background bool) (f *os.File, size int64, err error) {
	if err = os.MkdirAll(s.root, 0700); err != nil {
		return nil, 0, err
	}
	if f, err = os.CreateTemp(s.root, ".export-*.pdf"); err != nil {
		return nil, 0, err
	}
	s.renderMu.Lock()
	err = page.WritePDF(f, n.meta, n.ids, n.keys, n.load, background)
	s.renderMu.Unlock()
	if err == nil {
		size, err = f.Seek(0, io.SeekCurrent)
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		closeTemp(f)
		return nil, 0, err
	}
	return f, size, nil
}

func closeTemp(f *os.File) {
	f.Close()
	os.Remove(f.Name())
}

// download answers the notebook as one PDF; background=0 leaves out page
// backgrounds. The PDF is written to a temporary file so the renderer is
// free again before a slow client has read it.
func (s *Service) download(w http.ResponseWriter, r *http.Request) {
	n, err := s.snapshot(r.Context(), web.UserFrom(r.Context()).ID, r.PathValue("id"))
	if err == nil && len(n.ids) == 0 {
		err = sql.ErrNoRows
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f, size, err := s.pdf(n, r.URL.Query().Get("background") != "0")
	if err != nil {
		http.Error(w, "Could not create the PDF.", 503)
		return
	}
	defer closeTemp(f)
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename(n.meta.Title) + ".pdf"}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	io.Copy(w, f)
}

// filename keeps a title usable as a file name on any system.
func filename(title string) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(title))
	if runes := []rune(name); len(runes) > 100 {
		name = string(runes[:100])
	}
	name = strings.Trim(name, ". ")
	if name == "" {
		return "Notebook"
	}
	return name
}

func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
	} else {
		http.Error(w, "Could not load notebook.", 500)
	}
}
