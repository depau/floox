package opds

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/uptrace/bun"
)

// maxCachedBody is the largest feed response kept in the cache. Larger
// responses are parsed without caching.
const maxCachedBody = 2 << 20

// Kind tells how long a cached feed stays fresh.
type Kind int

const (
	// KindCatalog is a root, navigation or next page: 15 minutes.
	KindCatalog Kind = iota
	// KindSearch is a search results page: 1 hour.
	KindSearch
	// KindBook is one publication's own feed: 7 days.
	KindBook
)

// TTL is how long each kind of feed is served without revalidation.
var TTL = [...]time.Duration{KindCatalog: 15 * time.Minute, KindSearch: time.Hour, KindBook: 7 * 24 * time.Hour}

// ErrNotCached is what an Offline client returns for a feed it would have to download.
var ErrNotCached = errors.New("opds: feed not cached")

// Cache keeps successful feed responses keyed by URL and credentials: a
// bounded in-memory LRU in front of the optional opds_cache table. Expired
// entries are still served while one background request per URL
// revalidates them.
type Cache struct {
	// DB, when set, persists feeds across restarts.
	DB *bun.DB
	// MaxRows and MaxRowBytes bound the opds_cache table; the oldest
	// fetches are dropped first.
	MaxRows     int
	MaxRowBytes int64

	mu         sync.Mutex
	maxEntries int
	maxBytes   int
	bytes      int
	entries    map[string]*cacheEntry
	order      *list.List
	flights    map[string]*flight

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	now func() time.Time
}

type cacheEntry struct {
	key, scope, base   string
	body               []byte
	etag, lastModified string
	kind               Kind
	fetched            time.Time
	elem               *list.Element
}

func (e *cacheEntry) expires() time.Time { return e.fetched.Add(TTL[e.kind]) }

type flight struct {
	done  chan struct{}
	entry *cacheEntry
	err   error
}

type cacheRow struct {
	bun.BaseModel `bun:"table:opds_cache"`
	URLKey        string `bun:"url_key,pk"`
	Scope         string
	BaseURL       string `bun:"base_url"`
	Body          string
	Etag          string
	LastModified  string
	Kind          int
	Size          int64
	FetchedAt     int64
	ExpiresAt     int64
}

// NewCache returns a cache holding at most maxEntries feeds and maxBytes of
// bodies in memory. Close stops its background revalidations.
func NewCache(maxEntries, maxBytes int) *Cache {
	ctx, cancel := context.WithCancel(context.Background())
	return &Cache{
		MaxRows: 4000, MaxRowBytes: 128 << 20,
		maxEntries: max(maxEntries, 1), maxBytes: max(maxBytes, 0),
		entries: make(map[string]*cacheEntry), order: list.New(), flights: make(map[string]*flight),
		ctx: ctx, cancel: cancel, now: time.Now,
	}
}

// Close cancels background revalidations and waits for them to stop.
func (c *Cache) Close() {
	c.mu.Lock()
	c.cancel()
	c.mu.Unlock()
	c.wg.Wait()
}

// lookup returns a copy of the cached entry from memory, else from the
// database, fresh or not.
func (c *Cache) lookup(ctx context.Context, key string) *cacheEntry {
	c.mu.Lock()
	if e := c.entries[key]; e != nil {
		c.order.MoveToFront(e.elem)
		cp := *e
		c.mu.Unlock()
		return &cp
	}
	c.mu.Unlock()
	if c.DB == nil {
		return nil
	}
	var row cacheRow
	if err := c.DB.NewSelect().Model(&row).Where("url_key = ?", key).Scan(ctx); err != nil {
		return nil
	}
	e := &cacheEntry{key: key, scope: row.Scope, base: row.BaseURL, body: []byte(row.Body), etag: row.Etag, lastModified: row.LastModified, kind: Kind(row.Kind), fetched: time.UnixMilli(row.FetchedAt)}
	c.remember(e)
	cp := *e
	return &cp
}

// remember puts e in memory, evicting the least recently used entries.
func (c *Cache) remember(e *cacheEntry) {
	if len(e.body) > maxCachedBody || (c.maxBytes > 0 && len(e.body) > c.maxBytes) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old := c.entries[e.key]; old != nil {
		c.remove(old)
	}
	e.elem = c.order.PushFront(e)
	c.entries[e.key] = e
	c.bytes += len(e.body)
	for len(c.entries) > c.maxEntries || (c.maxBytes > 0 && c.bytes > c.maxBytes) {
		c.remove(c.order.Back().Value.(*cacheEntry))
	}
}

func (c *Cache) remove(e *cacheEntry) {
	c.order.Remove(e.elem)
	delete(c.entries, e.key)
	c.bytes -= len(e.body)
}

// put stores a fetched feed in memory and in the database.
func (c *Cache) put(ctx context.Context, e *cacheEntry) {
	if len(e.body) > maxCachedBody {
		return
	}
	cp := *e
	c.remember(&cp)
	// PostgreSQL TEXT takes neither invalid UTF-8 nor NUL; such feeds stay in memory.
	if c.DB == nil || !utf8.Valid(e.body) || bytes.IndexByte(e.body, 0) >= 0 {
		return
	}
	row := cacheRow{URLKey: e.key, Scope: e.scope, BaseURL: e.base, Body: string(e.body), Etag: e.etag, LastModified: e.lastModified, Kind: int(e.kind), Size: int64(len(e.body)), FetchedAt: e.fetched.UnixMilli(), ExpiresAt: e.expires().UnixMilli()}
	q := c.DB.NewInsert().Model(&row).On("CONFLICT (url_key) DO UPDATE")
	for _, col := range []string{"scope", "base_url", "body", "etag", "last_modified", "kind", "size", "fetched_at", "expires_at"} {
		q = q.Set(col + " = EXCLUDED." + col)
	}
	if _, err := q.Exec(ctx); err != nil {
		slog.Warn("opds: caching feed failed", "error", err)
		return
	}
	// Keep the newest fetches within both bounds.
	if _, err := c.DB.NewRaw(`DELETE FROM opds_cache WHERE url_key IN (SELECT url_key FROM (
 SELECT url_key, row_number() OVER (ORDER BY fetched_at DESC, url_key) AS n,
 sum(size) OVER (ORDER BY fetched_at DESC, url_key ROWS UNBOUNDED PRECEDING) AS total FROM opds_cache) t
 WHERE n > ? OR total > ?)`, c.MaxRows, c.MaxRowBytes).Exec(ctx); err != nil {
		slog.Warn("opds: trimming feed cache failed", "error", err)
	}
}

// touch records a 304 answer: the cached body is current as of fetched.
func (c *Cache) touch(ctx context.Context, e *cacheEntry) {
	c.mu.Lock()
	if m := c.entries[e.key]; m != nil {
		m.fetched = e.fetched
	}
	c.mu.Unlock()
	if c.DB != nil {
		_, _ = c.DB.NewUpdate().Model((*cacheRow)(nil)).Set("fetched_at = ?", e.fetched.UnixMilli()).Set("expires_at = ?", e.expires().UnixMilli()).Where("url_key = ?", e.key).Exec(ctx)
	}
}

// setKind changes how long a cached feed stays fresh.
func (c *Cache) setKind(ctx context.Context, key string, kind Kind) {
	c.mu.Lock()
	e := c.entries[key]
	if e == nil || e.kind == kind {
		c.mu.Unlock()
		return
	}
	e.kind = kind
	expires := e.expires()
	c.mu.Unlock()
	if c.DB != nil {
		_, _ = c.DB.NewUpdate().Model((*cacheRow)(nil)).Set("kind = ?", int(kind)).Set("expires_at = ?", expires.UnixMilli()).Where("url_key = ?", key).Exec(ctx)
	}
}

// Forget drops every feed fetched for scope, such as a deleted catalogue.
func (c *Cache) Forget(ctx context.Context, scope string) error {
	c.mu.Lock()
	for _, e := range c.entries {
		if e.scope == scope {
			c.remove(e)
		}
	}
	c.mu.Unlock()
	if c.DB == nil {
		return nil
	}
	_, err := c.DB.NewDelete().Model((*cacheRow)(nil)).Where("scope = ?", scope).Exec(ctx)
	return err
}

// join runs fn as the only request for key, or waits for the one already running.
func (c *Cache) join(ctx context.Context, key string, fn func() (*cacheEntry, error)) (*cacheEntry, error) {
	c.mu.Lock()
	if f := c.flights[key]; f != nil {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.entry, f.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f := &flight{done: make(chan struct{})}
	c.flights[key] = f
	c.mu.Unlock()
	f.entry, f.err = fn()
	c.land(key, f)
	return f.entry, f.err
}

// background revalidates key unless a request for it is already running.
func (c *Cache) background(key string, fn func(context.Context) (*cacheEntry, error)) {
	c.mu.Lock()
	if c.flights[key] != nil || c.ctx.Err() != nil {
		c.mu.Unlock()
		return
	}
	f := &flight{done: make(chan struct{})}
	c.flights[key] = f
	c.wg.Add(1)
	c.mu.Unlock()
	go func() {
		defer c.wg.Done()
		ctx, cancel := context.WithTimeout(c.ctx, time.Minute)
		defer cancel()
		f.entry, f.err = fn(ctx)
		if f.err != nil && ctx.Err() == nil {
			slog.Warn("opds: revalidating feed failed", "error", f.err)
		}
		c.land(key, f)
	}()
}

func (c *Cache) land(key string, f *flight) {
	c.mu.Lock()
	delete(c.flights, key)
	c.mu.Unlock()
	close(f.done)
}

// cacheKey scopes cached responses by credentials so personal feeds never
// share a cache entry with another account's request.
func (c *Client) cacheKey(u string) string {
	if c.Username == "" && c.Password == "" {
		return u
	}
	sum := sha256.Sum256([]byte(c.Username + "\x00" + c.Password))
	return u + " " + hex.EncodeToString(sum[:8]) // a URL never holds a raw space
}

// SetKind marks the cached feed at u as kind, so it stays fresh for that
// kind's lifetime; the Store learns a feed holds one book only after parsing it.
func (c *Client) SetKind(ctx context.Context, u string, kind Kind) {
	if c.Cache != nil {
		c.Cache.setKind(ctx, c.cacheKey(u), kind)
	}
}
