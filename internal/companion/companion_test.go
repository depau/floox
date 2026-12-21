package companion

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/web"
)

func withVars(t *testing.T, channel, version, repo string) {
	t.Helper()
	oldC, oldV, oldR := Channel, Version, Repo
	Channel, Version, Repo = channel, version, repo
	t.Cleanup(func() { Channel, Version, Repo = oldC, oldV, oldR })
}

func setup(t *testing.T, upstream http.Handler) (http.Handler, *Service, *http.Cookie) {
	t.Helper()
	withVars(t, "release", "", "depau/floox")
	github := httptest.NewServer(upstream)
	t.Cleanup(github.Close)
	db := dbtest.Open(t)
	srv := &web.Server{DB: db, Config: config.Config{PublicURL: "https://floox.test"}, Mux: http.NewServeMux()}
	s := Register(srv)
	s.base, s.client = github.URL, github.Client()
	user, err := auth.AddUser(context.Background(), db, "alice@floox.test", "Alice", false)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err = srv.CreateSession(context.Background(), rec, user); err != nil {
		t.Fatal(err)
	}
	return srv.Sessions(srv.Mux), s, rec.Result().Cookies()[0]
}

func get(h http.Handler, target string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestDownloadRedirects(t *testing.T) {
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
			srv := &web.Server{Mux: http.NewServeMux()}
			Register(srv)
			w := get(srv.Mux, "/companion.apk", nil)
			if w.Code != http.StatusFound || w.Header().Get("Location") != want {
				t.Fatalf("redirect: status %d, Location %q; want 302, %q", w.Code, w.Header().Get("Location"), want)
			}
		})
	}
}

func TestProxy(t *testing.T) {
	const apk = "PK\x03\x04 fake apk bytes"
	var hits atomic.Int32
	h, _, cookie := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/depau/floox/releases/latest/download/floox-companion.apk":
			hits.Add(1)
			http.Redirect(w, r, "/asset.apk", http.StatusFound)
		case "/asset.apk":
			fmt.Fprint(w, apk)
		default:
			http.NotFound(w, r)
		}
	}))
	for range 2 {
		w := get(h, "/companion/app.apk", cookie)
		if w.Code != http.StatusOK || w.Body.String() != apk {
			t.Fatalf("status %d, body %q; want 200, %q", w.Code, w.Body.String(), apk)
		}
		if got := w.Header().Get("Content-Type"); got != apkType {
			t.Errorf("Content-Type = %q, want %q", got, apkType)
		}
		if got := w.Header().Get("Content-Length"); got != fmt.Sprint(len(apk)) {
			t.Errorf("Content-Length = %q, want %d", got, len(apk))
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
	}
	if hits.Load() != 1 {
		t.Errorf("upstream hits = %d, want 1", hits.Load())
	}
}

func TestProxyAuthRequired(t *testing.T) {
	var hits atomic.Int32
	h, _, cookie := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	for _, cookie := range []*http.Cookie{nil, {Name: cookie.Name, Value: "invalid"}} {
		w := get(h, "/companion/app.apk", cookie)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login?next=%2Fcompanion%2Fapp.apk" {
			t.Fatalf("status %d, Location %q; want login redirect", w.Code, w.Header().Get("Location"))
		}
	}
	if hits.Load() != 0 {
		t.Errorf("unauthenticated upstream hits = %d, want 0", hits.Load())
	}
}

func TestProxyFailures(t *testing.T) {
	for _, name := range []string{"upstream error", "oversized header", "oversized stream", "timeout"} {
		t.Run(name, func(t *testing.T) {
			h, s, cookie := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch name {
				case "upstream error":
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
			s.maxSize = 8
			s.timeout = 100 * time.Millisecond
			w := get(h, "/companion/app.apk", cookie)
			if w.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502", w.Code)
			}
		})
	}
}

func TestCacheExpiryAndURLKey(t *testing.T) {
	var hits atomic.Int32
	h, s, cookie := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, r.URL.Path)
	}))
	check := func(path string) {
		t.Helper()
		w := get(h, "/companion/app.apk", cookie)
		if w.Code != http.StatusOK || w.Body.String() != path {
			t.Fatalf("status %d, body %q; want 200, %q", w.Code, w.Body.String(), path)
		}
	}
	check("/depau/floox/releases/latest/download/floox-companion.apk")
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

func TestProxySingleFlight(t *testing.T) {
	withVars(t, "release", "", "depau/floox")
	const n = 8
	started, release := make(chan struct{}), make(chan struct{})
	var once, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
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
	// Closing the gate releases every upstream handler, including any
	// erroneous duplicate fetch, so a failed assertion cannot deadlock.
	unblock()
	for range n {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if hits.Load() != 1 {
		t.Errorf("upstream hits = %d, want 1", hits.Load())
	}
}
