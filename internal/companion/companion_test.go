package companion

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/depau/floox/internal/web"
)

const latestPath = "/depau/floox/releases/latest/download/floox-companion.apk"

func withVars(t *testing.T, channel, version, repo string) {
	t.Helper()
	oldC, oldV, oldR := Channel, Version, Repo
	Channel, Version, Repo = channel, version, repo
	t.Cleanup(func() { Channel, Version, Repo = oldC, oldV, oldR })
}

func setup(t *testing.T, upstream http.Handler) (http.Handler, *Service) {
	t.Helper()
	withVars(t, "release", "", "depau/floox")
	github := httptest.NewServer(upstream)
	t.Cleanup(github.Close)
	srv := &web.Server{Mux: http.NewServeMux()}
	s := Register(srv)
	s.base, s.client = github.URL, github.Client()
	return srv.Sessions(srv.Mux), s
}

func get(h http.Handler, target string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestDownloadURL(t *testing.T) {
	for _, c := range []struct{ channel, version, path string }{
		{"nightly", "", "/releases/download/nightly/floox-companion.apk"},
		{"nightly", "1.2.3", "/releases/download/nightly/floox-companion.apk"},
		{"release", "1.2.3", "/releases/download/v1.2.3/floox-companion.apk"},
		{"release", "", "/releases/latest/download/floox-companion.apk"},
	} {
		t.Run(c.channel+"/"+c.version, func(t *testing.T) {
			withVars(t, c.channel, c.version, "example/custom")
			want := "https://github.com/example/custom" + c.path
			if got := DownloadURL(); got != want {
				t.Fatalf("DownloadURL() = %q, want %q", got, want)
			}
			if got := KnownVersion(); got != c.version {
				t.Errorf("KnownVersion() = %q, want %q", got, c.version)
			}
		})
	}
}

func TestPublicProxy(t *testing.T) {
	const apk = "PK\x03\x04 fake apk bytes"
	var hits atomic.Int32
	h, _ := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case latestPath:
			hits.Add(1)
			http.Redirect(w, r, "/asset.apk", http.StatusFound)
		case "/asset.apk":
			fmt.Fprint(w, apk)
		default:
			http.NotFound(w, r)
		}
	}))
	for range 2 {
		// Tablet browsers need neither a web session nor a GitHub redirect.
		w := get(h, "/companion.apk")
		if w.Code != http.StatusOK || w.Body.String() != apk {
			t.Fatalf("status %d, body %q; want 200, %q", w.Code, w.Body.String(), apk)
		}
		for header, want := range map[string]string{
			"Content-Type":        apkType,
			"Content-Length":      fmt.Sprint(len(apk)),
			"Content-Disposition": `attachment; filename="floox-companion.apk"`,
			"Cache-Control":       "no-store",
			"Location":            "",
		} {
			if got := w.Header().Get(header); got != want {
				t.Errorf("%s = %q, want %q", header, got, want)
			}
		}
	}
	if hits.Load() != 1 {
		t.Errorf("upstream hits = %d, want 1", hits.Load())
	}
}

func TestOldRouteGone(t *testing.T) {
	var hits atomic.Int32
	h, _ := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	if w := get(h, "/companion/app.apk"); w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
	if hits.Load() != 0 {
		t.Errorf("obsolete route fetched upstream %d times", hits.Load())
	}
}

func TestProxyFailures(t *testing.T) {
	for _, name := range []string{"upstream error", "latest missing", "oversized header", "oversized stream", "timeout"} {
		t.Run(name, func(t *testing.T) {
			var hits atomic.Int32
			h, s := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				switch name {
				case "upstream error":
					w.WriteHeader(http.StatusInternalServerError)
				case "latest missing":
					w.WriteHeader(http.StatusNotFound)
				case "oversized header":
					w.Header().Set("Content-Length", "9")
					fmt.Fprint(w, "123456789")
				case "oversized stream":
					w.(http.Flusher).Flush()
					fmt.Fprint(w, "123456789")
				case "timeout":
					<-r.Context().Done()
				}
			}))
			if name == "upstream error" {
				Version = "1.2.3" // Only 404 may trigger the latest fallback.
			}
			s.maxSize = 8
			s.timeout = 100 * time.Millisecond
			if w := get(h, "/companion.apk"); w.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502", w.Code)
			}
			if hits.Load() != 1 {
				t.Errorf("upstream hits = %d, want 1", hits.Load())
			}
		})
	}
}

func TestFallbackAndDecisionExpiry(t *testing.T) {
	for _, channel := range []string{"release", "nightly"} {
		t.Run(channel, func(t *testing.T) {
			var primary, latest atomic.Int32
			h, s := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == latestPath {
					latest.Add(1)
					fmt.Fprint(w, "latest apk")
				} else {
					primary.Add(1)
					http.NotFound(w, r)
				}
			}))
			Channel, Version = channel, "1.2.3"
			check := func() {
				t.Helper()
				w := get(h, "/companion.apk")
				if w.Code != http.StatusOK || w.Body.String() != "latest apk" {
					t.Fatalf("status %d, body %q; want 200, latest apk", w.Code, w.Body.String())
				}
			}
			check()
			check()
			if primary.Load() != 1 || latest.Load() != 1 {
				t.Fatalf("cached fallback hits: primary=%d latest=%d; want 1 each", primary.Load(), latest.Load())
			}
			// An expired byte cache still remembers the fallback decision.
			s.mu.Lock()
			s.cache.at = time.Now().Add(-s.ttl)
			s.mu.Unlock()
			check()
			if primary.Load() != 1 || latest.Load() != 2 {
				t.Fatalf("cached decision hits: primary=%d latest=%d; want 1, 2", primary.Load(), latest.Load())
			}
			// Once both expire, try the preferred release again.
			s.mu.Lock()
			s.cache.at, s.missingUntil = time.Now().Add(-s.ttl), time.Now().Add(-time.Second)
			s.mu.Unlock()
			check()
			if primary.Load() != 2 || latest.Load() != 3 {
				t.Errorf("expired decision hits: primary=%d latest=%d; want 2, 3", primary.Load(), latest.Load())
			}
		})
	}
}

func TestFallbackFailureRecovery(t *testing.T) {
	var primary, latest atomic.Int32
	h, _ := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != latestPath {
			primary.Add(1)
			http.NotFound(w, r)
		} else if latest.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			fmt.Fprint(w, "recovered apk")
		}
	}))
	Version = "unpublished"
	if w := get(h, "/companion.apk"); w.Code != http.StatusBadGateway {
		t.Fatalf("first status = %d, want 502", w.Code)
	}
	w := get(h, "/companion.apk")
	if w.Code != http.StatusOK || w.Body.String() != "recovered apk" {
		t.Fatalf("retry status %d, body %q", w.Code, w.Body.String())
	}
	if primary.Load() != 1 || latest.Load() != 2 {
		t.Errorf("hits: primary=%d latest=%d; want 1, 2", primary.Load(), latest.Load())
	}
}

func TestCacheExpiryAndURLKey(t *testing.T) {
	var hits atomic.Int32
	h, s := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, r.URL.Path)
	}))
	check := func(path string) {
		t.Helper()
		w := get(h, "/companion.apk")
		if w.Code != http.StatusOK || w.Body.String() != path {
			t.Fatalf("status %d, body %q; want 200, %q", w.Code, w.Body.String(), path)
		}
	}
	check(latestPath)
	Version = "1.2.3"
	check("/depau/floox/releases/download/v1.2.3/floox-companion.apk")
	s.mu.Lock()
	s.cache.at = time.Now().Add(-s.ttl)
	s.mu.Unlock()
	check("/depau/floox/releases/download/v1.2.3/floox-companion.apk")
	if hits.Load() != 3 {
		t.Errorf("upstream hits = %d, want 3", hits.Load())
	}
}

func TestFallbackSingleFlight(t *testing.T) {
	withVars(t, "release", "unpublished", "depau/floox")
	const n = 8
	started, release := make(chan struct{}), make(chan struct{})
	var once, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != latestPath {
			http.NotFound(w, r)
			return
		}
		once.Do(func() { close(started) })
		select {
		case <-release:
			fmt.Fprint(w, "shared apk")
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(unblock)
	s := New()
	s.base, s.client = upstream.URL, upstream.Client()
	results := make(chan error, n)
	for range n {
		go func() {
			data, err := s.apk()
			if err == nil && string(data) != "shared apk" {
				err = fmt.Errorf("body = %q", data)
			}
			results <- err
		}()
	}
	<-started
	unblock()
	for range n {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if hits.Load() != 2 {
		t.Errorf("upstream hits = %d, want one primary and one fallback", hits.Load())
	}
}
