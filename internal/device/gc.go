package device

import (
	"context"
	"time"
)

// GCG grace period: a blob may exist briefly before its objects row is
// committed (PutObject writes the blob first), so nothing younger is swept.
const GCGrace = time.Hour

// GCSweep ends expired shares, then deletes "boox/<sha256>" blobs no objects
// or share_links row references any more
// and "replicator/<user>/<digest>" attachment blobs no stored revision of
// that user references any more, across all users, and returns how many it
// deleted. Older-than-grace only: blob writes happen before their rows, so
// a fresh blob may be unreferenced for a moment.
func (s *Service) GCSweep(ctx context.Context) (int, error) {
	if err := s.sweepShares(ctx); err != nil {
		return 0, err
	}
	deleted := 0
	if s.AttachmentGC != nil {
		n, err := s.AttachmentGC(ctx, GCGrace)
		if err != nil {
			return deleted, err
		}
		deleted += n
	}
	err := s.Objects.List(ctx, "boox/", func(key string, size int64, modTime time.Time) error {
		if len(key) != 5+64 || key[:5] != "boox/" || !isHex(key[5:]) {
			return nil // not a content-addressed object blob
		}
		if time.Since(modTime) < GCGrace {
			return nil
		}
		digest := key[5:]
		// ponytail: check-then-delete races an upload of the same bytes;
		// refcount blobs if a sweep ever runs under sustained load.
		for _, table := range []string{"objects", "share_links"} {
			exists, err := s.DB.NewSelect().Table(table).Where("sha256 = ?", digest).Limit(1).Exists(ctx)
			if err != nil || exists {
				return err
			}
		}
		if err := s.Objects.Delete(ctx, key); err != nil {
			return err
		}
		deleted++
		return nil
	})
	return deleted, err
}

func isHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// StartGC runs GCSweep once shortly after start and then every hour until
// ctx is done. Errors are logged, not fatal.
func (s *Service) StartGC(ctx context.Context) {
	go func() {
		timer := time.NewTimer(5 * time.Minute)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if n, err := s.GCSweep(ctx); err != nil {
				s.logger().Warn("object sweep failed", "error", err)
			} else if n > 0 {
				s.logger().Info("object sweep", "deleted", n)
			}
			timer.Reset(time.Hour)
		}
	}()
}
