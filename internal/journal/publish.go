// Derived from Aragonite Alexandria Server internal/boox/{journal,publication,book_upload}.go, Apache-2.0.
package journal

import (
	"context"
	"errors"
	"time"
)

// Revisions stores replicated documents; the replicator provides it.
// Current returns the live document with _id and _rev, or nil when missing
// or deleted; Put writes doc (with the parent _rev for an update) as a new
// revision and returns its rev.
type Revisions interface {
	Current(ctx context.Context, userID, docID string) (map[string]any, error)
	Put(ctx context.Context, userID string, doc map[string]any) (string, error)
}

// UseRevisions sets the store Publish writes through.
func (j *Journal) UseRevisions(r Revisions) { j.revs = r }

// Publish writes a server-side document as a new revision under the given
// Floox user, in the named database scope: scopes[0] is a dbId suffix such
// as "READER_LIBRARY" or "MESSAGE", so the document lands in "<uid>-<scope>"
// exactly as the tablet's own writes do (Alexandria's publication.go scheme).
//
// The document is written with upsert semantics: an existing document is
// read, the caller's body merged over it (caller keys win), and updated
// with its current rev; a missing document is created. docID is forced as
// _id, "user" and "dbId" are set from the arguments, and "updatedAt" is
// refreshed. The new rev is returned and the projection is ingested
// immediately.
func (j *Journal) Publish(ctx context.Context, userID, docID string, body map[string]any, scopes ...string) (string, error) {
	if userID == "" || docID == "" {
		return "", errors.New("journal: user and doc id required")
	}
	uid, err := j.uidForUser(ctx, userID)
	if err != nil {
		return "", err
	}
	scope := ""
	if len(scopes) > 0 {
		scope = scopes[0]
	}
	doc := map[string]any{}
	for k, v := range body {
		doc[k] = v
	}
	existing, err := j.revs.Current(ctx, userID, docID)
	if err != nil {
		return "", err
	}
	if rev, ok := existing["_rev"].(string); ok && rev != "" {
		doc["_rev"] = rev
	}
	for k, v := range existing {
		if _, overridden := doc[k]; !overridden {
			doc[k] = v
		}
	}
	doc["_id"] = docID
	doc["user"] = uid
	doc["dbId"] = uid + "-" + scope
	doc["updatedAt"] = time.Now().UnixMilli()

	rev, err := j.revs.Put(ctx, userID, doc)
	if err != nil {
		return "", err
	}
	return rev, j.Ingest(ctx, userID, Doc{DocID: docID, Body: mustMarshal(doc), Rev: rev})
}
