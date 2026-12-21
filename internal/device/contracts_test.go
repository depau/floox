package device

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/depau/floox/internal/auth"
	"github.com/google/uuid"
)

func TestUploadSubscribersReadStoredObjects(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	uid := profile["nativeUid"].(string)
	credentials := getSTS(t, s, profile)
	var received [2][]string
	for i := range received {
		s.OnUpload(func(ctx context.Context, owner, key string) {
			if owner != userID {
				t.Fatalf("upload delivered to wrong owner %q", owner)
			}
			row := new(objectRow)
			if err := s.DB.NewSelect().Model(row).Where("user_id = ? AND native_key = ?", owner, key).Scan(ctx); err != nil {
				t.Fatal(err)
			}
			body, err := s.Objects.Open(ctx, objectKey(owner, row.SHA256))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(body)
			body.Close()
			if err != nil {
				t.Fatal(err)
			}
			received[i] = append(received[i], string(raw))
		})
	}
	if err := s.PutObject(t.Context(), userID, uid+"/note/direct", "text/plain", []byte("direct")); err != nil {
		t.Fatal(err)
	}
	if response := signed(t, s, credentials, uid, "PUT", uid+"/note/http", []byte("http"), false); response.Code != 200 {
		t.Fatalf("OSS PUT HTTP %d", response.Code)
	}
	for _, documents := range received {
		if strings.Join(documents, ",") != "direct,http" {
			t.Fatalf("subscriber did not see both committed uploads: %q", documents)
		}
	}
}

type sourceReader struct {
	io.Reader
	closed bool
}

func (r *sourceReader) Close() error { r.closed = true; return nil }

func TestObjectSourceFallback(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	uid := profile["nativeUid"].(string)
	credentials := getSTS(t, s, profile)
	key := uid + "/reader/synthetic/book/source.epub"
	for _, method := range []string{"GET", "HEAD"} {
		t.Run(method, func(t *testing.T) {
			reader := &sourceReader{Reader: strings.NewReader("source bytes")}
			s.SetObjectSource(func(ctx context.Context, owner, object string) (io.ReadCloser, int64, string, bool, error) {
				if owner != userID || object != key {
					t.Fatalf("wrong source lookup: %q %q", owner, object)
				}
				return reader, 12, "application/epub+zip", true, nil
			})
			response := signed(t, s, credentials, uid, method, key, nil, false)
			if response.Code != 200 || response.Header().Get("Content-Type") != "application/epub+zip" || response.Header().Get("Content-Length") != "12" {
				t.Fatalf("source response: HTTP %d, %v", response.Code, response.Header())
			}
			want := "source bytes"
			if method == "HEAD" {
				want = ""
			} else if sum := md5.Sum([]byte(want)); response.Header().Get("Content-MD5") != base64.StdEncoding.EncodeToString(sum[:]) {
				// ksync deletes a download whose MD5 differs from Content-MD5.
				t.Fatalf("source Content-MD5 %q", response.Header().Get("Content-MD5"))
			}
			if response.Body.String() != want || !reader.closed {
				t.Fatalf("source body %q, closed %v", response.Body.String(), reader.closed)
			}
		})
	}
	s.SetObjectSource(func(context.Context, string, string) (io.ReadCloser, int64, string, bool, error) {
		return nil, 0, "", false, errors.New("source unavailable")
	})
	if response := signed(t, s, credentials, uid, "GET", key, nil, false); response.Code != 503 {
		t.Fatalf("source error HTTP %d", response.Code)
	}
	s.SetObjectSource(func(context.Context, string, string) (io.ReadCloser, int64, string, bool, error) {
		return nil, 0, "", false, nil
	})
	if response := signed(t, s, credentials, uid, "GET", key, nil, false); response.Code != 404 {
		t.Fatalf("unknown source key HTTP %d", response.Code)
	}
}

func TestAuthenticateTokenAndBoundMac(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	token := signinTest(t, s, profile, "synthetic-mac")
	for _, headers := range []map[string]string{
		{"Authorization": "Bearer " + token},
		{"Authorization": "Bearer " + token, "Mac": "a-different-header"},
		{"Mac": "SYNTHETIC-MAC"},
	} {
		request := httptest.NewRequest("GET", "/api/1/example", nil)
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		owner, id, ok := s.Authenticate(request)
		if !ok || owner != userID || id != profile["deviceId"] {
			t.Fatalf("failed tablet identity: owner=%q device=%q ok=%v", owner, id, ok)
		}
	}
	for _, headers := range []map[string]string{
		{}, {"Mac": "unknown"}, {"Authorization": "Bearer invalid", "Mac": "synthetic-mac"},
	} {
		request := httptest.NewRequest("GET", "/api/1/example", nil)
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		if _, _, ok := s.Authenticate(request); ok {
			t.Fatal("untrusted tablet identity accepted")
		}
	}
	if _, err := s.DB.NewDelete().Model((*Device)(nil)).Where("id = ?", profile["deviceId"]).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", "/api/1/example", nil)
	request.Header.Set("Mac", "synthetic-mac")
	if _, _, ok := s.Authenticate(request); ok {
		t.Fatal("removed device authenticated")
	}
}

func TestEnrollmentCannotRotateAnotherUsersDevice(t *testing.T) {
	s, userID := newTestService(t)
	installation := uuid.NewString()
	profile := enrollTest(t, s, userID, installation)
	other, err := auth.AddUser(t.Context(), s.DB, "other@floox.test", "Other", false)
	if err != nil {
		t.Fatal(err)
	}
	code, err := s.IssueCode(t.Context(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"code": code, "installationId": installation, "nativeDeviceId": "hint"}
	if response := request(t, s, "POST", "/api/v1/boox/enroll", input, nil); response.Code != 401 {
		t.Fatalf("foreign installation enrollment HTTP %d", response.Code)
	}
	// Refusal must not rotate the first user's native account credentials.
	if token := signinTest(t, s, profile, "original-device"); token == "" {
		t.Fatal("original device account was changed")
	}
	input["installationId"] = uuid.NewString()
	if response := request(t, s, "POST", "/api/v1/boox/enroll", input, nil); response.Code != 200 {
		t.Fatalf("code was consumed by refused enrollment: HTTP %d", response.Code)
	}
}

func TestBlipSyncSession(t *testing.T) {
	s, userID := newTestService(t)
	var served string
	s.Replicator = func(w http.ResponseWriter, r *http.Request, owner string) { served = owner; w.WriteHeader(204) }
	profile := enrollTest(t, s, userID, uuid.NewString())
	token := signinTest(t, s, profile, "")
	headers := map[string]string{"Authorization": "Bearer " + token}
	response := request(t, s, "GET", "/api/1/users/syncToken", nil, headers)
	var session struct {
		Data struct {
			SessionID string `json:"session_id"`
		}
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &session) != nil || session.Data.SessionID == "" {
		t.Fatalf("syncToken: HTTP %d %s", response.Code, response.Body.String())
	}
	if response := request(t, s, "POST", "/api/1/users/updateSyncChannels", []byte(`{"channels":["x"]}`), headers); response.Code != 200 {
		t.Fatalf("updateSyncChannels: HTTP %d", response.Code)
	}
	cookie := map[string]string{"Cookie": "SyncGatewaySession=" + session.Data.SessionID}
	if _, err := s.DB.NewUpdate().Model((*Device)(nil)).Set("last_seen_at = 1").Where("user_id = ?", userID).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	if response := request(t, s, "GET", "/boox-neocloud/_blipsync", nil, cookie); response.Code != 204 || served != userID {
		t.Fatalf("replicator not served: HTTP %d owner %q", response.Code, served)
	}
	// Replication is the tablet's sync, so it moves "last sync".
	if n, err := s.DB.NewSelect().Model((*Device)(nil)).Where("user_id = ? AND last_seen_at > 1", userID).Count(t.Context()); err != nil || n != 1 {
		t.Fatalf("replication did not update last sync: %d %v", n, err)
	}
	served = ""
	if response := request(t, s, "GET", "/boox-neocloud/_blipsync", nil, map[string]string{"Cookie": "SyncGatewaySession=PSGunknown"}); response.Code != 401 || served != "" {
		t.Fatalf("unknown session reached replicator: HTTP %d", response.Code)
	}
}
