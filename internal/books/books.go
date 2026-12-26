// Derived from Aragonite Alexandria Server internal/boox/{book_upload,book_adopt,book_management}.go, Apache-2.0.

// Package books is the Library: cloud-book records in READER_LIBRARY, web
// uploads published as cloud books, shelves and removal with the tablet's
// own semantics.
package books

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/web"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

const maxBook = 128 << 20

// maxMetaBytes bounds the container.xml and OPF entries epubMeta reads, so a
// hostile zip cannot make an upload parse unbounded metadata.
const maxMetaBytes = 1 << 20

var (
	ErrInvalid     = errors.New("Choose a supported book up to 128 MiB with a plain filename.")
	ErrConflict    = errors.New("This book is already in the library.")
	ErrUnavailable = errors.New("Book sync is not configured.")
	ErrShelfName   = errors.New("Choose a shelf, or give the new one a name.")
)

type NewBook struct {
	Title, Author, Filename, Format string
	Size                            int64
	Fingerprint                     string
	Shelf                           string
}

type Service struct {
	db      *bun.DB
	journal *journal.Journal
	device  *device.Service
	mu      sync.Mutex // serialises fingerprint decisions, as Alexandria's advisory lock did
	writing sync.Map   // object keys this service is storing itself
	forward func(ctx context.Context, userID, target, filename string, r io.Reader) error
	server  *web.Server
}

func New(db *bun.DB, j *journal.Journal, devices *device.Service) *Service {
	s := &Service{db: db, journal: j, device: devices}
	if devices != nil {
		devices.OnUpload(s.uploaded)
		devices.Books = s.deviceBooks
	}
	return s
}

// SetUploadForwarder installs where tablet uploads go when the user's
// upload_target names another destination.
func (s *Service) SetUploadForwarder(fn func(ctx context.Context, userID, target, filename string, r io.Reader) error) {
	s.forward = fn
}

// Fingerprint is BOOX's hashTag (FileUtils.getDigestBuffer): MD5 over the
// first, middle and last 512 bytes of files above 1536 bytes, else the file.
func Fingerprint(r io.ReaderAt, size int64) (string, error) {
	h := md5.New()
	parts := [][2]int64{{0, size}}
	if size > 1536 {
		parts = [][2]int64{{0, 512}, {size/2 - 256, 512}, {size - 512, 512}}
	}
	for _, p := range parts {
		if n, err := io.Copy(h, io.NewSectionReader(r, p[0], p[1])); err != nil || n != p[1] {
			return "", fmt.Errorf("books: fingerprint: short read: %w", err)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// formats are the files the tablet Library lists as books (book_formats.go).
var formats = map[string]bool{"pdf": true, "epub": true, "mobi": true, "azw3": true, "azw": true, "prc": true, "pdb": true, "cbz": true, "cbr": true, "djvu": true, "fb2": true, "fbz": true, "fb3": true, "docx": true, "pptx": true, "odt": true, "doc": true, "ppt": true, "rtf": true, "txt": true, "md": true, "html": true, "htm": true, "chm": true, "zip": true}

func format(name string) string { return strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".") }
func validName(name string) bool {
	return len(name) <= 240 && name != "" && name[0] != '.' && !strings.ContainsAny(name, "/\\#?") &&
		!strings.ContainsFunc(name, unicode.IsControl) && formats[format(name)]
}
func newID() string { return strings.ReplaceAll(uuid.Must(uuid.NewV7()).String(), "-", "") }

// Publish records a cloud book for bytes reachable under the returned OSS
// key (an object the caller stores, or one an object source streams).
// docID is the native uniqueId; the synced document is <uid>#<docID>.
// before, when set, runs once the key is known and before the record is
// published, so the object can be reachable when the tablet first sees it.
func (s *Service) Publish(ctx context.Context, userID string, b NewBook, before func(docID, key string) error) (docID, ossKey string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.publish(ctx, userID, b, before)
}

// Upload stores the bytes under the book's OSS key, then publishes them.
func (s *Service) Upload(ctx context.Context, userID, filename string, r io.Reader) (string, error) {
	if !validName(filename) {
		return "", ErrInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxBook+1))
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || len(raw) > maxBook {
		return "", ErrInvalid
	}
	fp, err := Fingerprint(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", err
	}
	if s.device == nil {
		return "", ErrUnavailable
	}
	b := NewBook{Filename: filename, Size: int64(len(raw)), Fingerprint: fp}
	if format(filename) == "epub" {
		b.Title, b.Author = epubMeta(raw)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, _, err := s.publish(ctx, userID, b, func(_, key string) error {
		s.writing.Store(userID+"\x00"+key, true)
		defer s.writing.Delete(userID + "\x00" + key)
		return s.device.PutObject(ctx, userID, key, contentType(filename), raw)
	})
	return id, err
}

// epubMeta reads an EPUB's title and creators out of its package document:
// META-INF/container.xml names the OPF, whose metadata carries the dc:title
// and every dc:creator. Any failure answers empty strings, so the record
// falls back to the filename as before.
func epubMeta(raw []byte) (title, author string) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", ""
	}
	read := func(name string) ([]byte, bool) {
		for _, f := range zr.File {
			if f.Name != name {
				continue
			}
			if f.UncompressedSize64 > maxMetaBytes {
				return nil, false
			}
			rc, err := f.Open()
			if err != nil {
				return nil, false
			}
			defer rc.Close()
			b, err := io.ReadAll(io.LimitReader(rc, maxMetaBytes+1))
			return b, err == nil && len(b) <= maxMetaBytes
		}
		return nil, false
	}
	containerXML, ok := read("META-INF/container.xml")
	if !ok {
		return "", ""
	}
	var c struct {
		Rootfiles []struct {
			FullPath string `xml:"full-path,attr"`
		} `xml:"rootfiles>rootfile"`
	}
	if xml.Unmarshal(containerXML, &c) != nil || len(c.Rootfiles) == 0 || c.Rootfiles[0].FullPath == "" {
		return "", ""
	}
	opfXML, ok := read(c.Rootfiles[0].FullPath)
	if !ok {
		return "", ""
	}
	var m struct {
		Titles   []string `xml:"metadata>title"`
		Creators []string `xml:"metadata>creator"`
	}
	if xml.Unmarshal(opfXML, &m) != nil || len(m.Titles) == 0 {
		return "", ""
	}
	var creators []string
	for _, n := range m.Creators {
		if n = strings.TrimSpace(n); n != "" {
			creators = append(creators, n)
		}
	}
	return strings.TrimSpace(m.Titles[0]), strings.Join(creators, ", ")
}

func contentType(name string) string {
	switch format(name) {
	case "epub":
		return "application/epub+zip"
	case "pdf":
		return "application/pdf"
	}
	return "application/octet-stream"
}

func (s *Service) publish(ctx context.Context, userID string, b NewBook, store func(id, key string) error) (string, string, error) {
	if !validName(b.Filename) || b.Size < 1 || b.Size > maxBook || len(b.Fingerprint) != 32 {
		return "", "", ErrInvalid
	}
	if s.journal == nil {
		return "", "", ErrUnavailable
	}
	uid, err := device.EnsureUID(ctx, s.db, userID)
	if err != nil {
		return "", "", err
	}
	if b.Shelf != "" {
		if err = s.validShelf(ctx, userID, b.Shelf); err != nil {
			return "", "", err
		}
	}
	candidates, err := s.matching(ctx, userID, b.Fingerprint)
	if err != nil {
		return "", "", err
	}
	inherited, candidates, err := adopt(candidates, b.Size)
	if err != nil {
		return "", "", err
	}
	id := newID()
	// ksync recognises a cloud book file only as <docId>.<ext>
	// (getBookUniqueFileName); the real filename stays in the record's name.
	ext := format(b.Filename)
	if ext == "" {
		ext = strings.ToLower(b.Format)
	}
	key := uid + "/reader/" + id + "/book/" + id + "." + ext
	if store != nil {
		if err = store(id, key); err != nil {
			return "", "", err
		}
	}
	body := bookBody(id, key, b)
	for k, v := range inherited {
		body[k] = v
	}
	if _, err = s.journal.Publish(ctx, userID, uid+"#"+id, body, "READER_LIBRARY"); err != nil {
		return "", "", err
	}
	// The new book replaces the cloud-account records the tablets know:
	// their highlights and bookmarks follow it, and they are retired.
	for _, old := range candidates {
		if err = s.repoint(ctx, userID, old.ID, id); err == nil && old.live() {
			_, err = s.journal.Publish(ctx, userID, old.DocID, map[string]any{"status": 1}, "READER_LIBRARY")
		}
		if err != nil {
			return id, key, err
		}
	}
	if b.Shelf != "" {
		err = s.move(ctx, userID, id, nativeID(b.Shelf))
	}
	return id, key, err
}

// bookBody is a published cloud book (book_upload.go metadata): fetchSource 0
// under the ksync folder, so tablets list it and download it when opened.
func bookBody(id, key string, b NewBook) map[string]any {
	now := time.Now().UnixMilli()
	title := b.Title
	if title == "" {
		title = strings.TrimSuffix(b.Filename, path.Ext(b.Filename))
	}
	kind := strings.ToLower(b.Format)
	if kind == "" {
		kind = format(b.Filename)
	}
	nativePath := ksyncDir + key
	body := map[string]any{"uniqueId": id, "modeType": 4, "name": b.Filename, "title": title, "type": kind,
		"size": b.Size, "fileOriginSize": b.Size, "hashTag": b.Fingerprint, "status": 0, "fetchSource": 0,
		"fileSyncStatus": 1, "userDataSyncStatus": 1, "nativeAbsolutePath": nativePath, "idString": nativePath,
		"location": nativePath, "readingStatus": 0, "createdAt": now, "lastModified": now, "extraAttributes": "{}"}
	if b.Author != "" {
		body["authors"] = b.Author
	}
	return body
}

// adopt refuses a book the tablets have from their own storage or as a
// different cloud file, and otherwise takes over the newest reading data of
// the cloud-account records it replaces (book_adopt.go chooseAdoption).
func adopt(all []Book, size int64) (map[string]any, []Book, error) {
	inherited := map[string]any{}
	cloudID, cloudPath := "", ""
	var source *Book
	var candidates []Book
	for _, c := range all {
		if f := text(c.body, "fetchSource"); f == "" || f == "0" {
			// A book a tablet had from its own storage and has since
			// removed is no longer a book the tablets have.
			if !c.live() {
				continue
			}
			return nil, nil, ErrConflict
		}
		candidates = append(candidates, c)
	}
	for i := range candidates {
		c := &candidates[i]
		if c.Size != size {
			return nil, nil, ErrConflict
		}
		if id := text(c.body, "cloudId"); id != "" {
			if cloudID != "" && id != cloudID {
				return nil, nil, ErrConflict
			}
			cloudID = id
		} else {
			p := text(c.body, "nativeAbsolutePath")
			if cloudPath != "" && p != cloudPath {
				return nil, nil, ErrConflict
			}
			cloudPath = p
		}
		for _, field := range []string{"title", "authors"} {
			if _, set := inherited[field]; !set && text(c.body, field) != "" {
				inherited[field] = c.body[field]
			}
		}
		read := text(c.body, "progress") != "" || text(c.body, "readingStatus") != "" && text(c.body, "readingStatus") != "0"
		if read && (source == nil || number(c.body, "lastAccess") > number(source.body, "lastAccess")) {
			source = c
		}
	}
	if source != nil {
		for _, field := range []string{"progress", "readingStatus", "lastAccess", "extraAttributes"} {
			if v, ok := source.body[field]; ok && v != nil {
				inherited[field] = v
			}
		}
	}
	return inherited, candidates, nil
}

func (s *Service) repoint(ctx context.Context, userID, from, to string) error {
	ids, err := s.docIDs(ctx, "SELECT doc_id FROM docs WHERE user_id = ? AND parent = ? AND "+s.live("docs", "1", "2"), userID, from)
	for _, id := range ids {
		if err == nil {
			_, err = s.journal.Publish(ctx, userID, id, map[string]any{"documentId": to}, "READER_LIBRARY")
		}
	}
	return err
}

// fileName is the name a user knows a book's file by: the record's name
// when it is the same kind of file as the object, else the object's name.
func fileName(b Book, key string) string {
	name := path.Base(key)
	if f := path.Base(b.Filename); b.Filename != "" && f != "." && f != "/" && strings.EqualFold(path.Ext(f), path.Ext(name)) {
		return f
	}
	return name
}

// uploaded sends a tablet's "Upload source file" (an OSS PUT of
// <uid>/reader/<book>/book/<file>) to the user's other destination. With
// none set, the tablet's own record already lists the book and the stored
// object is its file.
func (s *Service) uploaded(ctx context.Context, userID, key string) {
	if _, mine := s.writing.Load(userID + "\x00" + key); mine {
		return
	}
	parts := strings.Split(key, "/")
	if len(parts) != 5 || parts[1] != "reader" || parts[3] != "book" {
		return
	}
	var target sql.NullString
	if err := s.db.QueryRowContext(ctx, "SELECT upload_target FROM users WHERE id = ?", userID).Scan(&target); err != nil || target.String == "" {
		return
	}
	err := ErrUnavailable
	if s.forward != nil {
		var r io.ReadCloser
		if r, err = s.device.Open(ctx, userID, key); err == nil {
			b, _ := s.get(ctx, userID, parts[2])
			err = s.forward(ctx, userID, target.String, fileName(b, key), r)
			r.Close()
		}
	}
	if err != nil {
		slog.Error("forwarding tablet upload failed", "user", userID, "error", err)
	}
}

func decode(raw []byte) (map[string]any, error) {
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return m, d.Decode(&m)
}
func text(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}
func number(m map[string]any, key string) int64 {
	n, _ := strconv.ParseInt(text(m, key), 10, 64)
	return n
}
func nativeID(id string) string {
	if _, v, ok := strings.Cut(id, "#"); ok {
		return v
	}
	return id
}
