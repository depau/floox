package opds

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/depau/floox/internal/dbtest"
	"github.com/uptrace/bun"
)

// feedServer serves one-entry feeds whose title is the request's generation,
// counting requests and answering If-None-Match with 304 while the
// generation is unchanged.
type feedServer struct {
	*httptest.Server
	requests    atomic.Int32
	conditional atomic.Int32
	generation  atomic.Int32
	delay       time.Duration
	release     chan struct{} // when set, requests wait for it
}

func newFeedServer(t *testing.T) *feedServer {
	fs := &feedServer{}
	fs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fs.requests.Add(1)
		if fs.release != nil {
			<-fs.release
		}
		time.Sleep(fs.delay)
		etag := fmt.Sprintf(`"g%d"`, fs.generation.Load())
		if r.Header.Get("If-None-Match") != "" {
			fs.conditional.Add(1)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		w.Header().Set("ETag", etag)
		user, _, _ := r.BasicAuth()
		fmt.Fprintf(w, `<feed xmlns="http://www.w3.org/2005/Atom"><id>x</id><title>%s g%d</title><link rel="search" href="/osd.xml"/></feed>`, user, fs.generation.Load())
	}))
	t.Cleanup(fs.Close)
	return fs
}

func newDBCache(t *testing.T, db *bun.DB) *Cache {
	c := NewCache(100, 1<<20)
	c.DB = db
	t.Cleanup(c.Close)
	return c
}

func client(fs *feedServer, cache *Cache, user string) *Client {
	c := New(fs.URL+"/", user, user)
	c.Cache = cache
	return c
}

func title(t *testing.T, c *Client, u string) string {
	t.Helper()
	f, err := c.GetFeed(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	return f.Title
}

func TestCacheEvictsLeastRecentlyUsed(t *testing.T) {
	cache := NewCache(2, 0)
	defer cache.Close()
	put := func(k string) { cache.put(context.Background(), &cacheEntry{key: k, body: []byte(k)}) }
	put("a")
	put("b")
	if cache.lookup(context.Background(), "a") == nil {
		t.Fatal("a missing before eviction")
	}
	put("c")
	if cache.lookup(context.Background(), "b") != nil {
		t.Fatal("least recently used entry was not evicted")
	}
	if cache.lookup(context.Background(), "a") == nil {
		t.Fatal("recently used entry was evicted")
	}
}

func TestCacheSurvivesRestart(t *testing.T) {
	db := dbtest.Open(t)
	fs := newFeedServer(t)
	if got := title(t, client(fs, newDBCache(t, db), "alice"), fs.URL+"/"); got != "alice g0" {
		t.Fatalf("title = %q", got)
	}
	restarted := client(fs, newDBCache(t, db), "alice")
	if got := title(t, restarted, fs.URL+"/"); got != "alice g0" || fs.requests.Load() != 1 {
		t.Fatalf("after restart: title %q, %d requests", got, fs.requests.Load())
	}
}

func TestCacheIsolatesCredentials(t *testing.T) {
	db := dbtest.Open(t)
	fs := newFeedServer(t)
	cache := newDBCache(t, db)
	if got := title(t, client(fs, cache, "alice"), fs.URL+"/"); got != "alice g0" {
		t.Fatalf("alice = %q", got)
	}
	if got := title(t, client(fs, cache, "bob"), fs.URL+"/"); got != "bob g0" {
		t.Fatalf("bob got %q", got)
	}
	// Bob's feed from the database is still Bob's after a restart.
	if got := title(t, client(fs, newDBCache(t, db), "bob"), fs.URL+"/"); got != "bob g0" || fs.requests.Load() != 2 {
		t.Fatalf("bob after restart = %q, %d requests", got, fs.requests.Load())
	}
}

func TestCacheKindsSetLifetimes(t *testing.T) {
	db := dbtest.Open(t)
	fs := newFeedServer(t)
	cache := newDBCache(t, db)
	knownSearch[strings.TrimPrefix(fs.URL, "http://")] = fs.URL + "/search?q={searchTerms}"
	defer delete(knownSearch, strings.TrimPrefix(fs.URL, "http://"))
	c := client(fs, cache, "")
	ctx := context.Background()
	if _, err := c.Root(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Search(ctx, "walden"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetFeed(ctx, fs.URL+"/book/1"); err != nil {
		t.Fatal(err)
	}
	c.SetKind(ctx, fs.URL+"/book/1", KindBook)
	for u, want := range map[string]time.Duration{fs.URL + "/": 15 * time.Minute, fs.URL + "/search?q=walden": time.Hour, fs.URL + "/book/1": 7 * 24 * time.Hour} {
		var row cacheRow
		if err := db.NewSelect().Model(&row).Where("url_key = ?", u).Scan(ctx); err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		if got := time.Duration(row.ExpiresAt-row.FetchedAt) * time.Millisecond; got != want {
			t.Errorf("%s lives %v, want %v", u, got, want)
		}
	}
}

func TestStaleFeedServedWhileOneRevalidationRuns(t *testing.T) {
	fs := newFeedServer(t)
	cache := NewCache(10, 1<<20)
	defer cache.Close()
	now := time.Now()
	cache.now = func() time.Time { return now }
	c := client(fs, cache, "")
	title(t, c, fs.URL+"/")
	fs.generation.Store(1)
	fs.release = make(chan struct{})
	now = now.Add(16 * time.Minute)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			start := time.Now()
			if got := title(t, c, fs.URL+"/"); got != " g0" || time.Since(start) > time.Second {
				t.Errorf("stale read = %q after %v", got, time.Since(start))
			}
		})
	}
	wg.Wait()
	close(fs.release)
	deadline := time.Now().Add(5 * time.Second)
	for title(t, c, fs.URL+"/") != " g1" {
		if time.Now().After(deadline) {
			t.Fatal("background revalidation never landed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := fs.requests.Load(); n != 2 {
		t.Fatalf("requests = %d, want the first fetch and one revalidation", n)
	}
}

func TestNotModifiedKeepsBody(t *testing.T) {
	db := dbtest.Open(t)
	fs := newFeedServer(t)
	cache := newDBCache(t, db)
	now := time.Now().Truncate(time.Millisecond)
	cache.now = func() time.Time { return now }
	c := client(fs, cache, "")
	title(t, c, fs.URL+"/")
	now = now.Add(time.Hour)
	c.Refresh = true
	if got := title(t, c, fs.URL+"/"); got != " g0" || fs.conditional.Load() != 1 {
		t.Fatalf("revalidated title %q, %d conditional requests", got, fs.conditional.Load())
	}
	var row cacheRow
	if err := db.NewSelect().Model(&row).Where("url_key = ?", fs.URL+"/").Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row.FetchedAt != now.UnixMilli() || !strings.Contains(row.Body, " g0") {
		t.Fatalf("row after 304: fetched %d want %d, body %q", row.FetchedAt, now.UnixMilli(), row.Body)
	}
	fs.generation.Store(1)
	if got := title(t, c, fs.URL+"/"); got != " g1" {
		t.Fatalf("refresh after change = %q", got)
	}
}

func TestOfflineClientServesOnlyCachedFeeds(t *testing.T) {
	fs := newFeedServer(t)
	cache := NewCache(10, 1<<20)
	defer cache.Close()
	c := client(fs, cache, "")
	offline := *c
	offline.Offline = true
	if _, err := offline.GetFeed(context.Background(), fs.URL+"/"); err != ErrNotCached || fs.requests.Load() != 0 {
		t.Fatalf("offline miss = %v, %d requests", err, fs.requests.Load())
	}
	title(t, c, fs.URL+"/")
	if got := title(t, &offline, fs.URL+"/"); got != " g0" {
		t.Fatalf("offline hit = %q", got)
	}
}

func TestCacheForgetsScopeAndStaysBounded(t *testing.T) {
	db := dbtest.Open(t)
	fs := newFeedServer(t)
	cache := newDBCache(t, db)
	cache.MaxRows = 3
	now := time.Now()
	cache.now = func() time.Time { now = now.Add(time.Second); return now }
	c := client(fs, cache, "")
	c.Scope = "cat1"
	for i := range 5 {
		title(t, c, fmt.Sprintf("%s/page/%d", fs.URL, i))
	}
	var keys []string
	if err := db.NewSelect().Model((*cacheRow)(nil)).Column("url_key").Order("url_key").Scan(context.Background(), &keys); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 3 || keys[0] != fs.URL+"/page/2" {
		t.Fatalf("kept rows = %v, want the 3 newest", keys)
	}
	if err := cache.Forget(context.Background(), "cat1"); err != nil {
		t.Fatal(err)
	}
	if n, _ := db.NewSelect().Model((*cacheRow)(nil)).Count(context.Background()); n != 0 || cache.lookup(context.Background(), fs.URL+"/page/4") != nil {
		t.Fatalf("forgotten scope left %d rows", n)
	}
}

func TestClientCachesFeedsPerCredentials(t *testing.T) {
	fs := serveFixtures(t, "user", "pass")
	client := New(fs.URL+"/", "user", "pass")
	client.HTTP = fs.Client()
	client.Cache = NewCache(10, 1<<20)
	defer client.Cache.Close()
	if _, err := client.Root(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Root(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(fs.requests) != 1 {
		t.Fatalf("requests = %v, want one cached fetch", fs.requests)
	}
	other := New(fs.URL+"/", "other", "secret")
	if client.cacheKey(fs.URL+"/") == other.cacheKey(fs.URL+"/") {
		t.Fatal("different credentials share a cache key")
	}
}
