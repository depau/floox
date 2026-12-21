package blob

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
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
