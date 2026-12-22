package replicator

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/journal"
)

func TestRevisionRules(t *testing.T) {
	ctx := context.Background()
	db := dbtest.Open(t)
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id, email, name, is_admin, boox_uid, created_at, updated_at) VALUES ('u1', 'a@floox.test', 'A', FALSE, 'uida', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	j := journal.New(db)
	r := New(db, blob.NewLocal(t.TempDir()), j)
	j.UseRevisions(r)

	// Server publications build a linear history the client can extend.
	rev1, err := j.Publish(ctx, "u1", "d", map[string]any{"title": "one"}, "MESSAGE")
	if err != nil {
		t.Fatal(err)
	}
	rev2, err := j.Publish(ctx, "u1", "d", map[string]any{"title": "two"}, "MESSAGE")
	if err != nil || generation(rev2) != 2 {
		t.Fatalf("second publish %q: %v", rev2, err)
	}
	if h, _ := r.history(ctx, "u1", "d", rev2, maxHistory, nil); !reflect.DeepEqual(h, []string{rev1}) {
		t.Fatalf("history %v", h)
	}
	// A client revision from a stale parent conflicts; from the current one it wins.
	if _, err := r.put(ctx, "u1", "d", "3-aa", []string{"2-stale", rev1}, false, []byte(`{}`)); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale parent: %v", err)
	}
	if stored, err := r.put(ctx, "u1", "d", "3-bb", []string{rev2, rev1}, false, []byte(`{}`)); err != nil || !stored {
		t.Fatalf("current parent: %v", err)
	}
	if stored, err := r.put(ctx, "u1", "d", "3-bb", []string{rev2, rev1}, false, []byte(`{}`)); err != nil || stored {
		t.Fatalf("known revision must be a no-op: %v", err)
	}
	// A tombstone may be recreated from scratch; a stale Put cannot overwrite.
	if _, err := r.put(ctx, "u1", "d", "4-cc", []string{"3-bb"}, true, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.put(ctx, "u1", "d", "1-dd", nil, false, []byte(`{}`)); err != nil {
		t.Fatalf("recreate after delete: %v", err)
	}
	if _, err := r.Put(ctx, "u1", map[string]any{"_id": "d", "title": "x"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("Put over a live document without its rev: %v", err)
	}
	rows, err := r.changes(ctx, "u1", 0, 10)
	if err != nil || len(rows) != 1 || rows[0].RevID != "1-dd" || rows[0].DbID != "uida-MESSAGE" {
		t.Fatalf("changes %+v: %v", rows, err)
	}

	// Checkpoints are MVCC: the stored rev must be presented to replace one.
	cp, err := r.setCheckpoint(ctx, "u1", "c", "", []byte(`{"remote":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.setCheckpoint(ctx, "u1", "c", "", []byte(`{}`)); !errors.Is(err, ErrConflict) {
		t.Fatalf("checkpoint overwrite without rev: %v", err)
	}
	if next, err := r.setCheckpoint(ctx, "u1", "c", cp, []byte(`{"remote":2}`)); err != nil || next == cp {
		t.Fatalf("checkpoint update %q: %v", next, err)
	}
}

// A stored revision whose projection was lost reaches the journal later.
func TestReproject(t *testing.T) {
	ctx := t.Context()
	db := dbtest.Open(t)
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id, email, name, is_admin, boox_uid, created_at, updated_at) VALUES ('u1', 'a@floox.test', 'A', FALSE, 'uida', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	j := journal.New(db)
	r := New(db, blob.NewLocal(t.TempDir()), j)
	j.UseRevisions(r)
	note := func(title string) []byte { return []byte(`{"dbId":"uida-NOTE_TREE","type":1,"title":"` + title + `"}`) }
	put := func(doc, rev string, history []string, deleted bool, body []byte, project bool) {
		t.Helper()
		if _, err := r.put(ctx, "u1", doc, rev, history, deleted, body); err != nil {
			t.Fatal(err)
		}
		if project {
			if err := r.ingest(ctx, "u1", doc, rev, deleted, body); err != nil {
				t.Fatal(err)
			}
		}
	}
	put("new", "1-a", nil, false, note("New"), false)
	put("edited", "1-a", nil, false, note("Old"), true)
	put("edited", "2-b", []string{"1-a"}, false, note("Edited"), false)
	put("gone", "1-a", nil, false, note("Gone"), true)
	put("gone", "2-b", []string{"1-a"}, true, nil, false)
	put("fine", "1-a", nil, false, note("Fine"), true)
	if n, err := r.Reproject(ctx); n != 3 || err != nil {
		t.Fatalf("repaired %d: %v", n, err)
	}
	var got []string
	if err := db.NewRaw(`SELECT doc_id || ' ' || rev || ' ' || title || CASE WHEN deleted THEN ' deleted' ELSE '' END FROM docs ORDER BY doc_id`).Scan(ctx, &got); err != nil {
		t.Fatal(err)
	}
	if want := []string{"edited 2-b Edited", "fine 1-a Fine", "gone 2-b Gone deleted", "new 1-a New"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("docs %q", got)
	}
	if n, err := r.Reproject(ctx); n != 0 || err != nil {
		t.Fatalf("second run repaired %d: %v", n, err)
	}
}
