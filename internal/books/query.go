// Derived from Aragonite Alexandria Server internal/boox/{reading,book_management}.go, Apache-2.0.
package books

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/web"
	"github.com/uptrace/bun/dialect"
)

// Book is one READER_LIBRARY book record (modeType 4).
type Book struct {
	ID, DocID, Title, Author, Filename, Format, Fingerprint string
	Status, Shelf, URL, CoverURL                            string
	Size                                                    int64
	Percent                                                 int
	AddedAt, LastAccess                                     int64
	body                                                    map[string]any
	key, coverVersion, coverType                            string
}

func (b Book) live() bool       { s := text(b.body, "status"); return s == "" || s == "0" }
func (b Book) Cover() web.Cover { return web.Cover{Title: b.Title, Author: b.Author} }
func (b Book) SizeLabel() string {
	if b.Size >= 1<<20 {
		return fmt.Sprintf("%.1f MB", float64(b.Size)/(1<<20))
	}
	return fmt.Sprintf("%d KB", (b.Size+1023)/1024)
}
func (b Book) Downloadable() bool { return b.key != "" }

// Extension is what a file picker accepts for the book, "" for anything.
func (b Book) Extension() string {
	if b.Format == "" {
		return ""
	}
	return "." + strings.ToLower(b.Format)
}

func fromBody(docID string, raw []byte) (Book, error) {
	m, err := decode(raw)
	if err != nil {
		return Book{}, err
	}
	b := Book{ID: text(m, "uniqueId"), DocID: docID, Title: text(m, "title"), Filename: text(m, "name"),
		Format: strings.ToUpper(text(m, "type")), Fingerprint: text(m, "hashTag"), Size: number(m, "size"),
		AddedAt: number(m, "createdAt"), LastAccess: number(m, "lastAccess"), body: m}
	if b.ID == "" {
		b.ID = nativeID(docID)
	}
	if b.Title == "" {
		b.Title = strings.TrimSuffix(b.Filename, "."+strings.ToLower(b.Format))
	}
	if b.Title == "" {
		b.Title = "Untitled"
	}
	if b.Size == 0 {
		b.Size = number(m, "fileOriginSize")
	}
	if list, ok := m["authors"].([]any); ok {
		var names []string
		for _, v := range list {
			if name, ok := v.(string); ok {
				names = append(names, name)
			}
		}
		b.Author = strings.Join(names, ", ")
	} else {
		b.Author = text(m, "authors")
	}
	// NeoReader computes readingStatus: 0 new, 1 reading, 2 finished.
	b.Status = map[string]string{"1": "Reading", "2": "Finished"}[text(m, "readingStatus")]
	if b.Status == "" {
		b.Status = "Unread"
	}
	// progress is "page/pages" (reading.go readingFromBody).
	if done, total, ok := strings.Cut(text(m, "progress"), "/"); ok {
		d, e1 := strconv.ParseFloat(done, 64)
		t, e2 := strconv.ParseFloat(total, 64)
		if e1 == nil && e2 == nil && t > 0 && d >= 0 && d <= t {
			b.Percent = int(d/t*100 + 0.5)
		}
	}
	b.URL = "/library/" + url.PathEscape(b.ID)
	return b, nil
}

// field reads a body key as text in either dialect; table qualifies body.
func (s *Service) field(table, key string) string {
	if s.db.Dialect().Name() == dialect.PG {
		return "COALESCE(" + table + ".body::jsonb->>'" + key + "','')"
	}
	return "COALESCE(CAST(json_extract(" + table + ".body,'$." + key + "') AS TEXT),'')"
}

// integer reads a numeric body key, 0 when absent or not a number.
func (s *Service) integer(key string) string {
	f := s.field("docs", key)
	if s.db.Dialect().Name() == dialect.PG {
		return "(CASE WHEN " + f + " ~ '^[0-9]{1,18}$' THEN CAST(" + f + " AS BIGINT) ELSE 0 END)"
	}
	return "CAST(" + f + " AS INTEGER)"
}

// live selects live, non-commit READER_LIBRARY records of the given modes.
func (s *Service) live(table string, modes ...string) string {
	return table + ".deleted = FALSE AND " + table + ".db_id LIKE '%-READER_LIBRARY' AND " + table + ".status <> '1' AND " +
		s.field(table, "commitType") + " = '' AND " + s.field(table, "modeType") + " IN ('" + strings.Join(modes, "','") + "')"
}

func (s *Service) docIDs(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Service) books(ctx context.Context, query string, args ...any) ([]Book, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Book
	for rows.Next() {
		var id, body string
		if err = rows.Scan(&id, &body); err != nil {
			return nil, err
		}
		b, err := fromBody(id, []byte(body))
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// matching lists every non-deleted book record with the fingerprint,
// removed ones included, as adoption needs.
func (s *Service) matching(ctx context.Context, userID, fp string) ([]Book, error) {
	return s.books(ctx, "SELECT doc_id, body FROM docs WHERE user_id = ? AND fingerprint = ? AND deleted = FALSE AND "+
		s.field("docs", "modeType")+" = '4' AND "+s.field("docs", "commitType")+" = '' ORDER BY doc_id", userID, fp)
}

func (s *Service) get(ctx context.Context, userID, id string) (Book, error) {
	list, err := s.books(ctx, "SELECT doc_id, body FROM docs WHERE user_id = ? AND "+s.field("docs", "uniqueId")+" = ? AND "+s.live("docs", "4")+" ORDER BY doc_id LIMIT 1", userID, nativeID(id))
	if err == nil && len(list) == 0 {
		err = sql.ErrNoRows
	}
	if err != nil {
		return Book{}, err
	}
	return list[0], nil
}

// Get returns one live book with its shelf, file and cover.
func (s *Service) Get(ctx context.Context, userID, id string) (Book, error) {
	b, err := s.get(ctx, userID, id)
	if err == nil {
		err = s.assets(ctx, userID, &b)
	}
	return b, err
}

type Shelf struct {
	ID, Name string
	Count    int
}

// Shelves lists the user's live shelves with how many live books each holds.
func (s *Service) Shelves(ctx context.Context, userID string) ([]Shelf, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+s.field("docs", "uniqueId")+`, title,
		(SELECT count(*) FROM docs m WHERE m.user_id = docs.user_id AND m.parent = `+s.field("docs", "uniqueId")+` AND `+s.live("m", "5")+`
		 AND EXISTS (SELECT 1 FROM docs b WHERE b.user_id = m.user_id AND `+s.live("b", "4")+` AND `+s.field("b", "uniqueId")+` = `+s.field("m", "documentUniqueId")+`))
		FROM docs WHERE user_id = ? AND `+s.live("docs", "3")+` ORDER BY LOWER(title), doc_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Shelf
	for rows.Next() {
		var sh Shelf
		if err = rows.Scan(&sh.ID, &sh.Name, &sh.Count); err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

// Filter is the Library's query state: status (unread, reading, finished),
// shelf ("none" for books on no shelf), search text, sort and page.
type Filter struct {
	Status, Shelf, Query, Sort string
	Page                       int
}

// Fields are the filter as the hidden inputs the Library's forms carry.
func (f Filter) Fields() map[string]string {
	return map[string]string{"status": f.Status, "shelf-filter": f.Shelf, "q": f.Query, "sort": f.Sort, "page": strconv.Itoa(f.Page)}
}

func (f Filter) Link(key, value string) string {
	q := url.Values{}
	for k, v := range map[string]string{"status": f.Status, "shelf": f.Shelf, "q": f.Query, "sort": f.Sort} {
		if v != "" {
			q.Set(k, v)
		}
	}
	q.Del("page")
	if value == "" {
		q.Del(key)
	} else {
		q.Set(key, value)
	}
	if len(q) == 0 {
		return "/library"
	}
	return "/library?" + q.Encode()
}

type Listing struct {
	Books   []Book
	Shelves []Shelf
	Counts  map[string]int // by status, "" for all, within the shelf and search
	Total   int
	NoFile  int // of Total, those whose file isn't here
	Filter  Filter
	Pager   web.Pager
}

var sorts = map[string]string{"name": "LOWER(title)", "author": "LOWER(%s)", "added": "%s DESC", "read": "%s DESC", "size": "%s DESC"}

const pageSize = 24

var statusCodes = map[string]string{"unread": "0", "reading": "1", "finished": "2"}

func (s *Service) status() string {
	return "COALESCE(NULLIF(" + s.field("docs", "readingStatus") + ",''),'0')"
}

// where selects the books on a shelf that match the search, whatever their status.
func (s *Service) where(userID string, f Filter) (string, []any) {
	where, args := "user_id = ? AND "+s.live("docs", "4"), []any{userID}
	if f.Query != "" {
		q := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(f.Query)) + "%"
		where += " AND (LOWER(title) LIKE ? ESCAPE '!' OR LOWER(" + s.field("docs", "authors") + ") LIKE ? ESCAPE '!')"
		args = append(args, q, q)
	}
	if f.Shelf != "" {
		member := "SELECT 1 FROM docs m WHERE m.user_id = docs.user_id AND " + s.live("m", "5") + " AND " + s.field("m", "documentUniqueId") + " = " + s.field("docs", "uniqueId")
		if f.Shelf == "none" {
			where += " AND NOT EXISTS (" + member + ")"
		} else {
			where += " AND EXISTS (" + member + " AND m.parent = ?)"
			args = append(args, f.Shelf)
		}
	}
	return where, args
}

// Matching lists every book the filter shows, over all pages.
func (s *Service) Matching(ctx context.Context, userID string, f Filter) ([]Book, error) {
	where, args := s.where(userID, f)
	if code, ok := statusCodes[f.Status]; ok {
		where += " AND " + s.status() + " = ?"
		args = append(args, code)
	}
	list, err := s.books(ctx, "SELECT doc_id, body FROM docs WHERE "+where+" ORDER BY LOWER(title), doc_id", args...)
	if err != nil {
		return nil, err
	}
	return list, s.locate(ctx, userID, list)
}

// List answers one page of the Library, filtered, searched and sorted in SQL.
func (s *Service) List(ctx context.Context, userID string, f Filter) (Listing, error) {
	if f.Page < 1 || f.Page > 1000000 {
		f.Page = 1
	}
	if _, ok := sorts[f.Sort]; !ok {
		f.Sort = "read"
	}
	out := Listing{Filter: f, Counts: map[string]int{}}
	where, args := s.where(userID, f)
	status := s.status()
	rows, err := s.db.QueryContext(ctx, "SELECT "+status+", count(*) FROM docs WHERE "+where+" GROUP BY "+status, args...)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var code string
		var n int
		if err = rows.Scan(&code, &n); err != nil {
			break
		}
		name := map[string]string{"0": "unread", "1": "reading", "2": "finished"}[code]
		out.Counts[name] += n
		out.Counts[""] += n
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return out, err
	}
	if code, ok := statusCodes[f.Status]; ok {
		where += " AND " + status + " = ?"
		args = append(args, code)
		out.Total = out.Counts[f.Status]
	} else {
		out.Filter.Status, f.Status = "", ""
		out.Total = out.Counts[""]
	}
	f.Page = min(f.Page, max((out.Total+pageSize-1)/pageSize, 1))
	out.Filter.Page = f.Page
	order := sorts[f.Sort]
	switch f.Sort {
	case "author":
		order = fmt.Sprintf(order, s.field("docs", "authors"))
	case "added":
		order = fmt.Sprintf(order, s.integer("createdAt"))
	case "read":
		order = fmt.Sprintf(order, s.integer("lastAccess"))
	case "size":
		order = fmt.Sprintf(order, s.integer("size"))
	}
	if out.Books, err = s.books(ctx, "SELECT doc_id, body FROM docs WHERE "+where+" ORDER BY "+order+", LOWER(title), doc_id LIMIT ? OFFSET ?", append(args, pageSize, (f.Page-1)*pageSize)...); err != nil {
		return out, err
	}
	find, err := s.finder(ctx, userID)
	if err != nil {
		return out, err
	}
	for i, b := range out.Books {
		out.Books[i].key = find(b.ID, text(b.body, "nativeAbsolutePath"))
	}
	if rows, err = s.db.QueryContext(ctx, "SELECT "+s.field("docs", "uniqueId")+", path FROM docs WHERE "+where, args...); err != nil {
		return out, err
	}
	for rows.Next() {
		var id, file string
		if err = rows.Scan(&id, &file); err != nil {
			break
		}
		if find(id, file) == "" {
			out.NoFile++
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return out, err
	}
	for i := range out.Books {
		if err = s.cover(ctx, userID, &out.Books[i]); err != nil {
			return out, err
		}
	}
	out.Pager = pager(f.Page, out.Total, pageSize, f.Link("page", ""), "")
	out.Shelves, err = s.Shelves(ctx, userID)
	return out, err
}

func pager(number, total, size int, address, key string) web.Pager {
	return web.Pager{Page: number, Pages: max((total+size-1)/size, 1), URL: address, Key: key}
}

// First and Last are the positions of the page's books in the whole list.
func (l Listing) First() int { return (l.Filter.Page-1)*pageSize + 1 }
func (l Listing) Last() int  { return l.First() + len(l.Books) - 1 }

func (s *Service) prefix(ctx context.Context, userID string, b *Book, kind string) (string, error) {
	uid, err := device.EnsureUID(ctx, s.db, userID)
	return uid + "/reader/" + b.ID + "/" + kind + "/", err
}

// cover finds the thumbnail the tablet stored for the book.
func (s *Service) cover(ctx context.Context, userID string, b *Book) error {
	prefix, err := s.prefix(ctx, userID, b, "thumbnail")
	if err != nil {
		return err
	}
	err = s.db.QueryRowContext(ctx, `SELECT sha256, content_type FROM objects WHERE user_id = ? AND substr(native_key, 1, ?) = ?
		AND content_type IN ('image/png','image/jpeg','image/webp') AND bytes BETWEEN 1 AND 4194304 ORDER BY native_key LIMIT 1`,
		userID, len(prefix), prefix).Scan(&b.coverVersion, &b.coverType)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil {
		b.CoverURL = b.URL + "/cover?v=" + b.coverVersion[:16]
	}
	return err
}

// CoverURL is the address of the book's cover, "" without one.
func (s *Service) CoverURL(ctx context.Context, userID, id string) string {
	b, err := s.get(ctx, userID, id)
	if err == nil {
		err = s.cover(ctx, userID, &b)
	}
	if err != nil {
		return ""
	}
	return b.CoverURL
}

// assets fills the shelf, cover and the OSS key of the book's file: the
// published ksync path, else the object a tablet uploaded.
func (s *Service) assets(ctx context.Context, userID string, b *Book) error {
	var shelf string
	err := s.db.QueryRowContext(ctx, "SELECT parent FROM docs WHERE user_id = ? AND "+s.live("docs", "5")+" AND "+s.field("docs", "documentUniqueId")+" = ? ORDER BY doc_id LIMIT 1", userID, b.ID).Scan(&shelf)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	b.Shelf = shelf
	if err = s.cover(ctx, userID, b); err != nil {
		return err
	}
	one := []Book{*b}
	if err = s.locate(ctx, userID, one); err == nil {
		b.key = one[0].key
	}
	return err
}

func (s *Service) validShelf(ctx context.Context, userID, id string) error {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM docs WHERE user_id = ? AND "+s.live("docs", "3")+" AND "+s.field("docs", "uniqueId")+" = ?", userID, nativeID(id)).Scan(&n)
	if err == nil && n == 0 {
		err = sql.ErrNoRows
	}
	return err
}

// MoveToShelf puts the book on shelf, or on none when shelf is empty. BOOX
// keeps a book on one shelf at a time: the membership is updated in place.
func (s *Service) MoveToShelf(ctx context.Context, userID, docID, shelf string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.move(ctx, userID, nativeID(docID), nativeID(shelf))
}

func (s *Service) memberships(ctx context.Context, userID, id string) ([]string, error) {
	return s.docIDs(ctx, "SELECT doc_id FROM docs WHERE user_id = ? AND "+s.live("docs", "5")+" AND "+s.field("docs", "documentUniqueId")+" = ? ORDER BY doc_id", userID, id)
}

func (s *Service) move(ctx context.Context, userID, id, shelf string) error {
	if s.journal == nil {
		return ErrUnavailable
	}
	if _, err := s.get(ctx, userID, id); err != nil {
		return err
	}
	if shelf != "" {
		if err := s.validShelf(ctx, userID, shelf); err != nil {
			return err
		}
	}
	members, err := s.memberships(ctx, userID, id)
	if err != nil {
		return err
	}
	for i, member := range members {
		patch := map[string]any{"status": 1}
		if i == 0 && shelf != "" {
			patch = map[string]any{"libraryUniqueId": shelf}
		}
		if _, err = s.journal.Publish(ctx, userID, member, patch, "READER_LIBRARY"); err != nil {
			return err
		}
	}
	if shelf == "" || len(members) > 0 {
		return nil
	}
	uid, err := device.EnsureUID(ctx, s.db, userID)
	if err != nil {
		return err
	}
	member := newID()
	now := time.Now().UnixMilli()
	_, err = s.journal.Publish(ctx, userID, uid+"#"+member, map[string]any{"uniqueId": member, "modeType": 5,
		"documentUniqueId": id, "libraryUniqueId": shelf, "status": 0, "createdAt": now}, "READER_LIBRARY")
	return err
}

// NewShelf returns the ID of the shelf with that name, which it creates unless
// there is one.
func (s *Service) NewShelf(ctx context.Context, userID, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 100 || strings.ContainsFunc(name, unicode.IsControl) {
		return "", ErrShelfName
	}
	if s.journal == nil {
		return "", ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	shelves, err := s.Shelves(ctx, userID)
	if err != nil {
		return "", err
	}
	for _, sh := range shelves {
		if strings.EqualFold(sh.Name, name) {
			return sh.ID, nil
		}
	}
	uid, err := device.EnsureUID(ctx, s.db, userID)
	if err != nil {
		return "", err
	}
	id := newID()
	_, err = s.journal.Publish(ctx, userID, uid+"#"+id, map[string]any{"uniqueId": id, "modeType": 3, "name": name,
		"status": 0, "syncStatus": 1, "fetchSource": 0, "createdAt": time.Now().UnixMilli()}, "READER_LIBRARY")
	return id, err
}

// Restore puts back the books, and their places on shelves, that were removed
// between two times (Unix milliseconds), and returns how many books.
func (s *Service) Restore(ctx context.Context, userID string, from, to int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.journal == nil {
		return 0, ErrUnavailable
	}
	n := 0
	for _, mode := range []string{"4", "5"} {
		ids, err := s.docIDs(ctx, "SELECT doc_id FROM docs WHERE user_id = ? AND deleted = FALSE AND db_id LIKE '%-READER_LIBRARY' AND status = '1' AND "+
			s.field("docs", "commitType")+" = '' AND "+s.field("docs", "modeType")+" = ? AND updated_at BETWEEN ? AND ? ORDER BY doc_id", userID, mode, from, to)
		if err != nil {
			return n, err
		}
		for _, id := range ids {
			if _, err = s.journal.Publish(ctx, userID, id, map[string]any{"status": 0}, "READER_LIBRARY"); err != nil {
				return n, err
			}
			if mode == "4" {
				n++
			}
		}
	}
	return n, nil
}

// Remove takes the book out of the library as the tablet's Library does: the
// record goes to the recycle bin (status 1) with its shelf membership; the
// file and reading data stay.
func (s *Service) Remove(ctx context.Context, userID, docID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.journal == nil {
		return ErrUnavailable
	}
	b, err := s.get(ctx, userID, docID)
	if err != nil {
		return err
	}
	members, err := s.memberships(ctx, userID, b.ID)
	if err != nil {
		return err
	}
	for _, id := range append([]string{b.DocID}, members...) {
		if _, err = s.journal.Publish(ctx, userID, id, map[string]any{"status": 1}, "READER_LIBRARY"); err != nil {
			return err
		}
	}
	return nil
}
