package blob

import (
	"context"
	"errors"
	"io"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3Config names one S3-compatible bucket. Prefix is prepended to every
// key, so several Floox instances can share a bucket.
type S3Config struct {
	Endpoint        string // host[:port], without scheme
	Secure          bool   // endpoint speaks https
	AccessKeyID     string
	SecretAccessKey string
	Region          string
	Bucket          string
	BucketLookupDNS bool // virtual-host style; path style when false
	Prefix          string
}

// NewS3 returns a Store backed by an S3-compatible bucket.
func NewS3(cfg S3Config) (Store, error) {
	opts := minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		Secure: cfg.Secure,
		Region: cfg.Region,
	}
	if cfg.BucketLookupDNS {
		opts.BucketLookup = minio.BucketLookupDNS
	} else {
		opts.BucketLookup = minio.BucketLookupPath
	}
	client, err := minio.New(cfg.Endpoint, &opts)
	if err != nil {
		return nil, err
	}
	if cfg.Prefix != "" && !ValidKey(cfg.Prefix) {
		return nil, errInvalidKey(cfg.Prefix)
	}
	return &s3Store{client: client, cfg: cfg}, nil
}

func (c S3Config) full(key string) (string, error) {
	if !ValidKey(key) {
		return "", errInvalidKey(key)
	}
	if c.Prefix == "" {
		return key, nil
	}
	return path.Join(c.Prefix, key), nil
}

func errInvalidKey(key string) error { return errors.New("blob: invalid key " + key) }

type s3Store struct {
	client *minio.Client
	cfg    S3Config
}

func (s *s3Store) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	full, err := s.cfg.full(key)
	if err != nil {
		return 0, err
	}
	// A known length is one plain PUT. An unknown one goes multipart, and
	// minio-go would size its part buffer for a 5 TiB object without PartSize.
	size := int64(-1)
	if l, ok := r.(interface{ Len() int }); ok {
		size = int64(l.Len())
	}
	info, err := s.client.PutObject(ctx, s.cfg.Bucket, full, r, size, minio.PutObjectOptions{PartSize: 16 << 20})
	return info.Size, err
}

func (s *s3Store) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	full, err := s.cfg.full(key)
	if err != nil {
		return nil, err
	}
	return s.client.GetObject(ctx, s.cfg.Bucket, full, minio.GetObjectOptions{})
}

func (s *s3Store) Stat(ctx context.Context, key string) (int64, error) {
	full, err := s.cfg.full(key)
	if err != nil {
		return 0, err
	}
	info, err := s.client.StatObject(ctx, s.cfg.Bucket, full, minio.StatObjectOptions{})
	if err != nil {
		return 0, err
	}
	return info.Size, nil
}

func (s *s3Store) Delete(ctx context.Context, key string) error {
	full, err := s.cfg.full(key)
	if err != nil {
		return err
	}
	return s.client.RemoveObject(ctx, s.cfg.Bucket, full, minio.RemoveObjectOptions{})
}

func (s *s3Store) List(ctx context.Context, prefix string, fn func(key string, size int64, modTime time.Time) error) error {
	trimmed := strings.TrimSuffix(prefix, "/")
	if trimmed != "" && !ValidKey(trimmed) {
		return errInvalidKey(prefix)
	}
	if s.cfg.Prefix != "" {
		prefix = s.cfg.Prefix + "/" + prefix
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for entry := range s.client.ListObjects(ctx, s.cfg.Bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if entry.Err != nil {
			return entry.Err
		}
		if s.cfg.Prefix != "" {
			if !strings.HasPrefix(entry.Key, s.cfg.Prefix+"/") {
				continue
			}
			entry.Key = strings.TrimPrefix(entry.Key, s.cfg.Prefix+"/")
		}
		if err := fn(entry.Key, entry.Size, entry.LastModified); err != nil {
			return err
		}
	}
	return nil
}

// PresignGet implements Presigner: a URL that fetches one object for ttl,
// with the download headers the requesting handler would have set.
func (s *s3Store) PresignGet(ctx context.Context, key string, ttl time.Duration, contentType, disposition string) (string, error) {
	full, err := s.cfg.full(key)
	if err != nil {
		return "", err
	}
	params := url.Values{}
	if contentType != "" {
		params.Set("response-content-type", contentType)
	}
	if disposition != "" {
		params.Set("response-content-disposition", disposition)
	}
	u, err := s.client.PresignedGetObject(ctx, s.cfg.Bucket, full, ttl, params)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}
