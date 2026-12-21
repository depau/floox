package store

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/depau/floox/internal/blob"
)

const (
	// stallTimeout is how long a source may stay silent, before its answer or
	// in the middle of it. Catalogues that convert books on request need a
	// minute or more before the first byte.
	stallTimeout = 2 * time.Minute
	// copyAge is how long a book added from the Store is kept for the tablet.
	copyAge = 24 * time.Hour
	// copyPrefix holds those copies in the blob store, by the book's document id.
	copyPrefix = "store/"
)

var errStalled = errors.New("the source stopped sending")

// stallTransport ends a request whose server stays silent for wait. Unlike
// http.Client.Timeout it lets a download take as long as bytes keep coming.
type stallTransport struct {
	base http.RoundTripper
	wait time.Duration
}

func (t stallTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(r.Context())
	timer := time.AfterFunc(t.wait, func() { cancel(errStalled) })
	resp, err := t.base.RoundTrip(r.WithContext(ctx))
	timer.Stop()
	if err != nil {
		err = stalled(ctx, err)
		cancel(nil)
		return nil, err
	}
	resp.Body = &stallBody{ReadCloser: resp.Body, ctx: ctx, cancel: cancel, timer: timer, wait: t.wait}
	return resp, nil
}

func stalled(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), errStalled) {
		return errStalled
	}
	return err
}

type stallBody struct {
	io.ReadCloser
	ctx    context.Context
	cancel context.CancelCauseFunc
	timer  *time.Timer
	wait   time.Duration
}

// Read only counts the time spent waiting for the server, not the reader's own pace.
func (b *stallBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.wait)
	n, err := b.ReadCloser.Read(p)
	b.timer.Stop()
	if err != nil && err != io.EOF {
		err = stalled(b.ctx, err)
	}
	return n, err
}

func (b *stallBody) Close() error {
	b.timer.Stop()
	err := b.ReadCloser.Close()
	b.cancel(nil)
	return err
}

func (s *Service) blobs() blob.Store {
	if s.Devices == nil {
		return nil
	}
	return s.Devices.Objects
}

// openCopy returns the kept copy of a recently added book.
func (s *Service) openCopy(ctx context.Context, docID string) (io.ReadCloser, bool) {
	blobs := s.blobs()
	if blobs == nil {
		return nil, false
	}
	// S3 reports a missing object only while reading it.
	if _, err := blobs.Stat(ctx, copyPrefix+docID); err != nil {
		return nil, false
	}
	body, err := blobs.Open(ctx, copyPrefix+docID)
	return body, err == nil
}

// dropCopies deletes the copies older than copyAge.
func (s *Service) dropCopies(ctx context.Context, now time.Time) error {
	blobs := s.blobs()
	if blobs == nil {
		return nil
	}
	var old []string
	err := blobs.List(ctx, copyPrefix, func(key string, _ int64, modTime time.Time) error {
		if now.Sub(modTime) > copyAge {
			old = append(old, key)
		}
		return nil
	})
	for _, key := range old {
		err = errors.Join(err, blobs.Delete(ctx, key))
	}
	return err
}
