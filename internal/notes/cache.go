// Derived from Aragonite Alexandria Server internal/boox/{library_browser,page_index,preview_cache}.go, Apache-2.0.
package notes

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/page"
	"github.com/depau/floox/internal/web"
)

type Service struct {
	// Books takes the PDFs people send each other; without it nothing can be sent.
	Books   *books.Service
	server  *web.Server
	device  *device.Service
	journal *journal.Journal
	root    string
	mu      sync.Mutex
	pending map[string]*time.Timer
	// ponytail: serialize raster work to bound native canvas memory; use a small worker pool if throughput requires it.
	renderMu sync.Mutex
	// queueMu runs background jobs one by one, so waiting doesn't use up their time.
	queueMu sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	closed  bool
	jobs    sync.WaitGroup
}

type snapshot struct {
	id, user, prefix, version string
	uid, raw                  string // the owner's native UID, the record
	meta                      page.Metadata
	ids, keys                 []string
	objects                   []device.Object
	load                      page.Load
}

func safeSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}

func (s *Service) snapshot(ctx context.Context, user, id string) (snapshot, error) {
	n := snapshot{user: user}
	var raw, rev, uid string
	err := s.server.DB.QueryRowContext(ctx, `SELECT boox_uid FROM users WHERE id = ?`, user).Scan(&uid)
	if err != nil {
		return n, err
	}
	err = s.server.DB.QueryRowContext(ctx, `SELECT doc_id, body, rev FROM docs WHERE user_id = ? AND (doc_id = ? OR doc_id = ?) AND db_id = ? AND type = '1' AND status = '1' AND deleted = FALSE`, user, id, uid+"#"+id, uid+"-NOTE_TREE").Scan(&n.id, &raw, &rev)
	if err != nil {
		return n, err
	}
	n.meta, err = page.ParseMetadata([]byte(raw))
	if err != nil {
		return n, err
	}
	if !safeSegment(n.id) || !safeSegment(user) || !safeSegment(n.meta.UniqueID) {
		return n, sql.ErrNoRows
	}
	n.uid, n.raw, n.prefix = uid, raw, uid+"/note/"+n.meta.UniqueID+"/"
	objects, err := s.device.List(ctx, user, n.prefix)
	if err != nil {
		return n, err
	}
	n.objects = objects
	h := sha256.New()
	io.WriteString(h, raw+"\x00"+rev)
	versions := make(map[string]string, len(objects))
	for _, o := range objects {
		key := strings.TrimPrefix(o.Key, n.prefix)
		n.keys = append(n.keys, key)
		versions[key] = o.Version
		io.WriteString(h, "\x00"+key+"\x00"+o.Version)
	}
	n.version = hex.EncodeToString(h.Sum(nil))[:16]
	n.load = func(key string) ([]byte, error) {
		version, ok := versions[key]
		if !ok {
			return nil, os.ErrNotExist
		}
		r, err := s.device.Open(ctx, user, n.prefix+key)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		raw, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(raw)
		if hex.EncodeToString(digest[:]) != version {
			return nil, fmt.Errorf("page object changed during rendering")
		}
		return raw, nil
	}
	n.meta, err = page.ResolvePages(n.meta, n.keys, n.load)
	if err != nil {
		return n, err
	}
	n.ids = page.PageIDs(n.meta.PageNameList)
	for _, id := range n.ids {
		if !safeSegment(id) {
			return n, fmt.Errorf("invalid page identity")
		}
	}
	return n, nil
}

func (s *Service) cachePath(n snapshot, id string, width int) string {
	return filepath.Join(s.root, n.user, n.meta.UniqueID, id+"@"+strconv.Itoa(width)+".png")
}

// cached reports whether both widths of the page's current version are on
// disk. Files are published atomically, so no lock is needed.
func (s *Service) cached(n snapshot, id string) bool {
	filename := s.cachePath(n, id, 468)
	version, err := os.ReadFile(filename + ".version")
	if err != nil || string(version) != n.version {
		return false
	}
	if _, err = os.Stat(filename); err != nil {
		return false
	}
	_, err = os.Stat(s.cachePath(n, id, 936))
	return err == nil
}

// ensure renders both supported widths once, then atomically publishes the
// version. Cache hits skip the lock, so a notebook PDF being written does
// not hold up pages already rendered.
func (s *Service) ensure(n snapshot, id string) error {
	if s.cached(n, id) {
		return nil
	}
	s.renderMu.Lock()
	defer s.renderMu.Unlock()
	if s.cached(n, id) {
		return nil
	}
	filename := s.cachePath(n, id, 468)
	pg, _, err := page.ShapePage(n.meta, id, n.keys, n.load)
	if err != nil {
		return err
	}
	for _, width := range []int{468, 936} {
		target := s.cachePath(n, id, width)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		if err := atomicFile(target, func(w io.Writer) error { return page.RenderPNG(w, pg, width, n.load) }); err != nil {
			return err
		}
	}
	return atomicFile(filename+".version", func(w io.Writer) error { _, err := io.WriteString(w, n.version); return err })
}

func atomicFile(target string, write func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(target), ".page-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = write(f)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), target)
}

func (s *Service) schedule(user, notebook, id string) {
	key := user + "/" + notebook + "/" + id
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if old := s.pending[key]; old != nil {
		old.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(250*time.Millisecond, func() {
		s.mu.Lock()
		if s.pending[key] != timer || s.closed {
			s.mu.Unlock()
			return
		}
		delete(s.pending, key)
		s.jobs.Add(1)
		s.mu.Unlock()
		defer s.jobs.Done()
		s.queueMu.Lock()
		defer s.queueMu.Unlock()
		ctx, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
		defer cancel()
		n, err := s.snapshot(ctx, user, notebook)
		if err == nil {
			for _, pid := range n.ids {
				if id == "" || pid == id {
					if err = s.ensure(n, pid); err != nil {
						break
					}
				}
			}
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) && s.ctx.Err() == nil {
			slog.Warn("note render failed", "notebook", notebook, "error", err, "cause", errors.Unwrap(err))
		}
	})
	s.pending[key] = timer
}

func (s *Service) changed(_ context.Context, d journal.Doc) {
	if !strings.HasSuffix(d.DbID, "-NOTE_TREE") || d.Deleted {
		return
	}
	if d.Type == "1" {
		s.schedule(d.UserID, d.DocID, "")
	} else if d.Parent != "" {
		s.schedule(d.UserID, d.Parent, "")
	}
}

func (s *Service) uploaded(_ context.Context, user, key string) {
	parts := strings.SplitN(key, "/", 4)
	if len(parts) != 4 || parts[1] != "note" || !safeSegment(parts[2]) {
		return
	}
	rest := parts[3]
	id := ""
	for _, prefix := range []string{"shape/", "point/", "template/json/"} {
		if strings.HasPrefix(rest, prefix) {
			id = strings.TrimPrefix(rest, prefix)
			id, _, _ = strings.Cut(id, "#")
			if prefix == "template/json/" {
				id = strings.TrimSuffix(id, ".template_json")
			}
			break
		}
	}
	if id != "" && !safeSegment(id) {
		return
	}
	s.schedule(user, parts[2], id)
}

// Close stops pending renders during server shutdown.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	s.cancel()
	for _, t := range s.pending {
		t.Stop()
	}
	s.mu.Unlock()
	s.jobs.Wait()
}
