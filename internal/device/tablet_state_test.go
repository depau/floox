package device

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestTabletStateAndAPKQuery(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	nativeToken := signinTest(t, s, profile, "synthetic-mac")
	endpoints := []struct {
		name, method, path, contentType, body, want string
	}{
		{"action state", "POST", "/api/1/devices/action/state", "application/x-www-form-urlencoded", "mac=synthetic-mac&action=lock", `{"result_code":0,"data":{}}`},
		{"lock state", "PUT", "/api/1/devices/lock/state", "application/x-www-form-urlencoded", "mac=synthetic-mac&lock=1", `{"result_code":0,"data":{}}`},
		{"APK batch query", "POST", "/api/1/apks/batchQuery", "application/json", `{"deviceMAC":"synthetic-mac","model":"NoteAir2P","lang":"en","pkgs":["com.onyx.android.ksync"],"sourceTypes":[3]}`, `{"count":0,"list":[]}`},
	}
	credentials := []struct {
		name, authorization, mac string
		status                   int
	}{
		{"bearer", "Bearer " + nativeToken, "", http.StatusOK},
		{"raw token", nativeToken, "", http.StatusOK},
		{"firmware Mac header", "", "SYNTHETIC-MAC", http.StatusOK},
		{"missing credentials", "", "", http.StatusUnauthorized},
		{"unknown Mac", "", "unknown", http.StatusUnauthorized},
		{"invalid token cannot fall back to Mac", "Bearer invalid", "synthetic-mac", http.StatusUnauthorized},
	}
	for _, endpoint := range endpoints {
		t.Run(endpoint.name, func(t *testing.T) {
			for _, credential := range credentials {
				t.Run(credential.name, func(t *testing.T) {
					response := request(t, s, endpoint.method, endpoint.path, []byte(endpoint.body), map[string]string{
						"Content-Type": endpoint.contentType, "Authorization": credential.authorization, "Mac": credential.mac,
					})
					if response.Code != credential.status {
						t.Fatalf("HTTP %d, want %d: %s", response.Code, credential.status, response.Body.String())
					}
					if credential.status != http.StatusOK {
						return
					}
					var got, want any
					if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal([]byte(endpoint.want), &want); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("body %s, want %s", response.Body.String(), endpoint.want)
					}
				})
			}
		})
	}
	// State acknowledgments do not require a particular firmware payload.
	for _, endpoint := range endpoints[:2] {
		response := request(t, s, endpoint.method, endpoint.path, []byte("mac=%invalid&lock=future-state"), map[string]string{
			"Content-Type": endpoint.contentType, "Mac": "synthetic-mac",
		})
		if response.Code != http.StatusOK {
			t.Fatalf("%s rejects ignored state: HTTP %d", endpoint.name, response.Code)
		}
	}
	if _, err := s.DB.NewUpdate().Model((*Device)(nil)).
		Set("bearer_expires = ?", time.Now().Add(-time.Hour).UnixMilli()).
		Where("id = ?", profile["deviceId"]).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range endpoints {
		response := request(t, s, endpoint.method, endpoint.path, []byte(endpoint.body), map[string]string{"Authorization": "Bearer " + nativeToken})
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s accepts expired token: HTTP %d", endpoint.name, response.Code)
		}
	}
	if _, err := s.DB.NewDelete().Model((*Device)(nil)).Where("id = ?", profile["deviceId"]).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range endpoints {
		response := request(t, s, endpoint.method, endpoint.path, []byte(endpoint.body), map[string]string{"Mac": "synthetic-mac"})
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s accepts removed tablet: HTTP %d", endpoint.name, response.Code)
		}
	}
}
