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
	j := journal.New(db, nil)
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
