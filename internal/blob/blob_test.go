package blob

import (
	"context"
	"errors"
	"io"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestLocal(t *testing.T) {
	store := NewLocal(t.TempDir())
	ctx := context.Background()
	for _, key := range []string{"", "/outside", "../outside", "a/../outside", "a//b", "./a", "a/.", "..", "a/../../b"} {
		if ValidKey(key) {
			t.Errorf("valid key %q", key)
		}
		if _, err := store.Put(ctx, key, strings.NewReader("x")); err == nil {
			t.Errorf("Put accepted %q", key)
		}
	}
	if !ValidKey("user/books/file.epub") {
		t.Fatal("valid key rejected")
	}
	size, err := store.Put(ctx, "u/books/file", strings.NewReader("hello"))
	if err != nil || size != 5 {
		t.Fatalf("put %d %v", size, err)
	}
	size, err = store.Stat(ctx, "u/books/file")
	if err != nil || size != 5 {
		t.Fatalf("stat %d %v", size, err)
	}
	reader, err := store.Open(ctx, "u/books/file")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(reader)
	reader.Close()
	if err != nil || string(raw) != "hello" {
		t.Fatalf("open %q %v", raw, err)
	}
	if _, err = store.Put(ctx, "u/books/file", failingReader{}); err == nil {
		t.Fatal("reader failure ignored")
	}
	reader, err = store.Open(ctx, "u/books/file")
	if err != nil {
		t.Fatal(err)
	}
	raw, err = io.ReadAll(reader)
	reader.Close()
	if err != nil || string(raw) != "hello" {
		t.Fatal("failed put replaced existing object")
	}
	if err = store.Delete(ctx, "u/books/file"); err != nil {
		t.Fatal(err)
	}
	if err = store.Delete(ctx, "u/books/file"); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Open(ctx, "u/books/file"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted object: %v", err)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("synthetic failure") }

func TestLocalList(t *testing.T) {
	store := NewLocal(t.TempDir())
	ctx := context.Background()
	for _, key := range []string{"boox/aaa", "boox/bbb", "replicator/u1/x", "other"} {
		if _, err := store.Put(ctx, key, strings.NewReader("data-"+key)); err != nil {
			t.Fatal(err)
		}
	}
	var seen []string
	if err := store.List(ctx, "boox/", func(key string, size int64, modTime time.Time) error {
		if modTime.IsZero() {
			t.Errorf("zero modTime for %s", key)
		}
		if size != int64(len("data-"+key)) {
			t.Errorf("size %d for %s", size, key)
		}
		seen = append(seen, key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(seen)
	if strings.Join(seen, ",") != "boox/aaa,boox/bbb" {
		t.Fatalf("List returned %v", seen)
	}
	if err := store.List(ctx, "missing/", func(string, int64, time.Time) error { return nil }); err != nil {
		t.Fatalf("List of empty prefix: %v", err)
	}
	// A callback error stops the walk and surfaces.
	stop := errors.New("stop")
	if err := store.List(ctx, "boox/", func(string, int64, time.Time) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("callback error lost: %v", err)
	}
	if err := store.List(ctx, "bad/../prefix", func(string, int64, time.Time) error { return nil }); err == nil {
		t.Fatal("invalid prefix accepted")
	}
}
