package device

import (
	"context"
	"fmt"

	"github.com/depau/floox/internal/journal"
	"github.com/uptrace/bun"
)

// uidColumns are the columns that can hold a user's native UID: in document ids
// and bodies, object keys and database names. Every table has a user_id.
var uidColumns = map[string][]string{
	"docs":           {"doc_id", "db_id", "parent", "path", "body"},
	"revs":           {"doc_id", "body"},
	"objects":        {"native_key"},
	"external_books": {"doc_id", "oss_key"},
	"extras_assets":  {"oss_key"},
	"share_links":    {"native_key"},
	"reading_events": {"doc_id"},
}

// adoptUID moves the user's whole library from the native UID it has to the one
// the tablet's notebooks belong to: BOOX shows only the signed-in UID's notes.
// The first tablet decides, so it needs no other tablet using the old UID.
func adoptUID(ctx context.Context, tx bun.Tx, userID, old, uid, nativeDeviceID string) error {
	others, err := tx.NewSelect().Model((*Device)(nil)).
		Where("user_id = ? AND identity_hint <> ?", userID, TokenHash(nativeDeviceID)).Exists(ctx)
	if err != nil {
		return err
	}
	if others {
		return errIdentityMismatch
	}
	owner, err := uidOwner(ctx, tx, uid)
	if err != nil {
		return err
	}
	if owner != "" {
		return errUIDTaken
	}
	if _, err = tx.NewUpdate().Model((*userRow)(nil)).Set("boox_uid = ?", uid).Where("id = ?", userID).Exec(ctx); err != nil {
		return err
	}
	// A UID is 24 random hex digits, so plain replacement only hits the UID.
	const swap = "replace(replace(?, ?, ?), ?, ?)"
	args := func(column string) []any {
		return []any{bun.Ident(column), bun.Ident(column), old, uid, journal.ClusterLang(old), journal.ClusterLang(uid)}
	}
	for table, columns := range uidColumns {
		q := tx.NewUpdate().TableExpr("?", bun.Ident(table)).Where("user_id = ?", userID)
		for _, column := range columns {
			q = q.Set("? = "+swap, args(column)...)
		}
		if _, err = q.Exec(ctx); err != nil {
			return fmt.Errorf("device: moving %s to the tablet's account: %w", table, err)
		}
	}
	q := tx.NewUpdate().TableExpr("extras_backup_files").
		Where("backup_id IN (SELECT id FROM extras_backups WHERE user_id = ?)", userID)
	for _, column := range []string{"oss_key", "url"} {
		q = q.Set("? = "+swap, args(column)...)
	}
	_, err = q.Exec(ctx)
	return err
}
