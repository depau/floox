package opds

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"sync"
	"time"
)

// maxCachedBody is the largest feed response kept in the cache. Larger
// responses are streamed without caching.
const maxCachedBody = 2 << 20

// Cache is a bounded in-memory cache of successful feed responses, keyed by
// URL and credentials. Entries expire after ttl; the least recently used are
// evicted to stay within maxEntries and maxBytes.
type Cache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	maxBytes   int
	bytes      int
	entries    map[string]*cacheEntry
	order      *list.List

	now func() time.Time
}

type cacheEntry struct {
	key     string
	body    []byte
	header  http.Header
	expires time.Time
	elem    *list.Element
}

// NewCache returns a cache with the given lifetime and capacity limits.
func NewCache(ttl time.Duration, maxEntries, maxBytes int) *Cache {
	if maxEntries < 1 {
		maxEntries = 1
	}
	if maxBytes < 0 {
		maxBytes = 0
	}
	return &Cache{ttl: ttl, maxEntries: maxEntries, maxBytes: maxBytes, entries: make(map[string]*cacheEntry), order: list.New(), now: time.Now}
}

// Get returns a cached response body and headers, if present and fresh.
func (c *Cache) Get(key string) ([]byte, http.Header, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[key]
	if entry == nil {
		return nil, nil, false
	}
	if c.now().After(entry.expires) {
		c.remove(entry)
		return nil, nil, false
	}
	c.order.MoveToFront(entry.elem)
	return entry.body, entry.header.Clone(), true
}

// Put stores a response under key, evicting expired or least recently used
// entries as needed.
func (c *Cache) Put(key string, body []byte, header http.Header) {
	if c.ttl <= 0 || len(body) > maxCachedBody || (c.maxBytes > 0 && len(body) > c.maxBytes) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old := c.entries[key]; old != nil {
		c.remove(old)
	}
	entry := &cacheEntry{key: key, body: body, header: header.Clone(), expires: c.now().Add(c.ttl)}
	entry.elem = c.order.PushFront(entry)
	c.entries[key] = entry
	c.bytes += len(body)
	for len(c.entries) > c.maxEntries || (c.maxBytes > 0 && c.bytes > c.maxBytes) {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		c.remove(oldest.Value.(*cacheEntry))
	}
}

func (c *Cache) remove(entry *cacheEntry) {
	c.order.Remove(entry.elem)
	delete(c.entries, entry.key)
	c.bytes -= len(entry.body)
}

// cacheKey scopes cached responses by credentials so personal feeds never
// share a cache entry with another account's request.
func (c *Client) cacheKey(u string) string {
	if c.Username == "" && c.Password == "" {
		return u
	}
	sum := sha256.Sum256([]byte(c.Username + "\x00" + c.Password))
	return u + "\x00" + hex.EncodeToString(sum[:8])
}

type replayBody struct {
	io.Reader
	io.Closer
}
