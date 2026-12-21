// Derived from Aragonite Alexandria Server internal/boox/proxy.go, Apache-2.0.
package device

import (
	"context"
	"net/http"
	"time"
)

// blipsync authenticates tablet replication by its SyncGatewaySession handle
// and hands the WebSocket to the replicator as the device's user.
func (s *Service) blipsync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != "/boox-neocloud/_blipsync" {
		http.NotFound(w, r)
		return
	}
	cookie, err := r.Cookie("SyncGatewaySession")
	if err != nil {
		s.logger().Debug("blipsync without session cookie", "cookies", len(r.Cookies()), "authorization", r.Header.Get("Authorization") != "")
		s.failure(w, "blipsync", ErrAuth)
		return
	}
	var userID, deviceID string
	err = s.DB.NewSelect().TableExpr("device_grants AS g").Join("JOIN devices AS d ON d.id = g.device_id").
		ColumnExpr("d.user_id, d.id").Where("g.id = ? AND g.kind = ? AND g.expires_at > ?", cookie.Value, "session", nowMillis()).
		Limit(1).Scan(r.Context(), &userID, &deviceID)
	if err != nil {
		s.logger().Debug("blipsync with unknown or expired session", "error", err)
		s.failure(w, "blipsync", ErrAuth)
		return
	}
	if err = s.touch(r.Context(), deviceID); err != nil {
		s.failure(w, "blipsync", err)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go s.watchSession(ctx, cookie.Value, deviceID, cancel)
	s.Replicator(w, r.WithContext(ctx), userID)
}

// checkFrontSession validates the session handle against the DB.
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

// watchSession ends replication when the session handle is revoked, and
// refreshes its idle TTL and the tablet's last sync about hourly while
// replication continues.
func (s *Service) watchSession(ctx context.Context, front, deviceID string, cancel context.CancelFunc) {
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
				if err := s.touch(ctx, deviceID); err != nil {
					return
				}
			}
			if err := s.checkFrontSession(ctx, front); err != nil {
				return
			}
		}
	}
}
