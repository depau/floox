// Derived from Aragonite Alexandria Server internal/boox/{session,channels}.go, Apache-2.0.
package device

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

const (
	sessionIdleTTL = 180 * 24 * time.Hour
	ossGrantTTL    = time.Hour
)

// session issues the SyncGatewaySession capability the tablet presents to
// /boox-neocloud/_blipsync.
func (s *Service) session(ctx context.Context, d Device) (any, error) {
	front := "PSG" + token()
	if _, err := s.DB.NewInsert().Model(&Grant{
		ID: front, DeviceID: d.ID, Kind: "session",
		ExpiresAt: time.Now().Add(sessionIdleTTL).UnixMilli(),
	}).Exec(ctx); err != nil {
		return nil, err
	}
	return map[string]string{"cookie_name": "SyncGatewaySession", "session_id": front}, nil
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

// updateChannels records an advisory channel subscription: only channels
// inside this user's namespace are retained.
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
	return out, nil
}

func marshalChannels(channels []string) string {
	if channels == nil {
		return "[]"
	}
	raw, _ := json.Marshal(channels)
	return string(raw)
}
