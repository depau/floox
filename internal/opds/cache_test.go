package opds

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestCacheExpiresAndEvicts(t *testing.T) {
	now := time.Unix(0, 0)
	cache := NewCache(time.Minute, 2, 0)
	cache.now = func() time.Time { return now }
	cache.Put("a", []byte("1"), http.Header{})
	cache.Put("b", []byte("2"), http.Header{})
	if _, _, ok := cache.Get("a"); !ok {
		t.Fatal("a missing before eviction")
	}
	cache.Put("c", []byte("3"), http.Header{})
	if _, _, ok := cache.Get("b"); ok {
		t.Fatal("least recently used entry was not evicted")
	}
	if _, _, ok := cache.Get("a"); !ok {
		t.Fatal("recently used entry was evicted")
	}
	now = now.Add(2 * time.Minute)
	if _, _, ok := cache.Get("a"); ok {
		t.Fatal("expired entry was served")
	}
}

func TestClientCachesFeedsPerCredentials(t *testing.T) {
	fs := serveFixtures(t, "user", "pass")
	client := New(fs.URL+"/", "user", "pass")
	client.HTTP = fs.Client()
	client.Cache = NewCache(time.Minute, 10, 1<<20)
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
