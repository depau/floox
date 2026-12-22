//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/notes"
	"github.com/depau/floox/internal/page/fixturegen"
	"github.com/depau/floox/internal/web"
)

// An editable copy reaches the recipient's tablet as a notebook of their own.
func TestSentNotebookReachesTablet(t *testing.T) {
	p := startReplicator(t)
	alice, bob := p.pair(t, "alice"), p.pair(t, "bob")
	devices := p.server.Config.Handler.(*device.Service)
	service := notes.Register(&web.Server{DB: p.db, Mux: http.NewServeMux()}, p.journal, devices, blob.NewLocal(filepath.Join(p.dir, "blobs")), p.dir)
	defer service.Close()

	f := fixturegen.Notebook(5, 1)
	var body map[string]any
	if err := json.Unmarshal(f.Metadata, &body); err != nil {
		t.Fatal(err)
	}
	id := body["uniqueId"].(string)
	for key, raw := range f.Assets {
		if err := devices.PutObject(p.ctx, alice.UserID, alice.UID+"/note/"+id+"/"+key, "", raw); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.journal.Publish(p.ctx, alice.UserID, id, body, "NOTE_TREE"); err != nil {
		t.Fatal(err)
	}
	if docs := p.pull(t, bob, "bob"); len(docs) != 0 {
		t.Fatalf("before sending: %+v", docs)
	}
	if err := service.SendCopy(p.ctx, alice.UserID, bob.UserID, id); err != nil {
		t.Fatal(err)
	}

	docs := p.pull(t, bob, "bob")
	if note := docs[id].Body; note["user"] != bob.UID || note["dbId"] != bob.UID+"-NOTE_TREE" || note["uniqueId"] != id || note["title"] != f.Title {
		t.Fatalf("record: %+v", note)
	}
	commits, messages := 0, 0
	for _, d := range docs {
		if d.Body["documentUniqueId"] == id && d.Body["commitType"] == 1.0 {
			commits++
		}
		if d.Body["replicatorName"] == "NOTE_TREE" {
			messages++
		}
	}
	if len(docs) != 3 || commits != 1 || messages != 1 {
		t.Fatalf("got %d documents, %d commits and %d messages", len(docs), commits, messages)
	}

	// Its edits go to the recipient's copy only.
	note := docs[id].Body
	note["title"] = "Bob's notebook"
	if err := p.push(t, bob, "bob", []any{map[string]any{"id": id, "body": note}}); err != nil {
		t.Fatal("push failed")
	}
	for user, want := range map[string]string{alice.UserID: f.Title, bob.UserID: "Bob's notebook"} {
		var title string
		if err := p.db.QueryRowContext(p.ctx, `SELECT title FROM docs WHERE user_id = ? AND doc_id = ?`, user, id).Scan(&title); err != nil || title != want {
			t.Fatalf("title %q, want %q: %v", title, want, err)
		}
	}
}
