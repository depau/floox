//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

type syncFixture struct {
	Base       string
	DB         *sql.DB
	Compose    func(string, ...string)
	root, temp string
	ctx        context.Context
	prepared   bool
}

type syncTablet struct {
	UID, UserID, Cookie, Token string
	Client                     *http.Client
}

func writeSyncJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

// startSync owns only its disposable compose project and synthetic tablets.
// A bind mount exposes the live SQLite WAL to host-side assertions without
// copying a changing database or adding a production debug endpoint.
func startSync(t *testing.T) *syncFixture {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	t.Cleanup(cancel)
	f := &syncFixture{Base: "http://127.0.0.1:18082", root: root, temp: t.TempDir(), ctx: ctx}
	data := filepath.Join(f.temp, "data")
	if err := os.Mkdir(data, 0755); err != nil {
		t.Fatal(err)
	}
	override := filepath.Join(f.temp, "compose.json")
	writeSyncJSON(t, override, map[string]any{"services": map[string]any{
		// Use the host test user's UID so TempDir can remove every blob.
		"floox": map[string]any{"user": fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "volumes": []string{data + ":/var/lib/floox"}},
	}})
	environment := append(os.Environ(), "FLOOX_PUBLIC_URL="+f.Base, "FLOOX_BIND=127.0.0.1:18082",
		"FLOOX_OIDC_CLIENT_SECRET=synthetic-sync-oidc")
	args := []string{"compose", "-p", "floox-e2e-sync", "-f", filepath.Join(root, "deploy/compose/compose.yml"), "-f", override}
	f.Compose = func(input string, more ...string) {
		t.Helper()
		command := exec.CommandContext(ctx, "docker", append(append([]string{}, args...), more...)...)
		command.Dir, command.Env, command.Stdin = root, environment, strings.NewReader(input)
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("compose %s: %v\n%s", more[0], err, out)
		}
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 45*time.Second)
		defer stop()
		command := exec.CommandContext(cleanup, "docker", append(append([]string{}, args...), "down", "--volumes", "--remove-orphans")...)
		command.Dir, command.Env = root, environment
		if out, err := command.CombinedOutput(); err != nil {
			t.Errorf("compose cleanup: %v\n%s", err, out)
		}
	})
	f.Compose("", "up", "-d", "--build", "--wait", "--wait-timeout", "90")
	f.DB, err = sql.Open("sqlite", filepath.Join(data, "floox.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.DB.Close() })
	return f
}

func (f *syncFixture) requestJSON(t *testing.T, client *http.Client, method, path, token string, body any, out any) {
	t.Helper()
	var input io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		input = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(f.ctx, method, f.Base+path, input)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("%s HTTP %d", path, response.StatusCode)
	}
	if err := json.NewDecoder(response.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}

func (f *syncFixture) pair(t *testing.T, name string) syncTablet {
	t.Helper()
	email := name + "@floox.test"
	f.Compose("synthetic-password\n", "exec", "-T", "floox", "floox", "user", "add", "--email", email, "--name", name, "--password-stdin")
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	response := login(t, f.Base, email, "synthetic-password")
	if response.StatusCode != 200 {
		t.Fatalf("%s login HTTP %d", name, response.StatusCode)
	}
	response.Body.Close()
	// login follows redirects in its own jar. Recover cookies from those
	// real responses, including the callback's session cookie.
	for current := response; current != nil; current = current.Request.Response {
		jar.SetCookies(current.Request.URL, current.Cookies())
	}
	client := &http.Client{Jar: jar, Timeout: 15 * time.Second}
	response, err = client.Get(f.Base + "/settings/devices")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	response.Body.Close()
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(body)
	if err != nil || response.StatusCode != 200 || response.Request.URL.Path != "/settings/devices" || csrf == nil {
		t.Fatalf("%s devices page HTTP %d at %s: %v", name, response.StatusCode, response.Request.URL.Path, err)
	}
	response, err = client.PostForm(f.Base+"/settings/devices/pair", url.Values{"csrf": {string(csrf[1])}})
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	code := response.Request.URL.Query().Get("code")
	if response.StatusCode != 200 || code == "" {
		t.Fatalf("pairing code HTTP %d at %s", response.StatusCode, response.Request.URL.Path)
	}
	var profile struct {
		UID     string                         `json:"nativeUid"`
		Account struct{ Account, Code string } `json:"account"`
	}
	f.requestJSON(t, client, "POST", "/api/v1/boox/enroll", "", map[string]any{
		"code": code, "installationId": uuid.NewString(), "nativeDeviceId": "synthetic-" + name,
		"nativeUid": "", "preserveNativeIdentity": true, "model": "NoteAir2P",
	}, &profile)
	if !regexp.MustCompile(`^[0-9a-f]{24}$`).MatchString(profile.UID) {
		t.Fatalf("invalid generated UID %q", profile.UID)
	}
	form := url.Values{"account": {profile.Account.Account}, "code": {profile.Account.Code}}
	request, err := http.NewRequestWithContext(f.ctx, "POST", f.Base+"/api/1/users/signin", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("DeviceUniqueId", "synthetic-"+name)
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var signedIn struct{ Data struct{ Token string } }
	err = json.NewDecoder(response.Body).Decode(&signedIn)
	response.Body.Close()
	if err != nil || response.StatusCode != 200 || signedIn.Data.Token == "" {
		t.Fatalf("signin HTTP %d: %v", response.StatusCode, err)
	}
	var session struct {
		Data struct {
			CookieName string `json:"cookie_name"`
			SessionID  string `json:"session_id"`
		}
	}
	f.requestJSON(t, client, "GET", "/api/1/users/syncToken", signedIn.Data.Token, nil, &session)
	if session.Data.CookieName != "SyncGatewaySession" || session.Data.SessionID == "" {
		t.Fatal("invalid syncToken session")
	}
	device := syncTablet{UID: profile.UID, Token: signedIn.Data.Token, Cookie: session.Data.CookieName + "=" + session.Data.SessionID, Client: client}
	if err := f.DB.QueryRow(`SELECT id FROM users WHERE email = ?`, email).Scan(&device.UserID); err != nil {
		t.Fatal(err)
	}
	return device
}

func (f *syncFixture) cbl(t *testing.T, command string, device syncTablet, path string) {
	t.Helper()
	clientDir := filepath.Join(f.root, "test/cbl")
	if !f.prepared {
		prepare := exec.CommandContext(f.ctx, "sh", "prepare.sh")
		prepare.Dir = clientDir
		if out, err := prepare.CombinedOutput(); err != nil {
			t.Fatalf("CBL setup: %v\n%s", err, out)
		}
		f.prepared = true
	}
	cookie := filepath.Join(f.temp, uuid.NewString()+".cookie")
	if err := os.WriteFile(cookie, []byte(device.Cookie), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-cp", "target/dependency/*", "Client.java", command, strings.Replace(f.Base, "http://", "ws://", 1) + "/boox-neocloud", "@" + cookie, path, "--db", filepath.Join(f.temp, uuid.NewString())}
	if command == "pull" {
		args = append(args, "--continuous-until-idle")
	}
	process := exec.CommandContext(f.ctx, "java", args...)
	process.Dir = clientDir
	process.Env = append(os.Environ(), "LD_LIBRARY_PATH="+filepath.Join(clientDir, "target/native")+":"+os.Getenv("LD_LIBRARY_PATH"))
	if out, err := process.CombinedOutput(); err != nil {
		t.Fatalf("CBL %s: %v\n%s", command, err, out)
	}
}

func (f *syncFixture) push(t *testing.T, device syncTablet, docs any) {
	t.Helper()
	path := filepath.Join(f.temp, uuid.NewString()+".json")
	writeSyncJSON(t, path, docs)
	f.cbl(t, "push", device, path)
}

func (f *syncFixture) pull(t *testing.T, device syncTablet) []map[string]any {
	t.Helper()
	path := filepath.Join(f.temp, uuid.NewString()+".json")
	f.cbl(t, "pull", device, path)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var docs []map[string]any
	if err := json.Unmarshal(raw, &docs); err != nil {
		t.Fatal(err)
	}
	return docs
}

// split counts pulled documents and translation engines, all of which must
// belong to the device's user.
func split(t *testing.T, docs []map[string]any, device syncTablet) (own, engines int) {
	t.Helper()
	for _, doc := range docs {
		raw, _ := json.Marshal(doc)
		if !strings.Contains(string(raw), device.UID+"-") {
			t.Errorf("document of another user: %s", raw)
		}
		if strings.Contains(string(raw), `"configType":"translate"`) {
			engines++
		} else {
			own++
		}
	}
	return own, engines
}

func TestSync(t *testing.T) {
	f := startSync(t)
	a, b := f.pair(t, "alice"), f.pair(t, "bob")
	if a.UID == b.UID {
		t.Fatal("users share one BOOX UID")
	}
	var sts struct {
		Data struct{ AccessKeyID, AccessKeySecret, SecurityToken string }
	}
	f.requestJSON(t, http.DefaultClient, "GET", "/api/1/config/stss", a.Token, nil, &sts)
	key := a.UID + "/reader/fixture/resource/data/synthetic.txt"
	for _, operation := range []struct{ method, key, body string }{
		{"PUT", key, "synthetic object"}, {"GET", key, ""}, {"GET", "", ""},
	} {
		request, err := http.NewRequestWithContext(f.ctx, operation.method, f.Base+"/"+operation.key, strings.NewReader(operation.body))
		if err != nil {
			t.Fatal(err)
		}
		date, contentType := time.Now().UTC().Format(http.TimeFormat), ""
		if operation.method == "PUT" {
			contentType = "application/octet-stream"
			request.Header.Set("Content-Type", contentType)
		}
		request.Header.Set("Date", date)
		request.Header.Set("X-Oss-Security-Token", sts.Data.SecurityToken)
		canonical := operation.method + "\n\n" + contentType + "\n" + date + "\nx-oss-security-token:" + sts.Data.SecurityToken + "\n/ps-" + a.UID + "/" + operation.key
		signature := hmac.New(sha1.New, []byte(sts.Data.AccessKeySecret))
		signature.Write([]byte(canonical))
		request.Header.Set("Authorization", "OSS "+sts.Data.AccessKeyID+":"+base64.StdEncoding.EncodeToString(signature.Sum(nil)))
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != 200 {
			t.Fatalf("OSS %s %s HTTP %d: %v", operation.method, operation.key, response.StatusCode, err)
		}
		if operation.method == "GET" && operation.key != "" && string(raw) != "synthetic object" {
			t.Fatalf("OSS downloaded different bytes: %q", raw)
		}
		if operation.key == "" && !strings.Contains(string(raw), key) {
			t.Fatal("OSS listing omitted the uploaded object")
		}
	}
	f.push(t, a, []any{
		map[string]any{"id": "synthetic-note", "body": map[string]any{"user": a.UID, "dbId": a.UID + "-NOTE_TREE", "title": "Synthetic notebook", "type": 1}},
		map[string]any{"id": "synthetic-book", "body": map[string]any{"user": a.UID, "dbId": a.UID + "-READER_LIBRARY", "title": "Synthetic book"}},
	})
	// Each tablet also gets its own two translation engines, sent at sign-in.
	if own, engines := split(t, f.pull(t, a), a); own != 2 || engines != 2 {
		t.Fatalf("Alice pulled %d documents and %d engines, want 2 and 2", own, engines)
	}
	if own, engines := split(t, f.pull(t, b), b); own != 0 || engines != 2 {
		t.Fatalf("Bob pulled %d documents and %d engines, want 0 and 2", own, engines)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		var count int
		if err := f.DB.QueryRow(`SELECT COUNT(*) FROM docs WHERE user_id = ? AND doc_id IN ('synthetic-note','synthetic-book')`, a.UserID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("journal ingested %d documents, want 2", count)
		}
		select {
		case <-f.ctx.Done():
			t.Fatal(f.ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	var leaked int
	if err := f.DB.QueryRow(`SELECT COUNT(*) FROM docs WHERE user_id = ? AND body NOT LIKE '%"configType":"translate"%'`, b.UserID).Scan(&leaked); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatalf("journal leaked %d documents to Bob", leaked)
	}
}
