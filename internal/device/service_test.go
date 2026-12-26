// Derived from Aragonite Alexandria Server internal/boox/service_test.go, Apache-2.0.
package device

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/companion"
	"github.com/depau/floox/internal/dbtest"
	"github.com/google/uuid"
)

func newTestService(t *testing.T) (*Service, string) {
	t.Helper()
	db := dbtest.Open(t)
	user, err := auth.AddUser(context.Background(), db, "reader@floox.test", "Reader", false)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{
		ClusterConfig: ClusterConfig{PublicURL: "http://127.0.0.1:8080"},
		DB:            db,
		Objects:       blob.NewLocal(t.TempDir()),
	}
	return s, user.ID
}

func request(t *testing.T, s *Service, method, path string, input any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var b []byte
	if input != nil {
		if raw, ok := input.([]byte); ok {
			b = raw
		} else {
			b, _ = json.Marshal(input)
		}
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(b))
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.route(w, r)
	return w
}

// enrollTest enrolls one fake tablet the way PowerSync's redeem call does.
func enrollTest(t *testing.T, s *Service, userID, installation string) map[string]any {
	t.Helper()
	code, err := s.IssueCode(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	w := request(t, s, "POST", "/api/v1/boox/enroll", map[string]any{
		"code": code, "installationId": installation, "model": "NoteAir2P",
		"nativeDeviceId": "hint", "nativeUid": "", "preserveNativeIdentity": true,
	}, nil)
	if w.Code != 200 {
		t.Fatalf("enroll status %d: %s", w.Code, w.Body.String())
	}
	var profile map[string]any
	if err = json.Unmarshal(w.Body.Bytes(), &profile); err != nil {
		t.Fatal(err)
	}
	return profile
}

func signinTest(t *testing.T, s *Service, profile map[string]any, identity string) string {
	t.Helper()
	if identity == "" {
		identity = "hint"
	}
	account := profile["account"].(map[string]any)
	raw := "account=" + account["account"].(string) + "&code=" + account["code"].(string)
	w := request(t, s, "POST", "/api/1/users/signin", []byte(raw), map[string]string{
		"DeviceUniqueId": identity, "Content-Type": "application/x-www-form-urlencoded",
	})
	if w.Code != 200 {
		t.Fatalf("signin status %d: %s", w.Code, w.Body.String())
	}
	var envelope struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &envelope)
	return envelope.Data.Token
}

func TestEnrollmentGeneratedUID(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	uid, _ := profile["nativeUid"].(string)
	if len(uid) != 24 {
		t.Fatalf("empty nativeUid must generate 24-hex uid, got %q", uid)
	}
	if err := checkHex(uid); err != nil {
		t.Fatal(err)
	}
	if profile["libraryId"] != userID {
		t.Fatal("libraryId is not the Floox user UUID")
	}
	if _, err := uuid.Parse(profile["libraryId"].(string)); err != nil {
		t.Fatalf("PowerSync requires a UUID libraryId: %v", err)
	}
	cluster := profile["cluster"].(map[string]any)
	if cluster["clusterId"] != cluster["lang"] || cluster["region"] != "self-hosted" ||
		!strings.HasPrefix(cluster["clusterId"].(string), "powersync_") {
		t.Fatalf("cluster shape: %v", cluster)
	}
	host := cluster["clusterHost"].(map[string]any)
	if host["onyxHostBaseUrl"] != "http://127.0.0.1:8080" || host["shopBookUrl"] != "http://127.0.0.1:8080" ||
		host["onyxMaterialHostBaseUrl"] != "http://127.0.0.1:8080/api/v1/boox/template-hub" ||
		host["onyxCouchbaseWSSHost"] != "ws://127.0.0.1:8080/boox-neocloud" ||
		host["onyxMessageReplicator"] != host["onyxCouchbaseWSSHost"] {
		t.Fatalf("cluster hosts: %v", host)
	}
	// Reused enrollment codes fail.
	code, err := s.IssueCode(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	first := request(t, s, "POST", "/api/v1/boox/enroll", map[string]string{"code": code, "installationId": uuid.NewString(), "nativeDeviceId": "hint"}, nil)
	if first.Code != 200 {
		t.Fatalf("enroll %d: %s", first.Code, first.Body.String())
	}
	second := request(t, s, "POST", "/api/v1/boox/enroll", map[string]string{"code": code, "installationId": uuid.NewString(), "nativeDeviceId": "hint"}, nil)
	if second.Code != 401 {
		t.Fatalf("reused enrollment code %d", second.Code)
	}
	// The UID is stable per user across enrollments.
	other := enrollTest(t, s, userID, uuid.NewString())
	if other["nativeUid"] != uid {
		t.Fatal("uid changed between devices of one user")
	}
}

func checkHex(s string) error {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return fmt.Errorf("not lowercase hex: %q", s)
		}
	}
	return nil
}

func TestEnrollmentNativeUID(t *testing.T) {
	const (
		tabletUID = "0123456789abcdef01234567"
		otherUID  = "fedcba9876543210fedcba98"
	)
	type step struct {
		tablet    string // the tablet's own id
		nativeUID string
		status    int
		errorCode string
		wantUID   string // "" checks only a 24-hex UID on success
	}
	cases := []struct {
		name string
		// otherOwns gives a second user otherUID before the steps run.
		otherOwns bool
		steps     []step
	}{
		{name: "adopt on first enrollment", steps: []step{{nativeUID: tabletUID, status: 200, wantUID: tabletUID}}},
		{name: "second device same UID", steps: []step{
			{nativeUID: tabletUID, status: 200, wantUID: tabletUID},
			{nativeUID: tabletUID, status: 200, wantUID: tabletUID},
			{nativeUID: "", status: 200, wantUID: tabletUID},
		}},
		{name: "different UID of a second tablet refused", steps: []step{
			{nativeUID: tabletUID, status: 200, wantUID: tabletUID},
			{tablet: "second", nativeUID: otherUID, status: 409, errorCode: "native_identity_mismatch"},
			{tablet: "second", nativeUID: "", status: 200, wantUID: tabletUID},
			{nativeUID: otherUID, status: 409, errorCode: "native_identity_mismatch"},
		}},
		{name: "the only tablet can bring another UID", steps: []step{
			{nativeUID: "", status: 200},
			{nativeUID: tabletUID, status: 200, wantUID: tabletUID},
		}},
		{name: "UID owned by another user", otherOwns: true, steps: []step{
			{nativeUID: otherUID, status: 409, errorCode: "native_identity_taken"},
			// The refusal left the user without a UID, so the tablet's own one is adopted.
			{nativeUID: tabletUID, status: 200, wantUID: tabletUID},
		}},
		{name: "malformed uppercase", steps: []step{{nativeUID: "0123456789ABCDEF01234567", status: 400}}},
		{name: "malformed short", steps: []step{{nativeUID: "0123456789abcdef", status: 400}}},
		{name: "malformed non-hex", steps: []step{{nativeUID: "different-identity-xxxxxx", status: 400}}},
		{name: "empty UID generates", steps: []step{{nativeUID: "", status: 200}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, userID := newTestService(t)
			if tc.otherOwns {
				other, err := auth.AddUser(t.Context(), s.DB, "other@floox.test", "Other", false)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = s.DB.ExecContext(t.Context(), `UPDATE users SET boox_uid = ? WHERE id = ?`, otherUID, other.ID); err != nil {
					t.Fatal(err)
				}
			}
			for i, st := range tc.steps {
				code, err := s.IssueCode(t.Context(), userID)
				if err != nil {
					t.Fatal(err)
				}
				w := request(t, s, "POST", "/api/v1/boox/enroll", map[string]any{
					"code": code, "installationId": uuid.NewString(), "nativeDeviceId": "hint" + st.tablet,
					"model": "NoteAir2P", "nativeUid": st.nativeUID, "preserveNativeIdentity": true,
				}, nil)
				if w.Code != st.status {
					t.Fatalf("step %d: HTTP %d, want %d: %s", i, w.Code, st.status, w.Body.String())
				}
				var body map[string]any
				if err = json.Unmarshal(w.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if st.errorCode != "" && body["error"] != st.errorCode {
					t.Fatalf("step %d: error %v, want %q", i, body["error"], st.errorCode)
				}
				if st.status == 409 {
					// Another user's notes are never offered for moving.
					if move := body["canMoveNotes"] == true; move != (st.errorCode == "native_identity_mismatch") {
						t.Fatalf("step %d: canMoveNotes %v in %v", i, move, body)
					}
					// The tablet uses the same code again, without its ID.
					var used int
					if err = s.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM enrollment_codes WHERE code_hash = ? AND used_at > 0`, TokenHash(code)).Scan(&used); err != nil || used != 0 {
						t.Fatalf("step %d: refused code was used up (%d, %v)", i, used, err)
					}
				}
				if st.status != 200 {
					continue
				}
				stored, err := loadUID(t.Context(), s.DB, userID)
				if err != nil {
					t.Fatal(err)
				}
				uid, _ := body["nativeUid"].(string)
				if !validNativeUID(uid) || uid != stored {
					t.Fatalf("step %d: profile uid %q, stored %q", i, uid, stored)
				}
				if st.wantUID != "" && uid != st.wantUID {
					t.Fatalf("step %d: uid %q, want %q", i, uid, st.wantUID)
				}
			}
		})
	}
}

func TestAccountEndpoints(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	bearer := signinTest(t, s, profile, "synthetic-device-1")
	headers := map[string]string{"Authorization": "Bearer " + bearer, "DeviceUniqueId": "synthetic-device-1"}
	uid := profile["nativeUid"].(string)

	w := request(t, s, "GET", "/api/1/users/me", nil, headers)
	if w.Code != 200 {
		t.Fatalf("users/me %d", w.Code)
	}
	var me struct {
		Data struct {
			UID          string `json:"uid"`
			StorageLimit int64  `json:"storage_limit"`
		} `json:"data"`
		Code int `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &me); err != nil || me.Code != 0 || me.Data.UID != uid || me.Data.StorageLimit != 1<<40 {
		t.Fatalf("users/me body: %s", w.Body.String())
	}

	w = request(t, s, "GET", "/api/1/token/refresh", nil, headers)
	if w.Code != 200 {
		t.Fatalf("token/refresh %d", w.Code)
	}
	var refreshed struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &refreshed)
	if refreshed.Data.Token != bearer {
		t.Fatal("refresh rotated the token instead of extending it")
	}

	w = request(t, s, "POST", "/api/1/users/device", nil, headers)
	if w.Code != 200 {
		t.Fatalf("users/device %d: %s", w.Code, w.Body.String())
	}
	w = request(t, s, "POST", "/api/1/devices/logout", nil, headers)
	if w.Code != 200 {
		t.Fatalf("devices/logout %d", w.Code)
	}
	w = request(t, s, "GET", "/api/1/users/me", nil, headers)
	if w.Code != 401 {
		t.Fatalf("bearer survived logout: %d", w.Code)
	}

	w = request(t, s, "GET", "/api/v2/service/core/feature", nil, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "thirdPartySms") {
		t.Fatalf("core features %d", w.Code)
	}

	account := profile["account"].(map[string]any)
	// ksync asks the v2 account API (ClusterInfo.getApiV2: <host>/api/v2/).
	w = request(t, s, "POST", "/api/v2/users/checkRegistrationStatus", []byte("account="+account["account"].(string)), map[string]string{"DeviceUniqueId": "x", "Content-Type": "application/x-www-form-urlencoded"})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"isRegistered":true`) {
		t.Fatalf("checkRegistrationStatus %d: %s", w.Code, w.Body.String())
	}
	w = request(t, s, "POST", "/api/1/users/checkRegistrationStatus", []byte("account=unknown@floox.invalid"), map[string]string{"DeviceUniqueId": "x", "Content-Type": "application/x-www-form-urlencoded"})
	if w.Code != 401 {
		t.Fatalf("unknown account checkRegistrationStatus %d", w.Code)
	}

	w = request(t, s, "GET", "/api/1/statistics/user/left", nil, headers)
	if w.Code != 401 {
		t.Fatalf("logged-out token accepted: HTTP %d", w.Code)
	}
}

func TestSyncTokenSession(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	bearer := signinTest(t, s, profile, "synthetic-device-1")
	headers := map[string]string{"Authorization": "Bearer " + bearer, "DeviceUniqueId": "synthetic-device-1"}
	w := request(t, s, "GET", "/api/1/users/syncToken", nil, headers)
	if w.Code != 200 {
		t.Fatalf("syncToken %d: %s", w.Code, w.Body.String())
	}
	var envelope struct {
		Data struct {
			CookieName string `json:"cookie_name"`
			SessionID  string `json:"session_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.CookieName != "SyncGatewaySession" || !strings.HasPrefix(envelope.Data.SessionID, "PSG") {
		t.Fatalf("syncToken body: %s", w.Body.String())
	}
	// The channel subscription only keeps this user's namespace.
	w = request(t, s, "POST", "/api/1/users/updateSyncChannels", map[string]any{
		"action": "add", "channels": []string{profile["nativeUid"].(string) + "-NOTE_TREE", "foreign-NOTE_TREE"},
	}, headers)
	if w.Code != 200 {
		t.Fatalf("updateSyncChannels %d: %s", w.Code, w.Body.String())
	}
	var channels struct {
		Data struct {
			Channels []string `json:"channels"`
		} `json:"data"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &channels)
	if len(channels.Data.Channels) != 1 || channels.Data.Channels[0] != profile["nativeUid"].(string)+"-NOTE_TREE" {
		t.Fatalf("foreign channel retained: %s", w.Body.String())
	}
}

type ossCredentials struct{ ID, Secret, Security string }

func getSTS(t *testing.T, s *Service, profile map[string]any) ossCredentials {
	t.Helper()
	bearer := signinTest(t, s, profile, "native")
	w := request(t, s, "GET", "/api/1/config/stss", nil, map[string]string{"Authorization": "Bearer " + bearer, "DeviceUniqueId": "native"})
	if w.Code != 200 {
		t.Fatalf("STS %d: %s", w.Code, w.Body.String())
	}
	var v struct {
		Data struct {
			ID       string `json:"AccessKeyId"`
			Secret   string `json:"AccessKeySecret"`
			Security string `json:"SecurityToken"`
		} `json:"data"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	return ossCredentials{v.Data.ID, v.Data.Secret, v.Data.Security}
}

func signed(t *testing.T, s *Service, c ossCredentials, uid, method, key string, raw []byte, bad bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, (&url.URL{Path: "/" + key}).EscapedPath(), bytes.NewReader(raw))
	r.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	r.Header.Set("X-Oss-Security-Token", c.Security)
	if method == "PUT" {
		m := md5.Sum(raw)
		r.Header.Set("Content-MD5", base64.StdEncoding.EncodeToString(m[:]))
		r.Header.Set("Content-Type", "application/octet-stream")
	}
	mac := hmac.New(sha1.New, []byte(c.Secret))
	mac.Write([]byte(ossCanonical(method, "/"+Bucket(uid)+"/"+key, r.Header)))
	signature := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if bad {
		signature = "bad"
	}
	r.Header.Set("Authorization", "OSS "+c.ID+":"+signature)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestOSSObjectLifecycle(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	uid := profile["nativeUid"].(string)
	c := getSTS(t, s, profile)
	key := uid + "/note/test/resource/data/a.html"
	if w := signed(t, s, c, uid, "PUT", key, []byte("first"), false); w.Code != 200 {
		t.Fatalf("PUT %d: %s", w.Code, w.Body.String())
	}
	if w := signed(t, s, c, uid, "PUT", key, []byte("second"), false); w.Code != 200 {
		t.Fatalf("overwrite PUT %d", w.Code)
	}
	if w := signed(t, s, c, uid, "PUT", key, []byte("bad"), true); w.Code != 403 {
		t.Fatalf("bad signature %d", w.Code)
	}
	w := signed(t, s, c, uid, "GET", key, nil, false)
	if w.Code != 200 || w.Body.String() != "second" {
		t.Fatalf("GET %d %q", w.Code, w.Body.String())
	}
	sum := md5.Sum([]byte("second"))
	if w.Header().Get("Content-MD5") != base64.StdEncoding.EncodeToString(sum[:]) {
		t.Fatal("GET content MD5 header differs")
	}
	w = signed(t, s, c, uid, "HEAD", key, nil, false)
	if w.Code != 200 || w.Header().Get("Content-Length") != "6" || w.Body.Len() != 0 {
		t.Fatalf("HEAD %d", w.Code)
	}
	// Listing is confined to this user's namespace.
	for _, suffix := range []string{"b.html", "c.html"} {
		if w := signed(t, s, c, uid, "PUT", strings.TrimSuffix(key, "a.html")+suffix, []byte(suffix), false); w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	w = signed(t, s, c, uid, "GET", "", nil, false)
	var list listing
	if err := xml.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != 200 || len(list.Contents) != 3 {
		t.Fatalf("listing %d: %s", w.Code, w.Body.String())
	}
	for _, entry := range list.Contents {
		if !strings.HasPrefix(entry.Key, uid+"/") {
			t.Fatal("foreign namespace listed")
		}
	}
	// Another user's uid prefix is not readable.
	w = signed(t, s, c, uid, "PUT", "aaaaaaaaaaaaaaaaaaaaaaaa/note/x", []byte("x"), false)
	if w.Code != 403 {
		t.Fatalf("foreign key PUT %d", w.Code)
	}
	if w = signed(t, s, c, uid, "DELETE", key, nil, false); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if w = signed(t, s, c, uid, "GET", key, nil, false); w.Code != 404 {
		t.Fatalf("deleted key GET %d", w.Code)
	}
}

// presignedGET builds the URL the tablet's OSS SDK presigns
// (ObjectURLPresigner.presignConstrainedURL) and requests it with no headers.
func presignedGET(t *testing.T, s *Service, c ossCredentials, uid, method, key string, expires int64, bad bool) *httptest.ResponseRecorder {
	t.Helper()
	exp := strconv.FormatInt(expires, 10)
	toSign := method + "\n\n\n" + exp + "\n/" + Bucket(uid) + "/" + key + "?security-token=" + c.Security
	mac := hmac.New(sha1.New, []byte(c.Secret))
	mac.Write([]byte(toSign))
	signature := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if bad {
		signature = base64.StdEncoding.EncodeToString(make([]byte, 20))
	}
	q := url.Values{"Expires": {exp}, "OSSAccessKeyId": {c.ID}, "Signature": {signature}, "security-token": {c.Security}}
	r := httptest.NewRequest(method, "/"+key+"?"+q.Encode(), nil)
	if !s.Owns(r) {
		t.Fatal("presigned request not owned by the device service")
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestOSSPresignedGET(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	uid := profile["nativeUid"].(string)
	c := getSTS(t, s, profile)
	key := uid + "/screensavers/0190.png"
	raw := []byte("synthetic png bytes")
	if w := signed(t, s, c, uid, "PUT", key, raw, false); w.Code != 200 {
		t.Fatalf("PUT %d: %s", w.Code, w.Body.String())
	}
	future := time.Now().Add(24 * time.Hour).Unix()
	if w := presignedGET(t, s, c, uid, "GET", key, future, false); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), raw) {
		t.Fatalf("presigned GET %d %q", w.Code, w.Body.String())
	}
	if w := presignedGET(t, s, c, uid, "HEAD", key, future, false); w.Code != 200 || w.Header().Get("Content-Length") != strconv.Itoa(len(raw)) || w.Body.Len() != 0 {
		t.Fatalf("presigned HEAD %d", w.Code)
	}
	if w := presignedGET(t, s, c, uid, "GET", key, future, true); w.Code != 403 {
		t.Fatalf("bad signature %d", w.Code)
	}
	if w := presignedGET(t, s, c, uid, "GET", key, time.Now().Add(-time.Minute).Unix(), false); w.Code != 403 {
		t.Fatalf("expired %d", w.Code)
	}
	// Another user's valid credentials cannot read this user's key.
	other, err := auth.AddUser(context.Background(), s.DB, "other@floox.test", "Other", false)
	if err != nil {
		t.Fatal(err)
	}
	otherProfile := enrollTest(t, s, other.ID, uuid.NewString())
	otherUID := otherProfile["nativeUid"].(string)
	oc := getSTS(t, s, otherProfile)
	if w := presignedGET(t, s, oc, otherUID, "GET", key, future, false); w.Code != 403 || bytes.Contains(w.Body.Bytes(), raw) {
		t.Fatalf("foreign key %d", w.Code)
	}
	if w := presignedGET(t, s, oc, uid, "GET", key, future, false); w.Code != 403 {
		t.Fatalf("foreign key with owner's bucket %d", w.Code)
	}
}

func TestStatisticsUserLeftAndStorage(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	uid := profile["nativeUid"].(string)
	c := getSTS(t, s, profile)
	if w := signed(t, s, c, uid, "PUT", uid+"/note/fixture/resource/data/a", []byte("abc"), false); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := signed(t, s, c, uid, "PUT", uid+"/reader/fixture/resource/data/a", []byte("reader"), false); w.Code != 200 {
		t.Fatal(w.Code)
	}
	bearer := signinTest(t, s, profile, "native")
	headers := map[string]string{"Authorization": "Bearer " + bearer}
	w := request(t, s, "GET", "/api/1/statistics/v2/user/storage", nil, headers)
	if w.Code != 200 {
		t.Fatalf("storage %d: %s", w.Code, w.Body.String())
	}
	var report struct {
		Total int64 `json:"total"`
		Data  map[string]struct {
			Name string `json:"name"`
			Data int64  `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Total != 1<<40 || report.Data["note"].Data != 3 || report.Data["reader"].Data != 6 || report.Data["left"].Data != 1<<40-9 {
		t.Fatalf("storage report: %s", w.Body.String())
	}
	if report.Data["note"].Name != "Notebook resources" {
		t.Fatal("missing display label")
	}
	w = request(t, s, "GET", "/api/1/statistics/user/left", nil, headers)
	var left struct {
		Data struct {
			StorageUsed int64 `json:"storage_used"`
		} `json:"data"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &left) != nil || left.Data.StorageUsed != 9 {
		t.Fatalf("user/left %d: %s", w.Code, w.Body.String())
	}
}

func TestCompanionEndpointsAndRevocation(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	headers := map[string]string{"Authorization": "Bearer " + profile["companionToken"].(string)}
	w := request(t, s, "GET", "/api/v1/boox/device/endpoints", nil, headers)
	if w.Code != 200 {
		t.Fatalf("endpoints %d: %s", w.Code, w.Body.String())
	}
	var endpoints struct {
		LibraryID string         `json:"libraryId"`
		NativeUID string         `json:"nativeUid"`
		Cluster   map[string]any `json:"cluster"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &endpoints); err != nil || endpoints.NativeUID != profile["nativeUid"] {
		t.Fatalf("endpoints body: %s", w.Body.String())
	}
	enrolled, _ := json.Marshal(profile["cluster"])
	current, _ := json.Marshal(endpoints.Cluster)
	if string(enrolled) != string(current) {
		t.Fatalf("endpoint cluster differs:\n%s\n%s", enrolled, current)
	}
	// The status says which app version the server needs.
	companion.Code = "226"
	defer func() { companion.Code = "" }()
	if w = request(t, s, "GET", "/api/v1/boox/device/status", nil, headers); w.Code != 200 || !strings.Contains(w.Body.String(), `"app":{"code":226}`) {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	// Native bearer tokens cannot reach companion endpoints.
	bearer := signinTest(t, s, profile, "synthetic-device-1")
	if w = request(t, s, "GET", "/api/v1/boox/device/status", nil, map[string]string{"Authorization": "Bearer " + bearer}); w.Code != 401 {
		t.Fatalf("native bearer fetched companion status: %d", w.Code)
	}
	// Storage SDK sends the capability without a Bearer scheme.
	if w = request(t, s, "GET", "/api/1/statistics/user/left", nil, map[string]string{"Authorization": bearer, "DeviceUniqueId": "synthetic-device-1"}); w.Code != 200 {
		t.Fatalf("bare capability %d", w.Code)
	}
	for _, value := range []string{"Basic " + bearer, "not-a-valid-token"} {
		if w = request(t, s, "GET", "/api/1/statistics/user/left", nil, map[string]string{"Authorization": value}); w.Code != 401 {
			t.Fatalf("invalid capability accepted: %d", w.Code)
		}
	}
	// Removing the device revokes every capability.
	if _, err := s.DB.NewDelete().Model((*Device)(nil)).Where("id = ?", profile["deviceId"]).Exec(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w = request(t, s, "GET", "/api/v1/boox/device/status", nil, headers); w.Code != 401 {
		t.Fatalf("removed companion still works: %d", w.Code)
	}
}

func TestReenrollmentRotatesCapabilities(t *testing.T) {
	s, userID := newTestService(t)
	installation := uuid.NewString()
	first := enrollTest(t, s, userID, installation)
	second := enrollTest(t, s, userID, installation)
	if second["deviceId"] != first["deviceId"] {
		t.Fatal("reenrollment created a second device")
	}
	if second["companionToken"] == first["companionToken"] {
		t.Fatal("companion credential survived reenrollment")
	}
	old := map[string]string{"Authorization": "Bearer " + first["companionToken"].(string)}
	if w := request(t, s, "GET", "/api/v1/boox/device/status", nil, old); w.Code != 401 {
		t.Fatalf("old companion credential survived: %d", w.Code)
	}
}

func TestEnrollmentCodeAlphabet(t *testing.T) {
	for range 100 {
		code, err := enrollmentCode()
		if err != nil {
			t.Fatal(err)
		}
		if len(code) != 8 {
			t.Fatalf("code length %d", len(code))
		}
		for _, c := range code {
			if !strings.ContainsRune(enrollmentAlphabet, c) {
				t.Fatalf("code %q outside alphabet", code)
			}
		}
	}
}

func TestExpiredEnrollmentCode(t *testing.T) {
	s, userID := newTestService(t)
	code, err := s.IssueCode(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.DB.NewUpdate().Model((*EnrollmentCode)(nil)).
		Set("expires_at = ?", nowMillis()-1000).Where("code_hash = ?", TokenHash(code)).Exec(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	w := request(t, s, "POST", "/api/v1/boox/enroll", map[string]string{"code": code, "installationId": uuid.NewString(), "nativeDeviceId": "hint"}, nil)
	if w.Code != 401 {
		t.Fatalf("expired code accepted: %d", w.Code)
	}
}

func TestNotesVersion(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	uid := profile["nativeUid"].(string)
	c := getSTS(t, s, profile)
	key := uid + "/note/pb/snapshot.zip"
	if w := signed(t, s, c, uid, "PUT", key, []byte("snapshot"), false); w.Code != 200 {
		t.Fatal(w.Code)
	}
	bearer := signinTest(t, s, profile, "native")
	headers := map[string]string{"Authorization": "Bearer " + bearer, "Content-Type": "application/json"}
	if w := request(t, s, "POST", "/api/1/notes/version", map[string]any{"ossKey": key, "md5": "0"}, headers); w.Code != 200 {
		t.Fatalf("notes/version %d: %s", w.Code, w.Body.String())
	}
	if w := request(t, s, "POST", "/api/1/notes/version", map[string]any{"ossKey": uid + "/note/pb/missing.zip", "md5": "0"}, headers); w.Code != 404 {
		t.Fatalf("missing snapshot %d", w.Code)
	}
	if w := request(t, s, "POST", "/api/1/notes/version", map[string]any{"ossKey": "../escape", "md5": "0"}, headers); w.Code != 400 {
		t.Fatalf("invalid key accepted: %d", w.Code)
	}
}
