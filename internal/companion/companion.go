// Package companion proxies the companion Android app's GitHub release asset
// for tablet browsers and WebADB.
package companion

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/depau/floox/internal/web"
	"golang.org/x/sync/singleflight"
)

// Build-time configuration, injected via ldflags in package
// github.com/depau/floox/internal/companion.
var (
	// Channel is the release channel the running build tracks:
	// "release" (default) or "nightly".
	Channel = "release"
	// Version is the companion app version this build ships; empty means
	// unknown. On tagged release builds it selects the release asset.
	Version = ""
	// Code is the versionCode of the last change to the companion app this
	// build knows; empty means unknown. Tablets with an older app are offered
	// an update.
	Code = ""
	// Repo is the GitHub repository holding the release assets.
	Repo = "depau/floox"
)

// AssetName is the fixed release-asset file name of the companion app.
const AssetName = "floox-companion.apk"

const (
	githubBase = "https://github.com"
	apkType    = "application/vnd.android.package-archive"
)

// DownloadURL resolves the GitHub release-asset URL for the configured
// channel and version.
func DownloadURL() string {
	return resolve(githubBase, Repo, Channel, Version)
}

// KnownVersion reports the companion app version this build ships, or ""
// when unknown.
func KnownVersion() string { return Version }

// NeededCode is the versionCode a tablet's app needs, 0 when unknown.
func NeededCode() int {
	n, _ := strconv.Atoi(Code)
	return n
}

func resolve(base, repo, channel, version string) string {
	if channel == "nightly" {
		return fmt.Sprintf("%s/%s/releases/download/nightly/%s", base, repo, AssetName)
	}
	if version != "" {
		return fmt.Sprintf("%s/%s/releases/download/v%s/%s", base, repo, version, AssetName)
	}
	return fmt.Sprintf("%s/%s/releases/latest/download/%s", base, repo, AssetName)
}

type cached struct {
	url  string
	data []byte
	at   time.Time
}

// Service downloads and caches the companion APK.
type Service struct {
	base    string
	client  *http.Client
	timeout time.Duration
	ttl     time.Duration
	maxSize int64

	mu           sync.Mutex
	cache        cached
	missingURL   string
	missingUntil time.Time
	group        singleflight.Group
}

// New returns a service fetching from github.com.
func New() *Service {
	return &Service{
		base:    githubBase,
		client:  &http.Client{},
		timeout: time.Minute,
		ttl:     10 * time.Minute,
		maxSize: 32 << 20,
	}
}

// Register wires the public APK proxy used by tablet browsers and WebADB.
func Register(srv *web.Server) *Service {
	s := New()
	srv.Register(web.RailItem{},
		web.Route{Pattern: "GET /companion.apk", Handler: http.HandlerFunc(s.serve)},
	)
	return s
}

// serve streams the APK bytes through the server.
func (s *Service) serve(w http.ResponseWriter, r *http.Request) {
	data, err := s.apk()
	if err != nil {
		http.Error(w, "Could not download the companion app.", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", apkType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Content-Disposition", `attachment; filename="`+AssetName+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(data)
}

func (s *Service) url() string {
	return resolve(s.base, Repo, Channel, Version)
}

func (s *Service) cached(u string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cache.data, s.cache.url == u && time.Since(s.cache.at) < s.ttl
}

func (s *Service) fetch(ctx context.Context, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	return s.client.Do(req)
}

// apk returns cached APK bytes or shares an upstream fetch. A missing release
// falls back to latest; that decision is cached even if the fallback fails.
func (s *Service) apk() ([]byte, error) {
	u := s.url()
	latest := resolve(s.base, Repo, "release", "")
	if data, ok := s.cached(u); ok {
		return data, nil
	}

	// The fetch runs on its own context so one caller disconnecting does
	// not abort the shared download.
	v, err, _ := s.group.Do(u, func() (any, error) {
		// Another flight can populate the cache between the first lookup
		// and this call joining the group.
		if data, ok := s.cached(u); ok {
			return data, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
		defer cancel()
		target := u
		s.mu.Lock()
		if s.missingURL == u && time.Now().Before(s.missingUntil) {
			target = latest
		}
		s.mu.Unlock()
		resp, err := s.fetch(ctx, target)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusNotFound && target != latest {
			resp.Body.Close()
			s.mu.Lock()
			s.missingURL, s.missingUntil = u, time.Now().Add(s.ttl)
			s.mu.Unlock()
			resp, err = s.fetch(ctx, latest)
			if err != nil {
				return nil, err
			}
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("companion: upstream status %d", resp.StatusCode)
		}
		if resp.ContentLength > s.maxSize {
			return nil, fmt.Errorf("companion: asset larger than %d bytes", s.maxSize)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, s.maxSize+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > s.maxSize {
			return nil, fmt.Errorf("companion: asset larger than %d bytes", s.maxSize)
		}
		s.mu.Lock()
		s.cache = cached{url: u, data: data, at: time.Now()}
		s.mu.Unlock()
		return data, nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]byte), nil
}
