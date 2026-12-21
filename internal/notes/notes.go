// Derived from Aragonite Alexandria Server internal/boox/library_browser.go, Apache-2.0.
package notes

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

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
	s := &Service{server: srv, device: devices, root: filepath.Join(dataDir, "cache", "pages"), pending: make(map[string]*time.Timer)}
	if j != nil {
		j.OnChange(s.changed)
	}
	devices.OnUpload(s.uploaded)
	srv.Register(web.RailItem{Key: "notes", Label: "Notes", URL: "/notes"},
		web.Route{Pattern: "GET /notes", Handler: srv.Require(http.HandlerFunc(s.list))},
		web.Route{Pattern: "GET /notes/{id}", Handler: srv.Require(http.HandlerFunc(s.viewer))},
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
	Title, Image string
	Thumbs       []thumb
	Pager        web.Pager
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

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	user := web.UserFrom(r.Context()).ID
	folder := r.URL.Query().Get("folder")
	number := pageNumber(r)
	// Native NOTE_TREE status 1 is live; type 0 represents folders, type 1 notebooks.
	const predicate = `user_id = ? AND db_id LIKE '%-NOTE_TREE' AND deleted = FALSE AND status = '1' AND type IN ('0','1') AND parent = ?`
	var total int
	if err := s.server.DB.QueryRowContext(r.Context(), `SELECT count(*) FROM docs WHERE `+predicate, user, folder).Scan(&total); err != nil {
		http.Error(w, "Could not load notes.", 500)
		return
	}
	rows, err := s.server.DB.QueryContext(r.Context(), `SELECT doc_id,title,type,body,updated_at FROM docs WHERE `+predicate+` ORDER BY type ASC,updated_at DESC,doc_id LIMIT 24 OFFSET ?`, user, folder, (number-1)*24)
	if err != nil {
		http.Error(w, "Could not load notes.", 500)
		return
	}
	var entries []entry
	for rows.Next() {
		var e entry
		var typ, body string
		var at int64
		if err = rows.Scan(&e.ID, &e.Title, &typ, &body, &at); err != nil {
			break
		}
		e.Folder = typ == "0"
		e.Updated = time.UnixMilli(at).Format("2 Jan 2006")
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
	if err != nil || readErr != nil {
		http.Error(w, "Could not load notes.", 500)
		return
	}
	data := listing{}
	for _, e := range entries {
		if e.Folder {
			if err = s.server.DB.QueryRowContext(r.Context(), `SELECT count(*) FROM docs WHERE user_id = ? AND parent = ? AND db_id LIKE '%-NOTE_TREE' AND type = '1' AND status = '1' AND deleted = FALSE`, user, e.ID).Scan(&e.Count); err != nil {
				http.Error(w, "Could not load notes.", 500)
				return
			}
			e.URL = "/notes?folder=" + url.QueryEscape(e.ID)
			data.Folders = append(data.Folders, e)
		} else {
			e.URL = "/notes/" + url.PathEscape(e.ID)
			if e.Count > 0 {
				n, err := s.snapshot(r.Context(), user, e.ID)
				if err != nil {
					http.Error(w, "Could not load notes.", 500)
					return
				}
				e.Count = len(n.ids)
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
	p.Crumbs = []web.Crumb{{Label: "Notes"}}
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
	n, err := s.snapshot(r.Context(), web.UserFrom(r.Context()).ID, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	current := pageNumber(r)
	if current > len(n.ids) && len(n.ids) > 0 {
		http.NotFound(w, r)
		return
	}
	data := notebook{Title: n.meta.Title, Pager: web.Pager{Page: current, Pages: len(n.ids)}}
	base := "/notes/" + url.PathEscape(n.id)
	if current > 1 {
		data.Pager.PrevURL = base + "?page=" + strconv.Itoa(current-1)
	}
	if current < len(n.ids) {
		data.Pager.NextURL = base + "?page=" + strconv.Itoa(current+1)
	}
	if len(n.ids) > 0 {
		data.Image = imageURL(n.id, current, 936, n.version)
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
func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
	} else {
		http.Error(w, "Could not load notebook.", 500)
	}
}
