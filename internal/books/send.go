package books

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/depau/floox/internal/db"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/web"
)

var (
	errNoFile = errors.New("books: file not stored")
	errSource = errors.New("books: source unavailable")
)

// sendNotices are the book page's answers to "Send to…".
var sendNotices = map[string]string{
	"sent":        "Sent. The book is in their Library.",
	"has":         "They already have this book. Nothing was sent.",
	"person":      web.ErrNoPerson.Error(),
	"nofile":      "This book's file isn't on Floox. Nothing was sent.",
	"source":      "Could not get this book from its source. Nothing was sent. Try again later.",
	"unsupported": "Only books up to 128 MiB can be sent. Nothing was sent.",
	"failed":      "Could not send this book. Try again later.",
}

func sendNotice(err error) string {
	switch {
	case err == nil:
		return "sent"
	case errors.Is(err, ErrConflict):
		return "has"
	case errors.Is(err, web.ErrNoPerson):
		return "person"
	case errors.Is(err, errNoFile):
		return "nofile"
	case errors.Is(err, errSource):
		return "source"
	case errors.Is(err, ErrInvalid):
		return "unsupported"
	}
	return "failed"
}

// addFile gives a recipient's key to the file being sent, and stores what else
// comes with it. It runs in the transaction ctx carries.
type addFile func(ctx context.Context, id, key string) error

// Send gives another user their own copy of a book: its file, title, authors
// and cover. A file streamed from the sender's source is fetched and stored, so
// the copy never needs the source again.
func (s *Service) Send(ctx context.Context, from, to, id string) error {
	b, err := s.Get(ctx, from, id)
	if err != nil {
		return err
	}
	if err = web.CheckPerson(ctx, s.db, from, to); err != nil {
		return err
	}
	if s.device == nil {
		return ErrUnavailable
	}
	if b.key == "" {
		return errNoFile
	}
	out := NewBook{Title: b.Title, Author: b.Author, Filename: fileName(b, b.key), Format: b.Format, Fingerprint: b.Fingerprint}
	if !validName(out.Filename) {
		out.Filename = path.Base(b.key)
	}
	stored, err := s.device.List(ctx, from, b.key)
	if err != nil {
		return err
	}
	var add addFile
	if len(stored) > 0 && len(b.Fingerprint) == 32 {
		out.Size = stored[0].Bytes
		add = func(ctx context.Context, _, key string) error {
			n, err := s.device.CopyObjects(ctx, from, b.key, to, key)
			if err == nil && n == 0 {
				err = errNoFile
			}
			return err
		}
	} else {
		raw, err := s.fetch(ctx, from, b.key)
		if err != nil {
			return err
		}
		if add, err = s.keep(ctx, to, &out, raw); err != nil {
			return err
		}
	}
	prefix, err := s.prefix(ctx, from, &b, "thumbnail")
	if err != nil {
		return err
	}
	covers, err := s.device.List(ctx, from, prefix)
	if err != nil {
		return err
	}
	return s.send(ctx, from, to, out, func(ctx context.Context, id, key string) error {
		if err := add(ctx, id, key); err != nil {
			return err
		}
		for _, c := range covers {
			name := strings.ReplaceAll(strings.TrimPrefix(c.Key, prefix), b.ID, id)
			if _, err := s.device.CopyObjects(ctx, from, c.Key, to, path.Dir(path.Dir(key))+"/thumbnail/"+name); err != nil {
				return err
			}
		}
		return nil
	})
}

// SendFile puts a file in another user's library. b names it; its size and
// fingerprint are taken from the file.
func (s *Service) SendFile(ctx context.Context, from, to string, b NewBook, raw []byte) error {
	if s.device == nil {
		return ErrUnavailable
	}
	add, err := s.keep(ctx, to, &b, raw)
	if err != nil {
		return err
	}
	return s.send(ctx, from, to, b, add)
}

// fetch reads a book that isn't stored from the sender's source.
func (s *Service) fetch(ctx context.Context, userID, key string) ([]byte, error) {
	r, err := s.device.Open(ctx, userID, key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoFile
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSource, err)
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, maxBook+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSource, err)
	}
	return raw, nil
}

// keep stores the bytes of a file being sent, before the transaction: a slow
// blob store must not hold up everyone's sync.
func (s *Service) keep(ctx context.Context, to string, b *NewBook, raw []byte) (addFile, error) {
	if len(raw) == 0 || len(raw) > maxBook {
		return nil, ErrInvalid
	}
	var err error
	b.Size = int64(len(raw))
	if b.Fingerprint, err = Fingerprint(bytes.NewReader(raw), b.Size); err != nil {
		return nil, err
	}
	file, err := s.device.PutBlob(ctx, raw)
	return func(ctx context.Context, _, key string) error {
		return s.device.AddObject(ctx, to, key, contentType(b.Filename), file)
	}, err
}

func (s *Service) send(ctx context.Context, from, to string, b NewBook, add addFile) error {
	if s.journal == nil {
		return ErrUnavailable
	}
	// Before the transaction, which would wait for this write.
	if _, err := device.EnsureUID(ctx, s.db, to); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	same, err := s.matching(ctx, to, b.Fingerprint)
	if err != nil {
		return err
	}
	for _, old := range same {
		if old.live() {
			return ErrConflict
		}
	}
	return s.journal.Atomically(ctx, to, func(ctx context.Context) error {
		id, _, err := s.publish(ctx, to, b, func(id, key string) error { return add(ctx, id, key) })
		if err != nil {
			return err
		}
		return web.RecordSent(ctx, db.Conn(ctx, s.db), from, to, id)
	})
}
