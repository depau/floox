package books

import (
	"archive/zip"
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
	"strconv"
	"strings"
	"time"

	"github.com/depau/floox/internal/web"
)

// selected answers the Library's actions on the books picked there: those named
// by "book", or with "all" every one the filter shows.
func (s *Service) selected(w http.ResponseWriter, r *http.Request) {
	ctx, user, form := r.Context(), web.UserFrom(r.Context()).ID, r.PostForm
	page, _ := strconv.Atoi(form.Get("page"))
	f := Filter{Status: form.Get("status"), Shelf: form.Get("shelf-filter"), Query: form.Get("q"), Sort: form.Get("sort"), Page: page}
	done := url.Values{}
	if form.Get("action") == "undo" {
		from, _ := strconv.ParseInt(form.Get("from"), 10, 64)
		to, _ := strconv.ParseInt(form.Get("to"), 10, 64)
		n, err := s.Restore(ctx, user, from, to)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		s.finish(w, r, f, "restored", url.Values{"n": {strconv.Itoa(n)}})
		return
	}
	list, err := s.picked(ctx, user, f, form)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	notice := "none"
	switch action := form.Get("action"); {
	case len(list) == 0:
	case action == "download":
		if notice = "nofile"; s.zipBooks(w, r, list) {
			return
		}
	case action == "annotations":
		var sent bool
		if sent, err = s.zipAnnotations(w, r, list); sent {
			return
		}
		notice = "nomarks"
	case action == "move":
		notice = "moved"
		var shelf string
		if shelf, err = s.chosenShelf(ctx, user, form); errors.Is(err, ErrShelfName) {
			notice, err = "shelf", nil
			break
		}
		for i := 0; i < len(list) && err == nil; i++ {
			err = s.MoveToShelf(ctx, user, list[i].ID, shelf)
		}
		done.Set("n", strconv.Itoa(len(list)))
	case action == "remove":
		notice = "removed"
		done, err = s.removeAll(ctx, user, list)
	case action == "send" && form.Get("to") == "":
		notice = "nobody"
	case action == "send":
		notice, done = s.sendAll(ctx, user, form.Get("to"), list)
	default:
		http.Error(w, "Unknown action.", 400)
		return
	}
	if errors.Is(err, ErrUnavailable) {
		notice, done, err = "unavailable", nil, nil
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.finish(w, r, f, notice, done)
}

// finish goes back to the Library as it was filtered.
func (s *Service) finish(w http.ResponseWriter, r *http.Request, f Filter, notice string, values url.Values) {
	target := f.Link("notice", notice)
	if f.Page > 1 {
		target += "&page=" + strconv.Itoa(f.Page)
	}
	if len(values) > 0 {
		target += "&" + values.Encode()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Service) picked(ctx context.Context, userID string, f Filter, form url.Values) ([]Book, error) {
	if form.Get("all") != "" {
		return s.Matching(ctx, userID, f)
	}
	var list []Book
	for _, id := range form["book"] {
		b, err := s.get(ctx, userID, id)
		if errors.Is(err, sql.ErrNoRows) {
			continue // removed meanwhile, on a tablet or in another tab
		}
		if err != nil {
			return nil, err
		}
		list = append(list, b)
	}
	return list, s.locate(ctx, userID, list)
}

// chosenShelf is the shelf picked in the "Move to shelf" dialog, "" for none.
func (s *Service) chosenShelf(ctx context.Context, userID string, form url.Values) (string, error) {
	switch shelf := form.Get("shelf"); {
	case !form.Has("shelf"):
		return "", ErrShelfName
	case shelf == "new":
		return s.NewShelf(ctx, userID, form.Get("shelf-name"))
	default:
		return shelf, nil
	}
}

// removeAll returns what Undo needs besides the count: when it happened.
func (s *Service) removeAll(ctx context.Context, userID string, list []Book) (url.Values, error) {
	from := time.Now().UnixMilli()
	for _, b := range list {
		if err := s.Remove(ctx, userID, b.ID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return url.Values{"n": {strconv.Itoa(len(list))}, "from": {strconv.FormatInt(from, 10)}, "to": {strconv.FormatInt(time.Now().UnixMilli(), 10)}}, nil
}

func (s *Service) sendAll(ctx context.Context, userID, to string, list []Book) (string, url.Values) {
	count := map[string]int{}
	for _, b := range list {
		// A slow source can outlast the browser's patience: the books are sent anyway.
		err := s.Send(context.WithoutCancel(ctx), userID, to, b.ID)
		notice := sendNotice(err)
		switch notice {
		case "person":
			return notice, nil
		case "failed", "source":
			slog.Warn("sending a book failed", "error", err)
			notice = "failed"
		case "unsupported":
			notice = "failed"
		}
		count[notice]++
	}
	out := url.Values{}
	for from, key := range map[string]string{"sent": "n", "has": "has", "nofile": "nofile", "failed": "failed"} {
		if count[from] > 0 {
			out.Set(key, strconv.Itoa(count[from]))
		}
	}
	return "sentall", out
}

// archive collects downloads in one zip under names that don't clash.
type archive struct {
	*zip.Writer
	names map[string]bool
}

func newArchive(w http.ResponseWriter, name string) archive {
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	return archive{zip.NewWriter(w), map[string]bool{}}
}

func (a archive) add(name string, method uint16) (io.Writer, error) {
	ext := path.Ext(name)
	base, unique := strings.TrimSuffix(name, ext), name
	for i := 2; a.names[strings.ToLower(unique)]; i++ {
		unique = fmt.Sprintf("%s (%d)%s", base, i, ext)
	}
	a.names[strings.ToLower(unique)] = true
	return a.CreateHeader(&zip.FileHeader{Name: unique, Method: method, Modified: time.Now()})
}

// zipBooks streams the files of the books that have one, and reports whether
// any does.
func (s *Service) zipBooks(w http.ResponseWriter, r *http.Request, list []Book) bool {
	var files []Book
	for _, b := range list {
		if b.key != "" {
			files = append(files, b)
		}
	}
	if len(files) == 0 || s.device == nil {
		return false
	}
	z := newArchive(w, "Books.zip")
	var failed []string
	for _, b := range files {
		body, err := s.device.Open(r.Context(), web.UserFrom(r.Context()).ID, b.key)
		if err != nil {
			slog.Warn("a book was left out of a download", "error", err)
			failed = append(failed, b.Title)
			continue
		}
		// Books are compressed already.
		out, err := z.add(fileName(b, b.key), zip.Store)
		if err == nil {
			_, err = io.Copy(out, body)
		}
		body.Close()
		if err != nil {
			slog.Warn("downloading several books failed", "error", err)
			panic(http.ErrAbortHandler) // half a book must not look like a finished download
		}
	}
	if len(failed) > 0 {
		if out, err := z.add("Not included.txt", zip.Deflate); err == nil {
			fmt.Fprintf(out, "Floox could not get these books:\n\n%s\n", strings.Join(failed, "\n"))
		}
	}
	z.Close()
	return true
}

func (s *Service) zipAnnotations(w http.ResponseWriter, r *http.Request, list []Book) (bool, error) {
	ctx, user := r.Context(), web.UserFrom(r.Context()).ID
	var z archive
	for _, b := range list {
		text, n, err := s.annotations(ctx, user, b, web.Location(r))
		if err != nil && z.Writer != nil {
			slog.Warn("downloading annotations failed", "error", err)
			panic(http.ErrAbortHandler)
		}
		if err != nil {
			return false, err
		}
		if n == 0 {
			continue
		}
		if z.Writer == nil {
			z = newArchive(w, "Annotations.zip")
		}
		if out, err := z.add(annotationsName(b), zip.Deflate); err == nil {
			io.WriteString(out, text)
		}
	}
	if z.Writer == nil {
		return false, nil
	}
	return true, z.Close()
}

func count(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return fmt.Sprintf(many, n)
}

// libraryNotice words the result of an action on the Library page.
func libraryNotice(q url.Values) string {
	n := func(key string) int { v, _ := strconv.Atoi(q.Get(key)); return max(v, 0) }
	var out []string
	add := func(key, one, many string) {
		if n(key) > 0 {
			out = append(out, count(n(key), one, many))
		}
	}
	switch q.Get("notice") {
	case "none":
		return "Select some books first."
	case "nofile":
		return "None of these books has a source file."
	case "nomarks":
		return "None of these books has highlights or bookmarks."
	case "shelf":
		return ErrShelfName.Error()
	case "nobody":
		return "Choose a person. Nothing was sent."
	case "person":
		return web.ErrNoPerson.Error()
	case "removed":
		return count(max(n("n"), 1), "1 book removed from your library and your tablets.", "%d books removed from your library and your tablets.")
	case "restored":
		if n("n") == 0 {
			return "Nothing to put back."
		}
		return count(n("n"), "1 book is back in your library.", "%d books are back in your library.")
	case "moved":
		return count(n("n"), "1 book moved.", "%d books moved.")
	case "uploaded":
		add("n", "1 book added.", "%d books added.")
		add("conflict", "1 was already in the library.", "%d were already in the library.")
		add("invalid", "1 is not a supported book up to 128 MiB.", "%d are not supported books up to 128 MiB.")
		add("failed", "1 could not be uploaded.", "%d could not be uploaded.")
	case "sentall":
		add("n", "1 book sent.", "%d books sent.")
		add("has", "1 was in their library already.", "%d were in their library already.")
		add("nofile", "1 has no source file.", "%d have no source file.")
		add("failed", "1 could not be sent.", "%d could not be sent.")
	case "invalid":
		return ErrInvalid.Error()
	case "conflict":
		return ErrConflict.Error()
	case "unavailable":
		return ErrUnavailable.Error()
	}
	return strings.Join(out, " ")
}
