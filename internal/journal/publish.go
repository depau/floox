// Derived from Aragonite Alexandria Server internal/boox/{journal,publication,book_upload}.go, Apache-2.0.
package journal

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/depau/floox/internal/gateway"
)

// Revisions stores documents in place of Sync Gateway; the replicator
// (milestone 11) provides it. Current returns the live document with _id
// and _rev, or nil when missing or deleted; Put writes doc (with the parent
// _rev for an update) as a new revision and returns its rev.
type Revisions interface {
	Current(ctx context.Context, userID, docID string) (map[string]any, error)
	Put(ctx context.Context, userID string, doc map[string]any) (string, error)
}

// UseRevisions makes Publish write through r instead of Sync Gateway.
func (j *Journal) UseRevisions(r Revisions) { j.revs = r }

// Publish writes a server-side document through the Sync Gateway admin
// API under the given Floox user, on the user's channel and the channels of
// each named database scope: scopes is a list of dbId suffixes such as
// "READER_LIBRARY" or "MESSAGE", granting "<uid>" and "<uid>-<scope>"
// exactly as the tablet's own writes do (Alexandria's publication.go
// channel scheme). The channel list is derived from the user; the sync
// function rejects client-supplied channels, so body["channels"] is never
// set.
//
// The document is written with upsert semantics: an existing document is
// read, the caller's body merged over it (caller keys win), and updated
// with its current rev; a missing document is created. docID is forced as
// _id, "user" and "dbId" are set from the arguments when absent, and
// "updatedAt" is refreshed. The new rev is returned; the projection is
// ingested immediately, not left for the next feed poll. With Revisions in
// use (UseRevisions) the document is written there instead of the gateway.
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

	var existing map[string]any
	if j.revs != nil {
		existing, err = j.revs.Current(ctx, userID, docID)
	} else {
		err = j.gw.Request(ctx, "GET", "/"+url.PathEscape(docID), nil, &existing)
	}
	switch {
	case err == nil && existing == nil:
	case err == nil:
		if rev, ok := existing["_rev"].(string); ok && rev != "" {
			doc["_rev"] = rev
		}
		for k, v := range existing {
			if _, overridden := doc[k]; !overridden {
				doc[k] = v
			}
		}
	default:
		var status gateway.UpstreamError
		if !errors.As(err, &status) || status.Status != 404 {
			return "", err
		}
	}
	doc["_id"] = docID
	doc["user"] = uid
	doc["dbId"] = uid + "-" + scope
	doc["updatedAt"] = strconv.FormatInt(time.Now().UnixMilli(), 10)

	var ack struct {
		Rev string `json:"rev"`
	}
	if j.revs != nil {
		ack.Rev, err = j.revs.Put(ctx, userID, doc)
	} else {
		err = j.gw.Request(ctx, "PUT", "/"+url.PathEscape(docID), doc, &ack)
	}
	if err != nil {
		return "", err
	}
	if ack.Rev == "" {
		return "", errors.New("journal: gateway accepted without a rev")
	}
	if err := j.Ingest(ctx, userID, Doc{DocID: docID, Body: mustMarshal(doc), Rev: ack.Rev}); err != nil {
		return ack.Rev, err
	}
	return ack.Rev, nil
}
