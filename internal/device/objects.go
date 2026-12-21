package device

import (
	"context"
	"io"
	"unicode/utf8"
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
	if err := s.DB.QueryRowContext(ctx, `SELECT sha256 FROM objects WHERE user_id = ? AND native_key = ?`, userID, key).Scan(&digest); err != nil {
		return nil, err
	}
	return s.Objects.Open(ctx, objectKey(userID, digest))
}
