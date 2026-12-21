package replicator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/journal"
)

func openForGC(t *testing.T, users ...string) (*Replicator, string) {
	t.Helper()
	ctx := context.Background()
	db := dbtest.Open(t)
	for _, u := range users {
		if _, err := db.ExecContext(ctx, `INSERT INTO users (id, email, name, is_admin, boox_uid, created_at, updated_at) VALUES `+u); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	r := New(db, blob.NewLocal(dir), journal.New(db))
	return r, dir
}

// age moves a blob's file past the grace period.
func age(t *testing.T, dir, key string) {
	t.Helper()
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, filepath.FromSlash(key)), old, old); err != nil {
		t.Fatal(err)
	}
}

// putBody writes a live first revision carrying body.
func putBody(t *testing.T, r *Replicator, user, docID, body string) string {
	t.Helper()
	rev := "1-" + docID
	if _, err := r.put(context.Background(), user, docID, rev, nil, false, []byte(body)); err != nil {
		t.Fatal(err)
	}
	return rev
}

const attachmentBody = `{"_attachments":{"f":{"digest":"%s","stub":true,"revpos":1}}}`

func TestAttachmentGCSweep(t *testing.T) {
	ctx := context.Background()
	r, dir := openForGC(t,
		`('u1', 'a@floox.test', 'A', FALSE, 'uida', 0, 0)`,
		`('u2', 'b@floox.test', 'B', FALSE, 'uidb', 0, 0)`)
	blobs := r.blobs

	const (
		keep       = "sha1-KEEP"  // named by u1's current revision
		superseded = "sha1-OLD"   // named only by a revision whose body is gone
		fresh      = "sha1-FRESH" // unreferenced and younger than grace
		shared     = "sha1-BOTH"  // named by u2's current revision
	)

	// Referenced by the current revision: stays.
	putBody(t, r, "u1", "live", strings.Replace(attachmentBody, "%s", keep, 1))
	// The first revision named another attachment; the second is stored
	// with its own body, and the ancestor's body is dropped, so the old
	// digest is no longer referenced by any stored revision.
	rev := putBody(t, r, "u1", "edited", strings.Replace(attachmentBody, "%s", superseded, 1))
	if _, err := r.put(ctx, "u1", "edited", "2-new", []string{rev}, false, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	// The same digest stored under both users: u2's is referenced by its
	// current revision, u1's copy is not and must go.
	putBody(t, r, "u2", "live", strings.Replace(attachmentBody, "%s", shared, 1))

	for _, d := range []string{keep, superseded, fresh, shared} {
		if _, err := blobs.Put(ctx, blobKey("u1", d), strings.NewReader("bytes")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := blobs.Put(ctx, blobKey("u2", shared), strings.NewReader("bytes")); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{keep, superseded, shared} {
		age(t, dir, blobKey("u1", d))
	}
	age(t, dir, blobKey("u2", shared))

	n, err := r.GCSweep(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("sweep deleted %d blobs, want 2 (superseded-only and u1's unreferenced copy of the shared digest)", n)
	}
	for _, d := range []string{keep, fresh} {
		if _, err := blobs.Stat(ctx, blobKey("u1", d)); err != nil {
			t.Errorf("u1 blob %s should remain: %v", d, err)
		}
	}
	if _, err := blobs.Stat(ctx, blobKey("u2", shared)); err != nil {
		t.Errorf("u2's referenced copy of the shared digest was swept: %v", err)
	}
	if _, err := blobs.Stat(ctx, blobKey("u1", superseded)); err == nil {
		t.Error("blob referenced only by a superseded revision survived")
	}
	if _, err := blobs.Stat(ctx, blobKey("u1", shared)); err == nil {
		t.Error("another user's reference protected u1's unreferenced copy")
	}
}

func TestAttachmentGCSweepTombstone(t *testing.T) {
	ctx := context.Background()
	r, dir := openForGC(t, `('u1', 'a@floox.test', 'A', FALSE, 'uida', 0, 0)`)
	blobs := r.blobs

	// A deleted document's tombstone keeps its body, so its attachment
	// stays referenced while the tombstone is the current revision.
	const dead = "sha1-DEAD"
	rev := putBody(t, r, "u1", "d", strings.Replace(attachmentBody, "%s", dead, 1))
	if _, err := r.put(ctx, "u1", "d", "2-gone", []string{rev}, true,
		[]byte(strings.Replace(attachmentBody, "%s", dead, 1))); err != nil {
		t.Fatal(err)
	}
	key := blobKey("u1", dead)
	if _, err := blobs.Put(ctx, key, strings.NewReader("bytes")); err != nil {
		t.Fatal(err)
	}
	age(t, dir, key)
	if n, err := r.GCSweep(ctx, time.Hour); err != nil || n != 0 {
		t.Fatalf("tombstone-referenced attachment swept: %d (err %v)", n, err)
	}
	if _, err := blobs.Stat(ctx, key); err != nil {
		t.Fatalf("tombstone-referenced attachment deleted: %v", err)
	}

	// Recreating the document from scratch drops the tombstone's body, so
	// the attachment is no longer referenced by anything stored.
	if _, err := r.put(ctx, "u1", "d", "1-new", nil, false, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if n, err := r.GCSweep(ctx, time.Hour); err != nil || n != 1 {
		t.Fatalf("sweep after purge deleted %d (err %v), want 1", n, err)
	}
	if _, err := blobs.Stat(ctx, key); err == nil {
		t.Error("attachment of a purged document survived")
	}
}

