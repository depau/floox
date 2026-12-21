package replicator

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// GCSweep deletes "replicator/<user>/<digest>" attachment blobs that no
// stored revision of that user references any more, and returns how many
// it deleted. Every stored revision counts as a reference, tombstones
// included; superseded ancestors are stored without bodies, so a digest
// reachable only through a revision the replicator no longer serves (or
// whose document was deleted) is unreferenced. Nothing younger than grace
// is swept: attachment bytes are stored before their revision commits.
func (r *Replicator) GCSweep(ctx context.Context, grace time.Duration) (int, error) {
	// Group the blobs by user first, so each user's rev bodies are scanned
	// once, and only when that user has something stale to check.
	blobs := map[string][]struct {
		key     string
		modTime time.Time
	}{}
	err := r.blobs.List(ctx, "replicator/", func(key string, _ int64, modTime time.Time) error {
		user, enc, ok := strings.Cut(strings.TrimPrefix(key, "replicator/"), "/")
		if !ok || user == "" {
			return nil // not a per-user attachment blob; leave it alone
		}
		if digest, err := base64.RawURLEncoding.DecodeString(enc); err != nil || len(digest) == 0 {
			return nil
		}
		blobs[user] = append(blobs[user], struct {
			key     string
			modTime time.Time
		}{key, modTime})
		return nil
	})
	if err != nil {
		return 0, err
	}
	deleted := 0
	for user, keys := range blobs {
		var stale []string
		for _, k := range keys {
			if time.Since(k.modTime) >= grace {
				stale = append(stale, k.key)
			}
		}
		if len(stale) == 0 {
			continue
		}
		refs := map[string]bool{}
		rows, err := r.db.QueryContext(ctx, `SELECT body FROM revs WHERE user_id = ? AND seq > 0 AND body IS NOT NULL`, user)
		if err != nil {
			return deleted, err
		}
		for rows.Next() {
			var body string
			if err := rows.Scan(&body); err != nil {
				rows.Close()
				return deleted, err
			}
			var doc map[string]json.RawMessage
			if json.Unmarshal([]byte(body), &doc) != nil {
				continue
			}
			for _, digest := range digests(doc) {
				refs[digest] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return deleted, err
		}
		rows.Close()
		prefix := "replicator/" + user + "/"
		for _, key := range stale {
			digest, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(key, prefix))
			if refs[string(digest)] {
				continue
			}
			// ponytail: check-then-delete races a replication storing the
			// same attachment; refcount blobs if a sweep ever runs under
			// sustained load.
			if err := r.blobs.Delete(ctx, key); err != nil {
				return deleted, err
			}
			deleted++
		}
	}
	return deleted, nil
}
