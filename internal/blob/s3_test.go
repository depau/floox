package blob

import (
	"context"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

func TestNewS3Prefix(t *testing.T) {
	for prefix, ok := range map[string]bool{"": true, "floox": true, "a/b": true, "../up": false, "a//b": false} {
		if _, err := NewS3(S3Config{Endpoint: "127.0.0.1:9", Bucket: "b", Prefix: prefix}); (err == nil) != ok {
			t.Errorf("prefix %q: %v", prefix, err)
		}
	}
}

// TestS3 runs against a real S3-compatible server only when
// FLOOX_TEST_S3_ENDPOINT (host:port, http) and its bucket and keys are set.
func TestS3(t *testing.T) {
	endpoint := os.Getenv("FLOOX_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("FLOOX_TEST_S3_ENDPOINT not set")
	}
	// A unique prefix per run keeps parallel runs and reruns apart.
	prefix := "floox-test-" + uuid.NewString()
	store, err := NewS3(S3Config{
		Endpoint:        endpoint,
		AccessKeyID:     os.Getenv("FLOOX_TEST_S3_ACCESS_KEY"),
		SecretAccessKey: os.Getenv("FLOOX_TEST_S3_SECRET_KEY"),
		Region:          os.Getenv("FLOOX_TEST_S3_REGION"),
		Bucket:          os.Getenv("FLOOX_TEST_S3_BUCKET"),
		Prefix:          prefix,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	client, bucket := store.(*s3Store).client, store.(*s3Store).cfg.Bucket
	if exists, err := client.BucketExists(ctx, bucket); err != nil {
		t.Fatal(err)
	} else if !exists {
		if err := client.MakeBucket(ctx, bucket, minio.MakeBucketOptions{Region: os.Getenv("FLOOX_TEST_S3_REGION")}); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = store.List(ctx, "", func(key string, _ int64, _ time.Time) error { return store.Delete(ctx, key) })
	})

	if _, err := store.Put(ctx, "../escape", strings.NewReader("x")); err == nil {
		t.Fatal("invalid key accepted")
	}
	size, err := store.Put(ctx, "boox/abc", strings.NewReader("hello s3"))
	if err != nil || size != 8 {
		t.Fatalf("put %d %v", size, err)
	}
	// A reader without Len takes the multipart path.
	if size, err := store.Put(ctx, "replicator/u/x", io.LimitReader(strings.NewReader("other"), 100)); err != nil || size != 5 {
		t.Fatalf("unknown-length put %d %v", size, err)
	}
	if size, err = store.Stat(ctx, "boox/abc"); err != nil || size != 8 {
		t.Fatalf("stat %d %v", size, err)
	}
	r, err := store.Open(ctx, "boox/abc")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(r)
	r.Close()
	if err != nil || string(raw) != "hello s3" {
		t.Fatalf("open %q %v", raw, err)
	}

	var keys []string
	if err := store.List(ctx, "boox/", func(key string, size int64, modTime time.Time) error {
		if size != 8 || modTime.IsZero() {
			t.Errorf("%s: size %d modTime %v", key, size, modTime)
		}
		keys = append(keys, key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "boox/abc" {
		t.Fatalf("list %v", keys)
	}
	keys = nil
	if err := store.List(ctx, "", func(key string, _ int64, _ time.Time) error { keys = append(keys, key); return nil }); err != nil {
		t.Fatal(err)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "boox/abc,replicator/u/x" {
		t.Fatalf("list all %v", keys)
	}

	// The presigned URL fetches the bytes with the requested headers,
	// without credentials.
	url, err := store.(Presigner).PresignGet(ctx, "boox/abc", time.Minute, "application/epub+zip", `attachment; filename="a.epub"`)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(raw) != "hello s3" {
		t.Fatalf("presigned GET: %d %q", resp.StatusCode, raw)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/epub+zip" {
		t.Errorf("presigned Content-Type %q", got)
	}
	if got := resp.Header.Get("Content-Disposition"); got != `attachment; filename="a.epub"` {
		t.Errorf("presigned Content-Disposition %q", got)
	}

	if err := store.Delete(ctx, "boox/abc"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stat(ctx, "boox/abc"); err == nil {
		t.Fatal("deleted object still there")
	}
}
