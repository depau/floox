// Package blob stores file content on local disk behind a small interface.
package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Store is the file-content backend. Keys are slash-separated, relative,
// without any ".." element.
type Store interface {
	Put(ctx context.Context, key string, r io.Reader) (int64, error)
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	Stat(ctx context.Context, key string) (int64, error)
	Delete(ctx context.Context, key string) error
	// List calls fn for every object under prefix, in unspecified order.
	List(ctx context.Context, prefix string, fn func(key string, size int64, modTime time.Time) error) error
}

// Presigner is implemented by stores that can hand out short-lived signed
// GET URLs, so downloads can bypass the server.
type Presigner interface {
	// PresignGet returns a URL for one key valid for ttl, with the
	// response-content-type and response-content-disposition query parameters
	// set when given.
	PresignGet(ctx context.Context, key string, ttl time.Duration, contentType, disposition string) (string, error)
}

// NewLocal returns a Store rooted at dir, creating it if needed.
func NewLocal(dir string) Store { return &localStore{root: dir} }

type localStore struct{ root string }

// ValidKey reports whether key names an addressable object: relative,
// already clean, and free of ".." elements.
func ValidKey(key string) bool {
	if key == "" || strings.HasPrefix(key, "/") {
		return false
	}
	if path.Clean(key) != key {
		return false
	}
	for _, part := range strings.Split(key, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func (s *localStore) path(key string) (string, error) {
	if !ValidKey(key) {
		return "", fmt.Errorf("blob: invalid key %q", key)
	}
	return filepath.Join(s.root, filepath.FromSlash(key)), nil
}

func (s *localStore) Put(_ context.Context, key string, r io.Reader) (int64, error) {
	target, err := s.path(key)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".blob-*")
	if err != nil {
		return 0, err
	}
	name := tmp.Name()
	defer os.Remove(name)
	n, err := io.Copy(tmp, r)
	if err != nil {
		tmp.Close()
		return n, err
	}
	if err := tmp.Close(); err != nil {
		return n, err
	}
	if err := os.Rename(name, target); err != nil {
		return n, err
	}
	return n, nil
}

func (s *localStore) Open(_ context.Context, key string) (io.ReadCloser, error) {
	target, err := s.path(key)
	if err != nil {
		return nil, err
	}
	return os.Open(target)
}

func (s *localStore) Stat(_ context.Context, key string) (int64, error) {
	target, err := s.path(key)
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(target)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (s *localStore) Delete(_ context.Context, key string) error {
	target, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// List walks the stored objects under prefix. A trailing slash is allowed.
func (s *localStore) List(_ context.Context, prefix string, fn func(key string, size int64, modTime time.Time) error) error {
	trimmed := strings.TrimSuffix(prefix, "/")
	if trimmed != "" && !ValidKey(trimmed) {
		return fmt.Errorf("blob: invalid prefix %q", prefix)
	}
	root := filepath.Join(s.root, filepath.FromSlash(trimmed))
	return filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && p == root {
				return nil // nothing stored under this prefix
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		key, err := filepath.Rel(s.root, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return fn(filepath.ToSlash(key), info.Size(), info.ModTime())
	})
}
