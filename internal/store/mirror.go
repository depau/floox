package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/kosync"
	"github.com/depau/floox/internal/opds"
)

func entryID(source, id string) string {
	sum := sha256.Sum256([]byte(source + "\x00" + id))
	return hex.EncodeToString(sum[:16])
}
func matchKey(e opds.Entry) string {
	author := ""
	if len(e.Authors) > 0 {
		author = e.Authors[0]
	}
	return strings.ToLower(strings.Join(strings.Fields(e.Title+" | "+author), " "))
}
func (s *Service) cache(ctx context.Context, p provider, e opds.Entry) (entryRow, error) {
	raw, err := json.Marshal(e)
	if err != nil {
		return entryRow{}, err
	}
	id := e.ID
	if id == "" && len(e.Acquisitions) > 0 {
		id = e.Acquisitions[0].Href
	}
	if id == "" {
		return entryRow{}, errors.New("store: entry has no identity")
	}
	row := entryRow{ID: entryID(p.ID, id), SourceID: p.ID, OwnerID: p.OwnerID, OpdsID: id, MatchKey: matchKey(e), Metadata: string(raw)}
	_, err = s.DB.NewInsert().Model(&row).On("CONFLICT (id) DO UPDATE").Set("metadata = EXCLUDED.metadata").Set("match_key = EXCLUDED.match_key").Exec(ctx)
	return row, err
}

// mergeEditions folds entries of one feed that are the same book (same title
// and first author) into one, keeping the entry with the most formats and
// adding the others' formats; gutenberg.org lists every book twice, with and
// without images.
func mergeEditions(entries []opds.Entry) []opds.Entry {
	out := make([]opds.Entry, 0, len(entries))
	at := map[string]int{}
	for _, e := range entries {
		if len(e.Acquisitions) == 0 {
			out = append(out, e)
			continue
		}
		key := matchKey(e)
		i, ok := at[key]
		if !ok {
			at[key] = len(out)
			out = append(out, e)
			continue
		}
		base, other := out[i], e
		if len(other.Acquisitions) > len(base.Acquisitions) {
			base, other = other, base
		}
		have := map[string]bool{}
		for _, a := range base.Acquisitions {
			have[a.Href] = true
		}
		acq := append([]opds.Acquisition(nil), base.Acquisitions...)
		for _, a := range other.Acquisitions {
			if !have[a.Href] {
				acq = append(acq, a)
			}
		}
		base.Acquisitions = acq
		out[i] = base
	}
	return out
}

// walk visits acquisition entries once, traversing navigation feeds and next links.
// Returning false stops early; the Store can fetch only enough results for its page.
func walk(ctx context.Context, c *opds.Client, query string, visit func(opds.Entry) (bool, error)) error {
	root, err := c.Root(ctx)
	if err != nil {
		return err
	}
	if query != "" {
		root, err = c.Search(ctx, query)
		if err != nil {
			return err
		}
	}
	seen := map[string]bool{c.CatalogURL: true}
	entries := map[string]bool{}
	queue := []*opds.Feed{root}
	urls := []string{}
	for len(queue) > 0 || len(urls) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(queue) == 0 {
			// Search results on catalogs like gutenberg.org link one feed per
			// book; fetch the next few in parallel, keeping their order. A
			// broken link (gutenberg.org's author search answers 404) is
			// skipped rather than hiding the rest of the catalog.
			var batch []string
			for len(urls) > 0 && len(batch) < 8 {
				u := urls[0]
				urls = urls[1:]
				if !seen[u] {
					seen[u] = true
					batch = append(batch, u)
				}
			}
			feeds := make([]*opds.Feed, len(batch))
			var wg sync.WaitGroup
			for i, u := range batch {
				wg.Go(func() { feeds[i], _ = c.GetFeed(ctx, u) })
			}
			wg.Wait()
			for _, f := range feeds {
				if f != nil {
					queue = append(queue, f)
				}
			}
			continue
		}
		f := queue[0]
		queue = queue[1:]
		for _, e := range mergeEditions(f.Entries) {
			if len(e.Acquisitions) > 0 {
				key := e.ID
				if key == "" {
					key = e.Acquisitions[0].Href
				}
				if entries[key] {
					continue
				}
				entries[key] = true
				more, err := visit(e)
				if err != nil {
					return err
				}
				if !more {
					return nil
				}
			}
			for _, link := range e.Navigation {
				urls = append(urls, link.Href)
			}
		}
		if f.NextURL != "" {
			urls = append([]string{f.NextURL}, urls...)
		}
	}
	return nil
}

// Add publishes a selected OPDS format without retaining its bytes locally.
func (s *Service) Add(ctx context.Context, userID, entry string, formatIndex int) (ExternalBook, error) {
	s.mirrorMu.Lock()
	defer s.mirrorMu.Unlock()
	_, e, p, err := s.cached(ctx, userID, entry)
	if err != nil {
		return ExternalBook{}, err
	}
	return s.publish(ctx, userID, p, e, formatIndex)
}
func (s *Service) publish(ctx context.Context, userID string, p provider, e opds.Entry, formatIndex int) (ExternalBook, error) {
	if formatIndex < 0 || formatIndex >= len(e.Acquisitions) {
		return ExternalBook{}, errors.New("Choose a format.")
	}
	a := e.Acquisitions[formatIndex]
	opdsID := e.ID
	if opdsID == "" {
		opdsID = a.Href
	}
	var existing ExternalBook
	err := s.DB.NewSelect().Model(&existing).Where("user_id = ? AND source_id = ? AND opds_id = ? AND format = ?", userID, p.ID, opdsID, a.Format).Scan(ctx)
	if err == nil {
		var live int
		err = s.DB.QueryRowContext(ctx, "SELECT count(*) FROM docs WHERE user_id = ? AND doc_id LIKE ? AND status = '0' AND deleted = ?", userID, "%#"+existing.DocID, false).Scan(&live)
		if err != nil {
			return existing, err
		}
		if live > 0 {
			return existing, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return existing, err
	}
	c, err := s.client(p)
	if err != nil {
		return existing, err
	}
	download, err := c.Download(ctx, a.Href)
	if err != nil {
		return existing, err
	}
	defer download.Body.Close()
	file, err := os.CreateTemp("", "floox-book-*")
	if err != nil {
		return existing, err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	const maxSize = 128 << 20
	size, err := io.Copy(file, io.LimitReader(download.Body, maxSize+1))
	if err != nil {
		return existing, err
	}
	if size == 0 || size > maxSize {
		return existing, books.ErrInvalid
	}
	fingerprint, err := books.Fingerprint(file, size)
	if err != nil {
		return existing, err
	}
	partial, err := kosync.PartialMD5(file, size)
	if err != nil {
		return existing, err
	}
	filename := "book." + strings.ToLower(a.Format)
	if u, err := url.Parse(a.Href); err == nil {
		base := path.Base(u.Path)
		if len(base) < 240 && strings.EqualFold(path.Ext(base), "."+a.Format) {
			filename = base
		}
	}
	if s.Books == nil {
		return existing, errors.New("Book sync is not configured.")
	}
	docID, key, err := s.Books.Publish(ctx, userID, books.NewBook{Title: e.Title, Author: strings.Join(e.Authors, ", "), Filename: filename, Format: strings.ToLower(a.Format), Size: size, Fingerprint: fingerprint})
	if err != nil {
		return existing, err
	}
	row := ExternalBook{ID: entryID(userID+p.ID, opdsID+"\x00"+a.Format), UserID: userID, SourceID: p.ID, OpdsID: opdsID, Title: e.Title, Author: strings.Join(e.Authors, ", "), Fingerprint: fingerprint, KoreaderMD5: partial, Size: size, Format: a.Format, DownloadURL: a.Href, DocID: docID, OssKey: key, AddedAt: time.Now().UnixMilli()}
	_, err = s.DB.NewInsert().Model(&row).On("CONFLICT (id) DO UPDATE").Set("added_at = EXCLUDED.added_at").Set("doc_id = EXCLUDED.doc_id").Set("oss_key = EXCLUDED.oss_key").Set("download_url = EXCLUDED.download_url").Set("fingerprint = EXCLUDED.fingerprint").Set("koreader_md5 = EXCLUDED.koreader_md5").Set("size = EXCLUDED.size").Exec(ctx)
	return row, err
}

// MirrorSource publishes every acquisition entry from one enabled personal source.
func (s *Service) MirrorSource(ctx context.Context, sourceID string) error {
	s.mirrorMu.Lock()
	defer s.mirrorMu.Unlock()
	var source Source
	if err := s.DB.NewSelect().Model(&source).Where("id = ? AND in_library = ?", sourceID, true).Scan(ctx); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	p := sourceProvider(source)
	c, err := s.client(p)
	if err != nil {
		return err
	}
	return walk(ctx, c, "", func(e opds.Entry) (bool, error) {
		if _, err := s.cache(ctx, p, e); err != nil {
			return false, err
		}
		// One bad entry must not hide the rest of the source.
		if _, err := s.publish(ctx, source.UserID, p, e, 0); err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			s.logError("mirror entry failed", err)
		}
		return true, nil
	})
}
func (s *Service) MirrorAll(ctx context.Context) error {
	var ids []string
	if err := s.DB.NewSelect().Table("sources").Column("id").Where("in_library = ?", true).Scan(ctx, &ids); err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if err := s.MirrorSource(ctx, id); err != nil {
			failures = append(failures, fmt.Errorf("source %s: %w", id, err))
		}
	}
	return errors.Join(failures...)
}
