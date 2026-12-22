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
	// Another tablet claiming this installation is refused, and keeps its code.
	input := map[string]any{"code": code, "installationId": installation, "nativeDeviceId": "another tablet"}
	if response := request(t, s, "POST", "/api/v1/boox/enroll", input, nil); response.Code != 401 {
		t.Fatalf("foreign installation enrollment HTTP %d", response.Code)
	}
	// The tablet itself may move to another user, with an entry of its own.
	input["nativeDeviceId"] = "hint"
	response := request(t, s, "POST", "/api/v1/boox/enroll", input, nil)
	var moved map[string]any
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &moved) != nil {
		t.Fatalf("moving the tablet to another user: HTTP %d", response.Code)
	}
	if moved["deviceId"] == profile["deviceId"] || moved["libraryId"] != other.ID || moved["nativeUid"] == profile["nativeUid"] {
		t.Fatalf("second user got the first user's device: %v", moved)
	}
	// The first user's entry and its credentials stay as they were.
	if token := signinTest(t, s, profile, "original-device"); token == "" {
		t.Fatal("original device account was changed")
	}
	// Coming back also works.
	if again := enrollTest(t, s, userID, installation); again["libraryId"] != userID {
		t.Fatalf("back to the first user: %v", again)
	}
}

// A tablet paired again (new app, or a reinstall) must not leave an entry with
// the same MAC behind: requests that carry only the MAC would match both.
func TestSigninReplacesStaleEntry(t *testing.T) {
	s, userID := newTestService(t)
	const mac = "02:00:00:00:00:01"
	signin := func(profile map[string]any) string {
		t.Helper()
		account := profile["account"].(map[string]any)
		w := request(t, s, "POST", "/api/1/users/signin", []byte("account="+account["account"].(string)+"&code="+account["code"].(string)),
			map[string]string{"Mac": mac, "Content-Type": "application/x-www-form-urlencoded"})
		var reply struct{ Data struct{ Token string } }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
			t.Fatalf("signin: HTTP %d %s", w.Code, w.Body)
		}
		return reply.Data.Token
	}
	byMac := func() (string, string, bool) {
		r := httptest.NewRequest("GET", "/api/1/shop/modules", nil)
		r.Header.Set("Mac", mac)
		return s.Authenticate(r)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.DB.NewRaw(query, args...).Exec(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	logout := func(token string) {
		t.Helper()
		if w := request(t, s, "POST", "/api/1/devices/logout", nil, map[string]string{"Authorization": "Bearer " + token}); w.Code != 200 {
			t.Fatalf("logout: HTTP %d %s", w.Code, w.Body)
		}
	}
	first := enrollTest(t, s, userID, uuid.NewString())
	old := signin(first)
	exec("UPDATE devices SET name = 'Kitchen' WHERE id = ?", first["deviceId"])
	exec(`INSERT INTO reading_events VALUES (?, ?, 'u1', ?, 1, 'doc', '', 1, 1, 1, '', '', '', '', '', '', '', '', ?, 1)`, userID, mac, first["deviceId"], false)

	// ksync signs out of the old pairing after enrolling, before signing in.
	second := enrollTest(t, s, userID, uuid.NewString())
	logout(old)
	token := signin(second)
	var devices []Device
	if err := s.DB.NewSelect().Model(&devices).Where("user_id = ?", userID).Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].ID != second["deviceId"] || devices[0].Name != "Kitchen" {
		t.Fatalf("devices after pairing again: %+v", devices)
	}
	var events int
	if err := s.DB.NewRaw("SELECT count(*) FROM reading_events WHERE device_id = ?", second["deviceId"]).Scan(t.Context(), &events); err != nil || events != 1 {
		t.Fatalf("reading history not kept: %d %v", events, err)
	}
	if user, id, ok := byMac(); !ok || user != userID || id != second["deviceId"] {
		t.Fatalf("MAC-only request = %q %q %v", user, id, ok)
	}

	// Another user claiming the MAC cannot remove this entry or act as it; once
	// this one signs out, the tablet belongs to the other account.
	added, err := auth.AddUser(t.Context(), s.DB, "other@floox.test", "Other", false)
	if err != nil {
		t.Fatal(err)
	}
	other := added.ID
	third := enrollTest(t, s, other, uuid.NewString())
	signin(third)
	if user, _, ok := byMac(); ok {
		t.Fatalf("MAC claimed by two accounts authenticated as %q", user)
	}
	if n, err := s.DB.NewSelect().Model((*Device)(nil)).Where("id = ?", second["deviceId"]).Count(t.Context()); err != nil || n != 1 {
		t.Fatalf("another user's sign-in removed the entry: %d %v", n, err)
	}
	logout(token)
	if user, _, ok := byMac(); !ok || user != other {
		t.Fatalf("after signing out, MAC-only request = %q %v", user, ok)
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
