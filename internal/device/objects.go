package device

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"time"
	"unicode/utf8"

	"github.com/depau/floox/internal/blob"
)

// Object describes a user's current native object without exposing its blob key.
type Object struct {
	Key, Version string
	UpdatedAt    int64
}

// List returns objects under a native-key prefix, ordered by key.
func (s *Service) List(ctx context.Context, userID, prefix string) ([]Object, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT native_key, sha256, updated_at FROM objects WHERE user_id = ? AND substr(native_key, 1, ?) = ? ORDER BY native_key`, userID, utf8.RuneCountInString(prefix), prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Object
	for rows.Next() {
		var o Object
		if err := rows.Scan(&o.Key, &o.Version, &o.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// Open reads a native object owned by userID.
func (s *Service) Open(ctx context.Context, userID, key string) (io.ReadCloser, error) {
	var digest string
	err := s.DB.QueryRowContext(ctx, `SELECT sha256 FROM objects WHERE user_id = ? AND native_key = ?`, userID, key).Scan(&digest)
	if errors.Is(err, sql.ErrNoRows) && s.objectSource != nil {
		body, _, _, found, srcErr := s.objectSource(ctx, userID, key)
		if srcErr != nil || found {
			return body, srcErr
		}
	}
	if err != nil {
		return nil, err
	}
	return s.Objects.Open(ctx, objectKey(userID, digest))
}

// OpenVersion reads content by the digest of an objects row the caller has
// already checked belongs to the user.
func (s *Service) OpenVersion(ctx context.Context, userID, digest string) (io.ReadCloser, error) {
	return s.Objects.Open(ctx, objectKey(userID, digest))
}

// Delete removes a user's native object; deleting a missing key is not an error.
func (s *Service) Delete(ctx context.Context, userID, key string) error {
	_, err := s.DB.NewDelete().Model((*objectRow)(nil)).Where("user_id = ? AND native_key = ?", userID, key).Exec(ctx)
	return err
}

// PresignObject returns a short-lived signed URL for a native object's
// content, when the backing store can presign and the object is stored (not
// streamed from a source). ok is false when the caller must proxy the bytes.
func (s *Service) PresignObject(ctx context.Context, userID, key, contentType, disposition string, ttl time.Duration) (url string, ok bool, err error) {
	p, can := s.Objects.(blob.Presigner)
	if !can {
		return "", false, nil
	}
	var digest string
	if err := s.DB.QueryRowContext(ctx, `SELECT sha256 FROM objects WHERE user_id = ? AND native_key = ?`, userID, key).Scan(&digest); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil // streamed objects have no blob to presign
		}
		return "", false, err
	}
	url, err = p.PresignGet(ctx, objectKey(userID, digest), ttl, contentType, disposition)
	return url, err == nil, err
}
