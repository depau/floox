package device

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/dbtest"
)

func TestGCSweep(t *testing.T) {
	db := dbtest.Open(t)
	userA, err := auth.AddUser(context.Background(), db, "gc-a@floox.test", "A", false)
	if err != nil {
		t.Fatal(err)
	}
	userB, err := auth.AddUser(context.Background(), db, "gc-b@floox.test", "B", false)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	blobs := blob.NewLocal(dir)
	s := &Service{DB: db, Objects: blobs}
	ctx := context.Background()

	// A referenced blob (user A), a blob referenced by another user (B),
	// an unreferenced old blob, and an unreferenced fresh blob.
	if err := s.PutObject(ctx, userA.ID, "aaaa1111bbbb2222cccc3333/reader/one/book/one.epub", "", []byte("referenced-by-a")); err != nil {
		t.Fatal(err)
	}
	if err := s.PutObject(ctx, userB.ID, "dddd4444eeee5555ffff6666/reader/two/book/two.epub", "", []byte("referenced-by-b")); err != nil {
		t.Fatal(err)
	}
	if err := s.PutObject(ctx, userA.ID, "aaaa1111bbbb2222cccc3333/gone", "", []byte("later-removed")); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, userA.ID, "aaaa1111bbbb2222cccc3333/gone"); err != nil {
		t.Fatal(err)
	}
	freshDigest := hashBytes([]byte("never-referenced-but-fresh"))
	if _, err := blobs.Put(ctx, "boox/"+freshDigest, strings.NewReader("never-referenced-but-fresh")); err != nil {
		t.Fatal(err)
	}

	// Age the removed row's blob past the grace period; the fresh
	// unreferenced blob keeps its real write time.
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "boox", hashBytes([]byte("later-removed"))), old, old); err != nil {
		t.Fatal(err)
	}

	n, err := s.GCSweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("sweep deleted %d blobs, want 1 (the unreferenced old one)", n)
	}
	if _, err := blobs.Stat(ctx, "boox/"+hashBytes([]byte("referenced-by-a"))); err != nil {
		t.Error("referenced blob (owner A) was swept")
	}
	if _, err := blobs.Stat(ctx, "boox/"+hashBytes([]byte("referenced-by-b"))); err != nil {
		t.Error("blob referenced only by another user was swept")
	}
	if _, err := blobs.Stat(ctx, "boox/"+freshDigest); err != nil {
		t.Error("unreferenced fresh blob was swept before the grace period")
	}
	if _, err := blobs.Stat(ctx, "boox/"+hashBytes([]byte("later-removed"))); err == nil {
		t.Error("unreferenced old blob survived the sweep")
	}

	// A second sweep after the grace period removes the now-old fresh blob.
	if err := os.Chtimes(filepath.Join(dir, "boox", freshDigest), old, old); err != nil {
		t.Fatal(err)
	}
	if n, err := s.GCSweep(ctx); err != nil || n != 1 {
		t.Fatalf("second sweep deleted %d blobs (err %v), want 1", n, err)
	}
}
