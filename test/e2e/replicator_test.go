//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/replicator"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

// repPeer is Floox's tablet API with the replicator, in-process on a fresh
// database; no Sync Gateway is involved.
type repPeer struct {
	ctx     context.Context
	db      *bun.DB
	journal *journal.Journal
	rep     *replicator.Replicator
	server  *httptest.Server
	dir     string
	since   *sinceLog
}

type repTablet struct{ UserID, UID, Cookie, Companion string }

type repDoc struct {
	ID          string         `json:"id"`
	Body        map[string]any `json:"body"`
	Attachments map[string]struct {
		ContentType string `json:"content_type"`
		Data        string `json:"data"`
	} `json:"attachments"`
}

// sinceLog records the since of every subChanges the replicator serves.
type sinceLog struct {
	mu     sync.Mutex
	values []int64
}

func (l *sinceLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *sinceLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "replicator subChanges" {
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "since" {
				l.mu.Lock()
				l.values = append(l.values, a.Value.Int64())
				l.mu.Unlock()
			}
			return true
		})
	} else if r.Level >= slog.LevelWarn {
		slog.Default().Handler().Handle(context.Background(), r)
	}
	return nil
}
func (l *sinceLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *sinceLog) WithGroup(string) slog.Handler      { return l }
func (l *sinceLog) last() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.values) == 0 {
		return -1
	}
	return l.values[len(l.values)-1]
}

func startReplicator(t *testing.T) *repPeer {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	t.Cleanup(cancel)
	p := &repPeer{ctx: ctx, db: dbtest.Open(t), dir: t.TempDir(), since: &sinceLog{}}
	blobs := blob.NewLocal(filepath.Join(p.dir, "blobs"))
	p.journal = journal.New(p.db)
	p.rep = replicator.New(p.db, blobs, p.journal)
	p.rep.Logger = slog.New(p.since)
	p.journal.UseRevisions(p.rep)
	service := &device.Service{DB: p.db, Objects: blobs, Replicator: p.rep.Serve, CommitNotes: p.journal.CommitNotes, Logger: slog.New(p.since)}
	p.server = httptest.NewServer(service)
	t.Cleanup(p.server.Close)
	service.ClusterConfig = device.ClusterConfig{PublicURL: p.server.URL}
	return p
}

// pair enrolls a synthetic tablet for a new user exactly as PowerSync does
// and returns its replication session cookie.
func (p *repPeer) pair(t *testing.T, name string) repTablet {
	t.Helper()
	user, err := auth.AddUser(p.ctx, p.db, name+"@floox.test", name, false)
	if err != nil {
		t.Fatal(err)
	}
	return p.pairUser(t, user.ID, name)
}

func (p *repPeer) pairUser(t *testing.T, userID, name string) repTablet {
	t.Helper()
	service := p.server.Config.Handler.(*device.Service)
	code, err := service.IssueCode(p.ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	var profile struct {
		UID       string                         `json:"nativeUid"`
		Companion string                         `json:"companionToken"`
		Account   struct{ Account, Code string } `json:"account"`
	}
	p.call(t, "POST", "/api/v1/boox/enroll", nil, map[string]any{
		"code": code, "installationId": uuid.NewString(), "nativeDeviceId": "synthetic-" + name,
		"nativeUid": "", "preserveNativeIdentity": true, "model": "NoteAir2P",
	}, &profile)
	var signedIn struct{ Data struct{ Token string } }
	p.call(t, "POST", "/api/1/users/signin", http.Header{"DeviceUniqueId": {"synthetic-" + name}},
		url.Values{"account": {profile.Account.Account}, "code": {profile.Account.Code}}, &signedIn)
	var session struct {
		Data struct {
			CookieName string `json:"cookie_name"`
			SessionID  string `json:"session_id"`
		}
	}
	p.call(t, "GET", "/api/1/users/syncToken", http.Header{"Authorization": {"Bearer " + signedIn.Data.Token}}, nil, &session)
	if session.Data.SessionID == "" {
		t.Fatal("no replication session")
	}
	return repTablet{UserID: userID, UID: profile.UID, Cookie: session.Data.CookieName + "=" + session.Data.SessionID, Companion: profile.Companion}
}

func (p *repPeer) call(t *testing.T, method, path string, header http.Header, body, out any) {
	t.Helper()
	var reader *bytes.Reader
	contentType := "application/json"
	if form, ok := body.(url.Values); ok {
		reader, contentType = bytes.NewReader([]byte(form.Encode())), "application/x-www-form-urlencoded"
	} else {
		raw, _ := json.Marshal(body)
		if body == nil {
			raw = nil
		}
		reader = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(p.ctx, method, p.server.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	request.Header = header.Clone()
	if request.Header == nil {
		request.Header = http.Header{}
	}
	request.Header.Set("Content-Type", contentType)
	response, err := http.DefaultClient.Do(request)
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

var cblPrepare sync.Once

// runCBL runs test/cbl/Client.java against a ws:// database URL with a
// persistent client database named db under dir.
func runCBL(t *testing.T, ctx context.Context, dir, endpoint, cookie, command, file, db string) ([]byte, error) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	clientDir := filepath.Join(root, "test/cbl")
	cblPrepare.Do(func() {
		prepare := exec.CommandContext(ctx, "sh", "prepare.sh")
		prepare.Dir = clientDir
		if out, err := prepare.CombinedOutput(); err != nil {
			t.Fatalf("CBL setup: %v\n%s", err, out)
		}
	})
	cookieFile := filepath.Join(dir, uuid.NewString()+".cookie")
	if err := os.WriteFile(cookieFile, []byte(cookie), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-cp", "target/dependency/*", "Client.java", command, endpoint, "@" + cookieFile, file, "--db", filepath.Join(dir, "cbl-"+db)}
	if command == "pull" {
		args = append(args, "--continuous-until-idle")
	}
	process := exec.CommandContext(ctx, "java", args...)
	process.Dir = clientDir
	process.Env = append(os.Environ(), "LD_LIBRARY_PATH="+filepath.Join(clientDir, "target/native")+":"+os.Getenv("LD_LIBRARY_PATH"))
	return process.CombinedOutput()
}

func (p *repPeer) endpoint() string {
	return strings.Replace(p.server.URL, "http://", "ws://", 1) + "/boox-neocloud"
}

func (p *repPeer) push(t *testing.T, tablet repTablet, db string, docs any) error {
	t.Helper()
	file := filepath.Join(p.dir, uuid.NewString()+".json")
	writeRepJSON(t, file, docs)
	out, err := runCBL(t, p.ctx, p.dir, p.endpoint(), tablet.Cookie, "push", file, db)
	if err != nil {
		t.Logf("push to %s: %v\n%s", db, err, out)
	}
	return err
}

func (p *repPeer) pull(t *testing.T, tablet repTablet, db string) map[string]repDoc {
	t.Helper()
	return pullFrom(t, p.ctx, p.dir, p.endpoint(), tablet.Cookie, db)
}

func pullFrom(t *testing.T, ctx context.Context, dir, endpoint, cookie, db string) map[string]repDoc {
	t.Helper()
	file := filepath.Join(dir, uuid.NewString()+".json")
	if out, err := runCBL(t, ctx, dir, endpoint, cookie, "pull", file, db); err != nil {
		t.Fatalf("pull into %s: %v\n%s", db, err, out)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var list []repDoc
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	docs := map[string]repDoc{}
	for _, d := range list {
		docs[d.ID] = d
	}
	return docs
}

func writeRepJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

// A second tablet moves its notes into the account: once its records and files
// are here, finishing the move sends the first tablet a commit to pull them by.
func TestMovedNotesReachOtherTablet(t *testing.T) {
	p := startReplicator(t)
	first := p.pair(t, "alice")
	second := p.pairUser(t, first.UserID, "alice-second")
	if err := p.push(t, second, "second", []any{map[string]any{"id": "moved", "body": map[string]any{
		"uniqueId": "moved", "user": second.UID, "dbId": second.UID + "-NOTE_TREE", "title": "Moved",
		"type": "1", "status": "1", // Client.java would push the number as 1.0
	}}}); err != nil {
		t.Fatal("push failed")
	}
	finish := func() (reply struct{ Deleted, Absent, Missing []string }) {
		p.call(t, "POST", "/api/v1/boox/device/notes", http.Header{"Authorization": {"Bearer " + second.Companion}},
			map[string]any{"ids": []string{"moved"}, "files": []string{"moved/shape/a.zip"}, "finish": true}, &reply)
		return reply
	}
	if reply := finish(); len(reply.Deleted)+len(reply.Absent) != 0 || len(reply.Missing) != 1 {
		t.Fatalf("before the upload: %+v", reply)
	}
	if docs := p.pull(t, first, "first"); len(docs) != 1 {
		t.Fatalf("documents before the upload: %+v", docs)
	}
	if err := p.server.Config.Handler.(*device.Service).PutObject(p.ctx, second.UserID, second.UID+"/note/moved/shape/a.zip", "", []byte("synthetic")); err != nil {
		t.Fatal(err)
	}
	if reply := finish(); len(reply.Missing) != 0 {
		t.Fatalf("after the upload: %+v", reply)
	}
	commits, messages := 0, 0
	for _, d := range p.pull(t, first, "first") {
		if d.Body["documentUniqueId"] == "moved" && d.Body["commitType"] == 1.0 {
			commits++
		}
		if d.Body["replicatorName"] == "NOTE_TREE" {
			messages++
		}
	}
	if commits != 1 || messages != 1 {
		t.Fatalf("first tablet got %d commits and %d messages", commits, messages)
	}
}

func TestReplicatorRoundTrip(t *testing.T) {
	p := startReplicator(t)
	a, b := p.pair(t, "alice"), p.pair(t, "bob")
	page := []byte("synthetic page\x00\x01\xff\n")
	encoded := base64.StdEncoding.EncodeToString(page)
	note := func(title string) map[string]any {
		return map[string]any{"id": "synthetic-note",
			"body":        map[string]any{"user": a.UID, "dbId": a.UID + "-NOTE_TREE", "title": title, "type": 1},
			"attachments": map[string]any{"page": map[string]string{"content_type": "application/octet-stream", "data": encoded}}}
	}
	book := map[string]any{"id": "synthetic-book", "body": map[string]any{"user": a.UID, "dbId": a.UID + "-READER_LIBRARY", "title": "Synthetic book", "modeType": 4}}

	// Push with an attachment, then a second client of the same user pulls it.
	if err := p.push(t, a, "author", []any{note("Synthetic notebook"), book}); err != nil {
		t.Fatal("push failed")
	}
	docs := p.pull(t, a, "mirror")
	if len(docs) != 2 || docs["synthetic-note"].Body["title"] != "Synthetic notebook" {
		t.Fatalf("mirror documents: %+v", docs)
	}
	got, err := base64.StdEncoding.DecodeString(docs["synthetic-note"].Attachments["page"].Data)
	if err != nil || !bytes.Equal(got, page) || docs["synthetic-note"].Attachments["page"].ContentType != "application/octet-stream" {
		t.Fatalf("attachment differs: %v", err)
	}
	var title string
	if err := p.db.QueryRowContext(p.ctx, `SELECT title FROM docs WHERE user_id = ? AND doc_id = ?`, a.UserID, "synthetic-book").Scan(&title); err != nil || title != "Synthetic book" {
		t.Fatalf("journal projection: %q %v", title, err)
	}

	// Another user sees nothing and cannot write into Alice's library.
	if docs := p.pull(t, b, "bob"); len(docs) != 0 {
		t.Fatalf("bob saw %d documents", len(docs))
	}
	if err := p.push(t, b, "bob", []any{map[string]any{"id": "forged", "body": note("x")["body"]}}); err == nil {
		t.Fatal("cross-user push succeeded")
	}

	// A server-side publication reaches the client, which resumes from its
	// checkpoint instead of starting over.
	if _, err := p.journal.Publish(p.ctx, a.UserID, "server-message", map[string]any{"msgType": 4}, "MESSAGE"); err != nil {
		t.Fatal(err)
	}
	docs = p.pull(t, a, "mirror")
	if len(docs) != 3 || docs["server-message"].Body["dbId"] != a.UID+"-MESSAGE" {
		t.Fatalf("mirror after publish: %+v", docs)
	}
	if p.since.last() <= 0 {
		t.Fatalf("pull did not resume from a checkpoint (since %d)", p.since.last())
	}

	// Conflict: both clients edit the same revision. The second push is
	// refused; after pulling, the clients resolve and converge.
	if err := p.push(t, a, "mirror", []any{note("Edited on mirror")}); err != nil {
		t.Fatal("mirror edit failed")
	}
	if err := p.push(t, a, "author", []any{note("Edited on author")}); err == nil {
		t.Fatal("conflicting push was accepted")
	}
	p.pull(t, a, "author")
	if err := p.push(t, a, "author", []any{}); err != nil {
		t.Fatal("author push after resolution failed")
	}
	author, mirror := p.pull(t, a, "author"), p.pull(t, a, "mirror")
	resolved := author["synthetic-note"].Body["title"]
	if resolved != mirror["synthetic-note"].Body["title"] || resolved != "Edited on mirror" && resolved != "Edited on author" {
		t.Fatalf("clients did not converge: author %v, mirror %v", resolved, mirror["synthetic-note"].Body["title"])
	}

	// Deletion converges and reaches the journal.
	if err := p.push(t, a, "mirror", []any{map[string]any{"id": "synthetic-note", "delete": true}}); err != nil {
		t.Fatal("delete push failed")
	}
	if docs := p.pull(t, a, "author"); len(docs) != 2 || docs["synthetic-note"].ID != "" {
		t.Fatalf("deletion did not converge: %+v", docs)
	}
	var deleted bool
	if err := p.db.QueryRowContext(p.ctx, `SELECT deleted FROM docs WHERE user_id = ? AND doc_id = ?`, a.UserID, "synthetic-note").Scan(&deleted); err != nil || !deleted {
		t.Fatalf("journal missed the deletion: %v", err)
	}
	// Bob's own client keeps its refused local document; a fresh one is empty.
	if docs := p.pull(t, b, "bob-fresh"); len(docs) != 0 {
		t.Fatalf("bob saw %d documents", len(docs))
	}
}
