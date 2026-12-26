package books

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"

	"github.com/depau/floox/internal/device"
)

// ErrOtherFile refuses a file that isn't the one the tablet has for the book.
var ErrOtherFile = errors.New("books: not this book's file")

const (
	ksyncDir     = "/storage/emulated/0/.ksync/"
	devicePrefix = "/api/v1/boox/device/books"
)

// finder returns a function that gives the OSS key of a book's file by the
// book's ID and path: the one Floox published, else the object a tablet
// uploaded, else "".
func (s *Service) finder(ctx context.Context, userID string) (func(id, file string) string, error) {
	uid, err := device.EnsureUID(ctx, s.db, userID)
	if err != nil {
		return nil, err
	}
	prefix := uid + "/reader/"
	keys, err := s.docIDs(ctx, "SELECT native_key FROM objects WHERE user_id = ? AND substr(native_key, 1, ?) = ? AND native_key LIKE '%/book/%' ORDER BY native_key", userID, len(prefix), prefix)
	if err != nil {
		return nil, err
	}
	stored := map[string]string{}
	for _, key := range keys {
		parts := strings.Split(key, "/")
		if len(parts) == 5 && parts[3] == "book" && stored[parts[2]] == "" {
			stored[parts[2]] = key
		}
	}
	return func(id, file string) string {
		if key, ok := strings.CutPrefix(file, ksyncDir); ok && strings.HasPrefix(key, prefix+id+"/book/") {
			return key
		}
		return stored[id]
	}, nil
}

// locate fills in the keys of the books whose file is here.
func (s *Service) locate(ctx context.Context, userID string, list []Book) error {
	find, err := s.finder(ctx, userID)
	if err != nil {
		return err
	}
	for i, b := range list {
		list[i].key = find(b.ID, text(b.body, "nativeAbsolutePath"))
	}
	return nil
}

// originSize is the size the tablet first saw the file with. Notes written into
// a PDF are appended to it; the fingerprint stays that of the original.
func (b Book) originSize() int64 {
	if n := number(b.body, "fileOriginSize"); n > 0 {
		return n
	}
	return b.Size
}

// AddFile stores the file of a book Floox knows only from a tablet, as the
// tablet's "Upload source file" does, and returns the book's ID. The record is
// left alone: the tablet's own can hold newer progress. A book from cloud
// storage or a shop becomes a Floox book instead, as an upload of it does.
func (s *Service) AddFile(ctx context.Context, userID, docID string, raw []byte) (string, error) {
	if s.device == nil || s.journal == nil {
		return "", ErrUnavailable
	}
	b, err := s.Get(ctx, userID, docID)
	if err != nil || b.key != "" {
		return b.ID, err
	}
	if len(raw) == 0 || len(raw) > maxBook {
		return "", ErrInvalid
	}
	if n := b.originSize(); strings.EqualFold(b.Format, "pdf") && n > 0 && n < int64(len(raw)) {
		raw = raw[:n]
	}
	fp, err := Fingerprint(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", err
	}
	if fp != b.Fingerprint {
		return "", ErrOtherFile
	}
	name := b.Filename
	if !validName(name) {
		if name = b.ID + "." + strings.ToLower(b.Format); !validName(name) {
			return "", ErrInvalid
		}
	}
	if src := text(b.body, "fetchSource"); src != "" && src != "0" {
		return s.Upload(ctx, userID, name, bytes.NewReader(raw))
	}
	prefix, err := s.prefix(ctx, userID, &b, "book")
	if err != nil {
		return "", err
	}
	key := prefix + b.ID + "." + format(name)
	s.writing.Store(userID+"\x00"+key, true)
	defer s.writing.Delete(userID + "\x00" + key)
	if err = s.device.PutObject(ctx, userID, key, contentType(name), raw); err != nil {
		return "", err
	}
	return b.ID, s.journal.Commit(ctx, userID, "READER_LIBRARY", b.ID)
}

type missingFile struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Title string `json:"title"`
}

// missing lists the tablets' own books whose file isn't here. A tablet that
// synced with another server before believes it has uploaded them all.
func (s *Service) missing(ctx context.Context, userID string) ([]missingFile, error) {
	list, err := s.books(ctx, "SELECT doc_id, body FROM docs WHERE user_id = ? AND "+s.live("docs", "4")+" AND "+s.field("docs", "fetchSource")+" IN ('', '0') ORDER BY doc_id", userID)
	if err == nil {
		err = s.locate(ctx, userID, list)
	}
	out := []missingFile{}
	for _, b := range list {
		file, size := text(b.body, "nativeAbsolutePath"), b.originSize()
		if b.key == "" && len(b.Fingerprint) == 32 && size > 0 && size <= maxBook && strings.HasPrefix(file, "/storage/") && formats[format(path.Base(file))] {
			out = append(out, missingFile{b.ID, file, size, b.Title})
		}
	}
	return out, err
}

type position struct {
	ID       string `json:"id"`
	Progress string `json:"progress"`
	// LastAccess is when a tablet last read the book, in epoch milliseconds.
	LastAccess int64 `json:"lastAccess"`
}

// positions lists how far every book has been read as far as Floox knows.
// BOOX often sends a reading's time without its new position, so the companion
// compares them with the tablet's own.
func (s *Service) positions(ctx context.Context, userID string) ([]position, error) {
	list, err := s.books(ctx, "SELECT doc_id, body FROM docs WHERE user_id = ? AND "+s.live("docs", "4")+" ORDER BY doc_id", userID)
	out := []position{}
	for _, b := range list {
		out = append(out, position{b.ID, text(b.body, "progress"), number(b.body, "lastAccess")})
	}
	return out, err
}

// deviceBooks serves the companion: POST lists the files Floox lacks and the
// reading positions it has, PUT /{id} stores one file.
func (s *Service) deviceBooks(w http.ResponseWriter, r *http.Request, userID string) {
	id, one := strings.CutPrefix(r.URL.Path, devicePrefix+"/")
	switch {
	case !one && r.Method == http.MethodPost:
		list, err := s.missing(r.Context(), userID)
		var read []position
		if err == nil {
			read, err = s.positions(r.Context(), userID)
		}
		if err != nil {
			slog.Error("listing books for a tablet failed", "user", userID, "error", err)
			http.Error(w, "unavailable", 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"books": list, "read": read})
	case one && r.Method == http.MethodPut:
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBook))
		if err == nil {
			_, err = s.AddFile(r.Context(), userID, id, raw)
		}
		var large *http.MaxBytesError
		switch {
		case err == nil:
			w.WriteHeader(204)
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "no such book", 404)
		case errors.Is(err, ErrOtherFile), errors.Is(err, ErrInvalid):
			http.Error(w, "not this book's file", 422)
		case errors.Is(err, ErrConflict):
			http.Error(w, "already in the library", 409)
		case errors.As(err, &large):
			http.Error(w, "too large", 413)
		default:
			slog.Error("storing a book file from a tablet failed", "user", userID, "error", err)
			http.Error(w, "unavailable", 503)
		}
	default:
		http.NotFound(w, r)
	}
}
