// Derived from Aragonite Alexandria Server internal/boox/proxy.go, Apache-2.0.
package device

import (
	"context"
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

// proxy terminates tablet WebSocket replication at Floox and forwards it to
// Sync Gateway under the device's backend session cookie, which Floox rotates.
func (s *Service) proxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || (r.URL.Path != "/boox-neocloud/_blipsync" && r.URL.Path != "/boox-neocloud") {
		http.NotFound(w, r)
		return
	}
	if s.Replicator == nil && (s.Gateway == nil || s.GatewayPublicURL == "") {
		s.failure(w, "proxy", errors.New("sync gateway not configured"))
		return
	}
	cookie, err := r.Cookie("SyncGatewaySession")
	if err != nil {
		s.failure(w, "proxy", ErrAuth)
		return
	}
	if err = s.checkFrontSession(r.Context(), cookie.Value); err != nil {
		s.failure(w, "proxy", ErrAuth)
		return
	}
	if s.Replicator != nil {
		if r.URL.Path != "/boox-neocloud/_blipsync" {
			http.NotFound(w, r)
			return
		}
		var userID string
		err = s.DB.NewSelect().TableExpr("device_grants AS g").Join("JOIN devices AS d ON d.id = g.device_id").
			ColumnExpr("d.user_id").Where("g.id = ?", cookie.Value).Limit(1).Scan(r.Context(), &userID)
		if err != nil {
			s.failure(w, "proxy", ErrAuth)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go s.watchSession(ctx, cookie.Value, cancel)
		s.Replicator(w, r.WithContext(ctx), userID)
		return
	}
	backend, err := s.sessionBackend(r.Context(), cookie.Value, "")
	if err != nil {
		s.failure(w, "proxy", err)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go s.watchSession(ctx, cookie.Value, cancel)
	target, _ := url.Parse(strings.TrimRight(s.GatewayPublicURL, "/"))
	proxy := httputil.NewSingleHostReverseProxy(target)
	original := proxy.Director
	proxy.Director = func(req *http.Request) {
		original(req)
		req.URL.Path = "/" + s.Gateway.Database + strings.TrimPrefix(r.URL.Path, "/boox-neocloud")
		if r.URL.Path == "/boox-neocloud" {
			req.URL.Path += "/"
		}
		req.URL.RawPath = ""
		req.Host = target.Host
		req.Header.Del("Authorization")
		req.Header.Set("Cookie", "SyncGatewaySession="+backend)
		for _, h := range []string{"X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded"} {
			req.Header.Del(h)
		}
	}
	// The Gateway may send its own sliding-expiry cookie; never expose that
	// backend credential or replace the stable client-facing handle.
	proxy.ModifyResponse = func(response *http.Response) error {
		response.Header.Del("Set-Cookie")
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		http.Error(w, "native replication unavailable", 503)
	}
	proxy.ServeHTTP(w, r.WithContext(ctx))
}

// checkFrontSession validates the frontend session handle against the DB.
func (s *Service) checkFrontSession(ctx context.Context, front string) error {
	ok, err := s.DB.NewSelect().Model((*Grant)(nil)).Where("id = ? AND kind = ? AND expires_at > ?", front, "session", nowMillis()).Exists(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return ErrAuth
	}
	return nil
}

// watchSession stops the proxy when the frontend handle is revoked, and
// refreshes its idle TTL about hourly while replication continues.
func (s *Service) watchSession(ctx context.Context, front string, cancel context.CancelFunc) {
	defer cancel()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ticks++
			if ticks%60 == 0 {
				if err := s.keepSessionActive(ctx, front); err != nil {
					return
				}
			}
			if err := s.checkFrontSession(ctx, front); err != nil {
				return
			}
		}
	}
}
