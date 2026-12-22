package auth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/depau/floox/internal/blob"
	"github.com/uptrace/bun"
)

// LastAdmin reports whether u is the only admin.
func LastAdmin(ctx context.Context, db bun.IDB, u *User) (bool, error) {
	if !u.IsAdmin {
		return false, nil
	}
	other, err := db.NewSelect().Model((*User)(nil)).Where("is_admin = TRUE AND id <> ?", u.ID).Exists(ctx)
	return !other, err
}

// Purge deletes the account with every row it owns, its replicator
// attachments, rendered pages and previews, and its dex password entry when dex is
// set. Content-addressed "boox/<sha256>" blobs may be shared with other
// accounts: dropping the account's objects rows leaves them to the device GC.
func Purge(ctx context.Context, db *bun.DB, blobs blob.Store, dataDir string, dex *Dex, u *User) error {
	if dex != nil {
		if err := dex.DeletePassword(ctx, u.Email); err != nil {
			return err
		}
	}
	// Every other per-user table cascades from users.
	err := db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		for _, q := range []string{"DELETE FROM objects WHERE user_id = ?", "DELETE FROM store_entries WHERE owner_id = ?",
			// Cached feeds of the user's own sources, fetched with their credentials.
			"DELETE FROM opds_cache WHERE scope IN (SELECT id FROM sources WHERE user_id = ?)",
			"DELETE FROM users WHERE id = ?"} {
			if _, err := tx.ExecContext(ctx, q, u.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	err = blobs.List(ctx, "replicator/"+u.ID+"/", func(key string, _ int64, _ time.Time) error {
		return blobs.Delete(ctx, key)
	})
	return errors.Join(err, os.RemoveAll(filepath.Join(dataDir, "cache", "pages", u.ID)),
		os.RemoveAll(filepath.Join(dataDir, "cache", "thumbs", u.ID)))
}
