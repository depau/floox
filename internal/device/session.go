// Derived from Aragonite Alexandria Server internal/boox/{session,channels}.go, Apache-2.0.
package device

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/depau/floox/internal/gateway"
)

const (
	sessionIdleTTL    = 180 * 24 * time.Hour
	backendSessionTTL = 24 * time.Hour
	ossGrantTTL       = time.Hour
)

// principal is the Sync Gateway user name for one device; facade principals
// and BOOX owner UIDs differ, so the principal is never a channel.
func principal(deviceID string) string { return "ps_" + strings.ReplaceAll(deviceID, "-", "") }

// session issues the frontend SyncGatewaySession capability and binds it to a
// Gateway cookie with its own lifetime, which the proxy rotates on demand.
func (s *Service) session(ctx context.Context, d Device, uid string) (any, error) {
	if s.Replicator != nil {
		front := "PSG" + token()
		if _, err := s.DB.NewInsert().Model(&Grant{
			ID: front, DeviceID: d.ID, Kind: "session",
			ExpiresAt: time.Now().Add(sessionIdleTTL).UnixMilli(),
		}).Exec(ctx); err != nil {
			return nil, err
		}
		return map[string]string{"cookie_name": "SyncGatewaySession", "session_id": front}, nil
	}
	c, err := s.gatewayConfig()
	if err != nil {
		return nil, err
	}
	channels, err := s.applyChannels(ctx, c, d, uid)
	if err != nil {
		return nil, err
	}
	_ = channels
	backend, err := gateway.CreateSession(ctx, c, principal(d.ID), backendSessionTTL)
	if err != nil {
		return nil, err
	}
	front := "PSG" + token()
	_, err = s.DB.NewInsert().Model(&Grant{
		ID: front, DeviceID: d.ID, Kind: "session",
		BackendSessionID: backend,
		BackendExpiresAt: time.Now().Add(backendSessionTTL).UnixMilli(),
		ExpiresAt:        time.Now().Add(sessionIdleTTL).UnixMilli(),
	}).Exec(ctx)
	if err != nil {
		_ = gateway.DeleteSession(ctx, c, backend)
		return nil, err
	}
	return map[string]string{"cookie_name": "SyncGatewaySession", "session_id": front}, nil
}

// sessionBackend returns the current Gateway cookie for a frontend handle,
// repairing it when it expired or another caller just replaced it.
func (s *Service) sessionBackend(ctx context.Context, front, expectedBackend string) (string, error) {
	c, err := s.gatewayConfig()
	if err != nil {
		return "", err
	}
	grant := new(Grant)
	err = s.DB.NewSelect().Model(grant).Where("id = ? AND kind = ? AND expires_at > ?", front, "session", nowMillis()).Limit(1).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrAuth
	}
	if err != nil {
		return "", err
	}
	if grant.BackendSessionID != "" && grant.BackendExpiresAt > time.Now().Add(5*time.Minute).UnixMilli() &&
		(expectedBackend == "" || expectedBackend != grant.BackendSessionID) {
		return grant.BackendSessionID, nil
	}
	backend, err := gateway.CreateSession(ctx, c, principal(grant.DeviceID), backendSessionTTL)
	if err != nil {
		return "", err
	}
	if _, err = s.DB.NewUpdate().Model((*Grant)(nil)).
		Set("backend_session_id = ?", backend).
		Set("backend_expires_at = ?", time.Now().Add(backendSessionTTL).UnixMilli()).
		Set("expires_at = ?", time.Now().Add(sessionIdleTTL).UnixMilli()).
		Where("id = ?", front).Exec(ctx); err != nil {
		return "", err
	}
	return backend, nil
}

// keepSessionActive renews the idle TTL of a live replication session about hourly.
func (s *Service) keepSessionActive(ctx context.Context, front string) error {
	_, err := s.DB.NewUpdate().Model((*Grant)(nil)).
		Set("expires_at = ?", time.Now().Add(sessionIdleTTL).UnixMilli()).
		Where("id = ? AND kind = ? AND expires_at > ?", front, "session", nowMillis()).
		Exec(ctx)
	return err
}

// sts issues short-lived OSS signing credentials for one device.
func (s *Service) sts(ctx context.Context, d Device) (any, error) {
	id := "PS" + token()
	secret, security := token(), token()
	_, err := s.DB.NewInsert().Model(&Grant{
		ID: id, DeviceID: d.ID, Kind: "oss", Secret: secret, SecurityToken: security,
		ExpiresAt: time.Now().Add(ossGrantTTL).UnixMilli(),
	}).Exec(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"AccessKeyId": id, "AccessKeySecret": secret, "SecurityToken": security,
		"Expiration": time.Now().Add(ossGrantTTL).UTC().Format("2006-01-02T15:04:05Z"),
	}, nil
}

// updateChannels applies an advisory channel subscription: only channels
// inside this user's namespace are retained, and the Gateway grant is replaced.
func (s *Service) updateChannels(ctx context.Context, d Device, uid, action string, requested []string) ([]string, error) {
	var previous []string
	if err := json.Unmarshal([]byte(d.RequestedChannels), &previous); err != nil && d.RequestedChannels != "" {
		previous = nil
	}
	set := map[string]bool{}
	if action != "set" {
		for _, channel := range previous {
			set[channel] = true
		}
	}
	for _, channel := range requested {
		if !strings.HasPrefix(channel, uid+"-") {
			continue
		}
		if action == "remove" {
			delete(set, channel)
		} else {
			set[channel] = true
		}
	}
	out := make([]string, 0, len(set))
	for channel := range set {
		out = append(out, channel)
	}
	sort.Strings(out)
	if _, err := s.DB.NewUpdate().Model((*Device)(nil)).
		Set("requested_channels = ?", marshalChannels(out)).
		Where("id = ?", d.ID).Exec(ctx); err != nil {
		return nil, err
	}
	if s.Replicator != nil {
		return out, nil
	}
	c, err := s.gatewayConfig()
	if err != nil {
		return nil, err
	}
	d.RequestedChannels = marshalChannels(out)
	if _, err = s.applyChannels(ctx, c, d, uid); err != nil {
		return nil, err
	}
	return out, nil
}

func marshalChannels(channels []string) string {
	if channels == nil {
		return "[]"
	}
	raw, _ := json.Marshal(channels)
	return string(raw)
}

// applyChannels replaces the Gateway principal's channel grant: the user's
// owner channel plus the requested per-database channels.
func (s *Service) applyChannels(ctx context.Context, c gateway.Config, d Device, uid string) ([]string, error) {
	var requested []string
	_ = json.Unmarshal([]byte(d.RequestedChannels), &requested)
	channels := []string{uid}
	for _, channel := range requested {
		if len(channel) <= 256 && strings.HasPrefix(channel, uid+"-") {
			channels = append(channels, channel)
		}
	}
	if err := gateway.EnsureUser(ctx, c, principal(d.ID), channels, "", false); err != nil {
		return nil, err
	}
	return channels, nil
}

// DeleteUserDevices removes a user's devices and their Gateway principals.
func (s *Service) DeleteUserDevices(ctx context.Context, userID string) error {
	devices := []Device{}
	if err := s.DB.NewSelect().Model(&devices).Where("user_id = ?", userID).Scan(ctx); err != nil {
		return err
	}
	if s.Gateway != nil {
		for _, d := range devices {
			_ = gateway.DeleteUser(ctx, *s.Gateway, principal(d.ID))
		}
	}
	_, err := s.DB.NewDelete().Model((*Device)(nil)).Where("user_id = ?", userID).Exec(ctx)
	return err
}
