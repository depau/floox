//go:build e2e && sg

package e2e

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/depau/floox/internal/replicator"
	"github.com/depau/floox/test/sg"
)

// TestReplicatorImportGateway seeds the disposable test/sg stack through
// Couchbase Lite, imports it into a fresh Floox database, and checks that a
// pull from Floox matches a pull from Sync Gateway and that the seeding
// client continues against Floox without conflicts.
func TestReplicatorImportGateway(t *testing.T) {
	p := startReplicator(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"FLOOX_TEST_SG_PROJECT=floox-sg-test", "FLOOX_TEST_SG_PASSWORD=flooxtestcb", "FLOOX_TEST_SG_DB=neocloud",
		"FLOOX_TEST_CB_PORT=18095", "FLOOX_TEST_SG_PUBLIC_PORT=14984", "FLOOX_TEST_SG_ADMIN_PORT=14985")
	t.Cleanup(func() {
		ctx, stop := context.WithTimeout(context.Background(), 45*time.Second)
		defer stop()
		down := exec.CommandContext(ctx, "docker", "compose", "-p", "floox-sg-test", "-f", "test/sg/compose.yml", "down", "-v", "--remove-orphans")
		down.Dir, down.Env = root, env
		if out, err := down.CombinedOutput(); err != nil {
			t.Errorf("stack cleanup: %v\n%s", err, out)
		}
	})
	up := exec.CommandContext(p.ctx, "sh", "test/sg/up.sh")
	up.Dir, up.Env = root, env
	if out, err := up.CombinedOutput(); err != nil {
		t.Fatalf("stack setup: %v\n%s", err, out)
	}
	config := replicator.Gateway{AdminURL: "http://127.0.0.1:14985", Username: "Administrator", Password: "flooxtestcb", Database: "neocloud"}

	alice := p.pair(t, "alice")
	session, err := sg.CreateSession(p.ctx, sg.Config{AdminURL: config.AdminURL, Username: config.Username, Password: config.Password, Database: config.Database}, "device-alice", []string{alice.UID})
	if err != nil {
		t.Fatal(err)
	}
	gatewayURL := "ws://127.0.0.1:14984/neocloud"
	sgCookie := "SyncGatewaySession=" + session
	pushSG := func(docs any) {
		t.Helper()
		file := filepath.Join(p.dir, "sg-push.json")
		writeRepJSON(t, file, docs)
		if out, err := runCBL(t, p.ctx, p.dir, gatewayURL, sgCookie, "push", file, "sg-author"); err != nil {
			t.Fatalf("push to gateway: %v\n%s", err, out)
		}
	}
	encoded := base64.StdEncoding.EncodeToString([]byte("synthetic page\x00\xff"))
	note := func(title string) map[string]any {
		return map[string]any{"id": "synthetic-note",
			"body":        map[string]any{"user": alice.UID, "dbId": alice.UID + "-NOTE_TREE", "title": title, "type": 1},
			"attachments": map[string]any{"page": map[string]string{"content_type": "application/octet-stream", "data": encoded}}}
	}
	pushSG([]any{
		note("Synthetic notebook"),
		map[string]any{"id": "synthetic-book", "body": map[string]any{"user": alice.UID, "dbId": alice.UID + "-READER_LIBRARY", "title": "Synthetic book", "modeType": 4}},
		map[string]any{"id": "removed-book", "body": map[string]any{"user": alice.UID, "dbId": alice.UID + "-READER_LIBRARY", "title": "Removed"}},
	})
	pushSG([]any{note("Edited notebook"), map[string]any{"id": "removed-book", "delete": true}})
	want := pullFrom(t, p.ctx, p.dir, gatewayURL, sgCookie, "sg-mirror")

	if n, err := p.rep.Import(p.ctx, config); err != nil || n != 3 {
		t.Fatalf("import wrote %d revisions: %v", n, err)
	}
	if n, err := p.rep.Import(p.ctx, config); err != nil || n != 0 {
		t.Fatalf("rerun wrote %d revisions: %v", n, err)
	}
	got := p.pull(t, alice, "floox-fresh")
	if len(got) != 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("floox pull differs from gateway pull:\nfloox   %+v\ngateway %+v", got, want)
	}
	var deleted bool
	if err := p.db.QueryRowContext(p.ctx, `SELECT deleted FROM docs WHERE user_id = ? AND doc_id = ?`, alice.UserID, "removed-book").Scan(&deleted); err != nil || !deleted {
		t.Fatalf("tombstone not imported: %v", err)
	}

	// The client that wrote to Sync Gateway carries on against Floox: its
	// revisions are known, so its next edit is accepted, not a conflict.
	if docs := p.pull(t, alice, "sg-author"); len(docs) != 2 {
		t.Fatalf("seeding client after switch: %+v", docs)
	}
	if err := p.push(t, alice, "sg-author", []any{note("Edited after import")}); err != nil {
		t.Fatal("edit after import refused")
	}
	if docs := p.pull(t, alice, "floox-fresh"); docs["synthetic-note"].Body["title"] != "Edited after import" {
		t.Fatalf("edit after import did not replicate: %+v", docs["synthetic-note"])
	}
}
