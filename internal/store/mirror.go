package store

import (
	"bytes"
	"cmp"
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
	"slices"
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

// identity is the key an entry is stored and deduplicated under. A stub,
// a navigation entry standing for one book, uses its link.
func identity(e opds.Entry) string {
	switch {
	case e.ID != "":
		return e.ID
	case len(e.Acquisitions) > 0:
		return e.Acquisitions[0].Href
	case len(e.Navigation) > 0:
		return e.Navigation[0].Href
	}
	return ""
}
func (s *Service) cache(ctx context.Context, p provider, e opds.Entry) (entryRow, error) {
	raw, err := json.Marshal(e)
	if err != nil {
		return entryRow{}, err
	}
	id := identity(e)
	if id == "" {
		return entryRow{}, errors.New("store: entry has no identity")
	}
	row := entryRow{ID: entryID(p.ID, id), SourceID: p.ID, OwnerID: p.OwnerID, OpdsID: id, MatchKey: matchKey(e), Metadata: string(raw)}
	q := s.DB.NewInsert().Model(&row)
	if len(e.Acquisitions) == 0 {
		// A stub never overwrites the book it was completed into.
		q = q.On("CONFLICT (id) DO NOTHING")
	} else {
		q = q.On("CONFLICT (id) DO UPDATE").Set("metadata = EXCLUDED.metadata").Set("match_key = EXCLUDED.match_key")
	}
	_, err = q.Exec(ctx)
	return row, err
}

// complete returns the one book of a feed reached through from, the
// navigation entry standing for it: gutenberg.org search results link one
// feed per book. The book takes from's identity, so it keeps the ID its stub
// card was shown under.
func complete(f *opds.Feed, from *opds.Entry) (opds.Entry, bool) {
	if from == nil {
		return opds.Entry{}, false
	}
	if f.Publication {
		if len(f.Entries) == 0 {
			return opds.Entry{}, false
		}
		// The listing describes the book, its document this edition's files.
		e, d := *from, f.Entries[0]
		e.Feed, e.Acquisitions = d.Feed, d.Acquisitions
		e.Publisher, e.ISBN = cmp.Or(d.Publisher, e.Publisher), cmp.Or(d.ISBN, e.ISBN)
		e.Summary, e.Cover = cmp.Or(e.Summary, d.Summary), cmp.Or(e.Cover, d.Cover)
		e.Pages = cmp.Or(d.Pages, e.Pages)
		if !d.Published.IsZero() {
			e.Published = d.Published
		}
		return e, true
	}
	var book []opds.Entry
	for _, e := range mergeEditions(f.Entries) {
		if len(e.Acquisitions) > 0 {
			book = append(book, e)
		}
	}
	title := func(e opds.Entry) string { return strings.ToLower(strings.Join(strings.Fields(e.Title), " ")) }
	if len(book) != 1 || f.NextURL != "" || title(book[0]) != title(*from) {
		return opds.Entry{}, false
	}
	book[0].ID = identity(*from)
	return book[0], true
}

// bookLink reports whether a navigation entry may link to a single book's
// feed: gutenberg.org's search results and sorted lists, both query URLs,
// link a plain URL per book, while their query links lead to more lists
// ("Authors", "Popular").
func bookLink(from *opds.Entry, href string) bool {
	return from != nil && strings.Contains(from.Feed, "?") && !strings.Contains(href, "?")
}

// mergeEditions folds entries of one feed that are the same book (same title
// and first author, and no different language) into one, keeping the entry with
// the most formats and adding the others' formats as further editions;
// gutenberg.org lists every book twice, with and without images.
func mergeEditions(entries []opds.Entry) []opds.Entry {
	out := make([]opds.Entry, 0, len(entries))
	at := map[string][]int{}
	for _, e := range entries {
		if len(e.Acquisitions) == 0 {
			out = append(out, e)
			continue
		}
		key := matchKey(e)
		j := slices.IndexFunc(at[key], func(i int) bool {
			a, b := languageName(out[i].Language), languageName(e.Language)
			return a == "" || b == "" || strings.EqualFold(a, b)
		})
		if j < 0 {
			at[key] = append(at[key], len(out))
			out = append(out, e)
			continue
		}
		i := at[key][j]
		base, other := out[i], e
		if len(other.Acquisitions) > len(base.Acquisitions) {
			base, other = other, base
		}
		have := map[string]bool{}
		for _, a := range base.Acquisitions {
			have[a.Href] = true
		}
		acq := slices.Clone(base.Acquisitions)
		eds := slices.Clone(editions(base))
		rest := other.Acquisitions
		for _, ed := range editions(other) {
			before := len(acq)
			for _, a := range rest[:ed.Files] {
				if !have[a.Href] {
					acq = append(acq, a)
				}
			}
			rest = rest[ed.Files:]
			if ed.Files = len(acq) - before; ed.Files > 0 {
				eds = append(eds, ed)
			}
		}
		base.Acquisitions, base.Editions = acq, eds
		base.Language = cmp.Or(base.Language, other.Language)
		out[i] = base
	}
	return out
}

// editions lists a book's editions; an entry that was not merged is one.
func editions(e opds.Entry) []opds.Edition {
	if len(e.Editions) > 0 {
		return e.Editions
	}
	return []opds.Edition{{Files: len(e.Acquisitions), Publisher: e.Publisher, Published: e.Published, ISBN: e.ISBN, Pages: e.Pages}}
}

// fileOf returns the index of the file of e that b was added from: the one at
// its URL or, when the source moved its files, the first of its format.
func fileOf(e opds.Entry, b ExternalBook) int {
	i := slices.IndexFunc(e.Acquisitions, func(a opds.Acquisition) bool { return a.Href == b.DownloadURL })
	if i < 0 {
		i = slices.IndexFunc(e.Acquisitions, func(a opds.Acquisition) bool { return a.Format == b.Format })
	}
	return max(i, 0)
}

// walk visits acquisition entries once, traversing navigation feeds and next links.
// Without a query it also follows the sections feeds link themselves; on search
// results those lead to books that do not match.
// Returning false stops early; the Store can fetch only enough results for its page.
// A shallow walk does not download book feeds missing from the cache: it
// visits the navigation entry linking to it instead, a stub without
// acquisitions, so the Store can show the page before the books' details.
// A feed that ran out of time is reported once nothing else is left to visit.
// OPDS 2.0 lists hold whole books, so they are read one at a time and only when
// more books are needed. A list whose page had nothing free waits for the others.
// A book its feed promises to be free is always a stub: openlibrary.org would
// need a slow request for each.
func walk(ctx context.Context, c *opds.Client, query string, shallow bool, visit func(opds.Entry) (bool, error)) error {
	var root *opds.Feed
	var err error
	if query == "" {
		root, err = c.Root(ctx)
	} else {
		root, err = c.Search(ctx, query)
	}
	if err != nil {
		return err
	}
	offline := *c
	offline.Offline, offline.Refresh = true, false
	type link struct {
		url  string
		from *opds.Entry // the navigation entry, nil for a next page
		// book links the OPDS 2.0 document of from; json is in an OPDS 2.0 feed.
		book, json bool
	}
	isStub := func(l link) bool { return l.book && (shallow || l.from.Free) || shallow && bookLink(l.from, l.url) }
	type step struct {
		link
		feed *opds.Feed // nil for a stub
	}
	seen := map[string]bool{c.CatalogURL: true}
	entries := map[string]bool{}
	queue := []step{{feed: root}}
	var links []link
	var late error
	for len(queue) > 0 || len(links) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(queue) == 0 {
			// Search results on catalogs like gutenberg.org link one feed per
			// book; fetch the next few in parallel, keeping their order. A
			// broken link (gutenberg.org's author search answers 404) is
			// skipped rather than hiding the rest of the catalog.
			var batch []step
			pick := func(limit int, take func(link) bool) {
				var rest []link
				for _, l := range links {
					switch {
					case len(batch) == limit || !take(l):
						rest = append(rest, l)
					case !seen[l.url]:
						seen[l.url] = true
						batch = append(batch, step{link: l})
					}
				}
				links = rest
			}
			// Stubs answer at once; other links can wait for the details.
			pick(8, isStub)
			if len(batch) == 0 {
				pick(4, func(l link) bool { return l.book })
			}
			if len(batch) == 0 {
				pick(8, func(l link) bool { return !l.json })
			}
			if len(batch) == 0 {
				pick(1, func(link) bool { return true })
			}
			ok, errs := make([]bool, len(batch)), make([]error, len(batch))
			var wg sync.WaitGroup
			for i := range batch {
				wg.Go(func() {
					b := &batch[i]
					client, err := c, error(nil)
					if isStub(b.link) {
						client = &offline
					}
					if b.book {
						b.feed, err = client.GetPublication(ctx, b.url)
					} else {
						b.feed, err = client.GetFeed(ctx, b.url)
					}
					if client == &offline && errors.Is(err, opds.ErrNotCached) {
						ok[i] = true
						return
					}
					ok[i], errs[i] = err == nil, err
				})
			}
			wg.Wait()
			for i, b := range batch {
				if ok[i] {
					queue = append(queue, b)
				} else if errors.Is(errs[i], context.DeadlineExceeded) {
					late = errs[i]
				}
			}
			continue
		}
		st := queue[0]
		queue = queue[1:]
		var page []opds.Entry
		var sections []opds.Link
		if st.feed == nil {
			page = []opds.Entry{*st.from}
		} else if book, ok := complete(st.feed, st.from); ok {
			c.SetKind(ctx, st.url, opds.KindBook)
			page = []opds.Entry{book}
		} else {
			page = mergeEditions(st.feed.Entries)
			if query == "" {
				sections = st.feed.Navigation
			}
		}
		for i := range page {
			e := &page[i]
			if len(e.Acquisitions) > 0 || st.feed == nil {
				key := identity(*e)
				if entries[key] {
					continue
				}
				entries[key] = true
				more, err := visit(*e)
				if err != nil {
					return err
				}
				if !more {
					return nil
				}
				if st.feed == nil {
					continue
				}
			}
			for _, l := range e.Navigation {
				links = append(links, link{l.Href, e, l.IsPublication(), st.feed.JSON})
			}
		}
		for _, l := range sections {
			links = append(links, link{url: l.Href, json: st.feed.JSON})
		}
		if st.feed != nil && st.feed.NextURL != "" {
			next := link{url: st.feed.NextURL, json: st.feed.JSON}
			if next.json && len(page) == 0 {
				links = append(links, next)
			} else {
				links = append([]link{next}, links...)
			}
		}
	}
	return late
}

// Add publishes a selected OPDS format. Its bytes are kept for a day, so the
// tablet's download doesn't wait for a slow source again.
func (s *Service) Add(ctx context.Context, userID, entry string, formatIndex int) (ExternalBook, error) {
	s.mirrorMu.Lock()
	defer s.mirrorMu.Unlock()
	_, e, p, err := s.cached(ctx, userID, entry)
	if err != nil {
		return ExternalBook{}, err
	}
	if e, err = s.fill(ctx, p, e, false); err != nil {
		return ExternalBook{}, err
	}
	return s.publish(ctx, userID, p, e, formatIndex, true)
}

// fill completes a stub from its book's feed or, with refresh, reads the
// entry again from its feed, and stores what it found. An entry missing from
// the feed stays as it was.
func (s *Service) fill(ctx context.Context, p provider, e opds.Entry, refresh bool) (opds.Entry, error) {
	u, stub := e.Feed, len(e.Acquisitions) == 0 && len(e.Navigation) > 0
	document := len(e.Navigation) > 0 && e.Navigation[0].IsPublication()
	if stub {
		u = e.Navigation[0].Href
	} else if !refresh || u == "" {
		return e, nil
	}
	c, err := s.client(p)
	if err != nil {
		return e, err
	}
	c.Refresh = refresh
	get := c.GetFeed
	if document {
		get = c.GetPublication
	}
	f, err := get(ctx, u)
	if err != nil {
		return e, err
	}
	found, ok := complete(f, &e)
	if ok && stub && !document {
		c.SetKind(ctx, u, opds.KindBook)
	}
	for _, m := range mergeEditions(f.Entries) {
		if !ok && identity(m) == identity(e) {
			found, ok = m, true
		}
	}
	if !ok {
		return e, nil
	}
	_, err = s.cache(ctx, p, found)
	return found, err
}

// publish adds one file of e to the user's library, unless it is there. With
// keep, for a file someone chose, its bytes are kept for a day; without, for a
// mirrored source, any file of the same format will do.
func (s *Service) publish(ctx context.Context, userID string, p provider, e opds.Entry, formatIndex int, keep bool) (ExternalBook, error) {
	if formatIndex < 0 || formatIndex >= len(e.Acquisitions) {
		return ExternalBook{}, errors.New("Choose a format.")
	}
	a := e.Acquisitions[formatIndex]
	// Books are unique by entry and format, but an entry can have several files
	// of one format. The first one added takes the entry's ID, others their URL.
	opdsID := identity(e)
	var rows []ExternalBook
	err := s.DB.NewSelect().Model(&rows).Where("user_id = ? AND source_id = ? AND opds_id IN (?, ?) AND format = ?", userID, p.ID, opdsID, a.Href, a.Format).Scan(ctx)
	if err != nil {
		return ExternalBook{}, err
	}
	var existing ExternalBook
	taken := false
	for _, b := range rows {
		if keep && b.OpdsID != a.Href && e.Acquisitions[fileOf(e, b)].Href != a.Href {
			taken = true
		} else {
			existing = b
		}
	}
	if existing.ID != "" {
		opdsID = existing.OpdsID
		var live int
		err = s.DB.QueryRowContext(ctx, "SELECT count(*) FROM docs WHERE user_id = ? AND doc_id LIKE ? AND status = '0' AND deleted = ?", userID, "%#"+existing.DocID, false).Scan(&live)
		if err != nil {
			return existing, err
		}
		if live > 0 {
			return existing, nil
		}
	} else if taken {
		opdsID = a.Href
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
	const maxSize = 128 << 20
	if download.Size > maxSize {
		return existing, books.ErrInvalid
	}
	file, err := os.CreateTemp("", "floox-book-*")
	if err != nil {
		return existing, err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	size, err := io.Copy(file, io.LimitReader(download.Body, maxSize+1))
	if err != nil {
		return existing, err
	}
	if size == 0 || size > maxSize {
		return existing, books.ErrInvalid
	}
	// Some servers call every file text/html, but a book doesn't start with a tag.
	head := make([]byte, 64)
	n, _ := file.ReadAt(head, 0)
	if strings.Contains(download.ContentType, "html") && !strings.Contains(a.Format, "HTML") && bytes.HasPrefix(bytes.TrimSpace(head[:n]), []byte("<")) {
		return existing, errors.New("store: the source sent a web page instead of the book")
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
	upsert := func(row *ExternalBook) error {
		_, err := s.DB.NewInsert().Model(row).On("CONFLICT (id) DO UPDATE").Set("added_at = EXCLUDED.added_at").Set("doc_id = EXCLUDED.doc_id").Set("oss_key = EXCLUDED.oss_key").Set("download_url = EXCLUDED.download_url").Set("fingerprint = EXCLUDED.fingerprint").Set("koreader_md5 = EXCLUDED.koreader_md5").Set("size = EXCLUDED.size").Exec(ctx)
		return err
	}
	row := ExternalBook{ID: cmp.Or(existing.ID, entryID(userID+p.ID, opdsID+"\x00"+a.Format)), UserID: userID, SourceID: p.ID, OpdsID: opdsID, Title: e.Title, Author: strings.Join(e.Authors, ", "), Fingerprint: fingerprint, KoreaderMD5: partial, Size: size, Format: a.Format, DownloadURL: a.Href, AddedAt: time.Now().UnixMilli()}
	inserted := false
	// The object is listable before the record reaches the tablet, which
	// looks for the file as soon as it syncs the record.
	_, _, err = s.Books.Publish(ctx, userID, books.NewBook{Title: e.Title, Author: row.Author, Filename: filename, Format: strings.ToLower(a.Format), Size: size, Fingerprint: fingerprint}, func(docID, key string) error {
		row.DocID, row.OssKey = docID, key
		if blobs := s.blobs(); keep && blobs != nil {
			if _, err := blobs.Put(ctx, copyPrefix+docID, io.NewSectionReader(file, 0, size)); err != nil {
				s.logError("keeping a book copy failed", err) // the tablet gets it from the source
			}
		}
		inserted = true
		return upsert(&row)
	})
	if err != nil {
		if inserted && existing.ID == "" {
			_, uerr := s.DB.NewDelete().Model(&row).WherePK().Exec(ctx)
			err = errors.Join(err, uerr)
		} else if inserted {
			err = errors.Join(err, upsert(&existing))
		}
		return existing, err
	}
	return row, nil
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
	return walk(ctx, c, "", false, func(e opds.Entry) (bool, error) {
		if _, err := s.cache(ctx, p, e); err != nil {
			return false, err
		}
		e, err := s.fill(ctx, p, e, false)
		if err != nil {
			s.logError("mirror entry failed", err)
			return true, ctx.Err()
		}
		// Tablets don't play audiobooks; a book can have both.
		file := slices.IndexFunc(e.Acquisitions, func(a opds.Acquisition) bool { return !strings.HasPrefix(a.Type, "audio/") })
		if file < 0 {
			return true, nil
		}
		// One bad entry must not hide the rest of the source.
		// Copies of a whole library would take its size again.
		if _, err := s.publish(ctx, source.UserID, p, e, file, false); err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			s.logError("mirror entry failed", err)
		}
		return true, nil
	})
}

// Warm loads the first Store page of every catalogue and in-store source, so
// the Store landing page never waits on a cold catalogue.
func (s *Service) Warm(ctx context.Context) error {
	var sources []Source
	if err := s.DB.NewSelect().Model(&sources).Where("in_store = ?", true).Scan(ctx); err != nil {
		return err
	}
	catalogues, err := s.catalogues(ctx)
	if err != nil {
		return err
	}
	providers := make([]provider, 0, len(sources)+len(catalogues))
	for _, p := range sources {
		providers = append(providers, sourceProvider(p))
	}
	for _, p := range catalogues {
		providers = append(providers, catalogueProvider(p))
	}
	var failures []error
	for _, p := range providers {
		c, err := s.client(p)
		if err == nil {
			n := 0
			tctx, cancel := context.WithTimeout(ctx, time.Minute)
			err = walk(tctx, c, "", false, func(e opds.Entry) (bool, error) {
				n++
				_, err := s.cache(tctx, p, e)
				return n <= perPage, err
			})
			cancel()
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failures = append(failures, fmt.Errorf("%s: %w", p.Name, err))
		}
	}
	return errors.Join(failures...)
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
