// Derived from Aragonite Alexandria Server internal/boox/{journal,publication,book_upload}.go, Apache-2.0.
package journal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ClusterLang is the tablet's cluster id for a native UID; ksync matches
// server messages (CLOUD_CONFIG) on it.
func ClusterLang(uid string) string { return "powersync_" + uid[:min(16, len(uid))] }

// Revisions stores replicated documents; the replicator provides it.
// Current returns the live document with _id and _rev, or nil when missing
// or deleted; Put writes doc (with the parent _rev for an update) as a new
// revision and returns its rev.
type Revisions interface {
	Current(ctx context.Context, userID, docID string) (map[string]any, error)
	Put(ctx context.Context, userID string, doc map[string]any) (string, error)
	// Atomically runs fn with a context that makes everything it publishes for
	// the user, and writes through db.Conn, one transaction.
	Atomically(ctx context.Context, userID string, fn func(ctx context.Context) error) error
}

// UseRevisions sets the store Publish writes through.
func (j *Journal) UseRevisions(r Revisions) { j.revs = r }

// Atomically publishes to one user all or nothing: what fn publishes for them
// with its context, and what it writes through db.Conn, reaches the database and
// their tablets only if it returns nil. Other writes in fn deadlock on SQLite.
func (j *Journal) Atomically(ctx context.Context, userID string, fn func(ctx context.Context) error) error {
	return j.revs.Atomically(ctx, userID, fn)
}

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
	now := time.Now().UnixMilli()
	doc["updatedAt"] = now
	if scope == "MESSAGE" {
		doc["clusterLang"] = ClusterLang(uid)
	}

	rev, err := j.put(ctx, userID, docID, doc)
	if err != nil || (scope != "READER_LIBRARY" && scope != "NOTE_TREE") {
		return rev, err
	}
	// ksync syncs a document's data (and finds its cloud file) only after a
	// commit point for it, and starts pulling on a sync message
	// (Alexandria journal.go: record, then commit, then message).
	commitType, parent := 1, docID
	if scope == "READER_LIBRARY" {
		commitType, parent = 4, fmt.Sprint(doc["documentId"])
		if parent == "<nil>" || parent == "" {
			parent = fmt.Sprint(doc["uniqueId"])
		}
	}
	if err = j.putCommit(ctx, userID, uid, scope, commitType, parent); err != nil {
		return rev, err
	}
	return rev, j.putSyncMessage(ctx, userID, uid, scope)
}

// Commit makes the user's tablets look again at a document's files on the
// server, without touching its record.
func (j *Journal) Commit(ctx context.Context, userID, scope, uniqueID string) error {
	uid, err := j.uidForUser(ctx, userID)
	if err == nil {
		commitType := 1
		if scope == "READER_LIBRARY" {
			commitType = 4
		}
		err = j.putCommit(ctx, userID, uid, scope, commitType, uniqueID)
	}
	if err != nil {
		return err
	}
	return j.putSyncMessage(ctx, userID, uid, scope)
}

// putCommit writes a new commit point for a document.
func (j *Journal) putCommit(ctx context.Context, userID, uid, scope string, commitType int, parent string) error {
	id, now := strings.ReplaceAll(uuid.NewString(), "-", ""), time.Now().UnixMilli()
	_, err := j.put(ctx, userID, id, map[string]any{"_id": id, "uniqueId": id, "user": uid, "dbId": uid + "-" + scope,
		"documentUniqueId": parent, "commitType": commitType, "commitStatus": 1, "recordType": 1, "createdAt": now, "updatedAt": now})
	return err
}

// putSyncMessage asks the user's tablets to pull the scope.
func (j *Journal) putSyncMessage(ctx context.Context, userID, uid, scope string) error {
	id, now := uuid.NewString(), time.Now().UnixMilli()
	_, err := j.put(ctx, userID, id, map[string]any{"_id": id, "uniqueId": id, "user": uid, "dbId": uid + "-MESSAGE",
		"msgType": 6, "replicatorName": scope, "syncAt": now, "msgStatus": 0, "clusterLang": ClusterLang(uid), "createdAt": now, "updatedAt": now})
	return err
}

// CommitNotes writes the commit points a tablet normally writes after it
// uploaded a notebook, for uploads where it may not have. notebooks maps each
// ID to the time of its newest file; a notebook with a commit at least that
// new is left alone. Like ksync, it keeps one commit per notebook and updates
// it in place. One sync message follows if anything was written.
func (j *Journal) CommitNotes(ctx context.Context, userID string, notebooks map[string]int64) error {
	uid, err := j.uidForUser(ctx, userID)
	if err != nil {
		return err
	}
	type commit struct {
		id string
		at int64
	}
	commits := map[string]commit{}
	rows, err := j.db.QueryContext(ctx, `SELECT doc_id, body, updated_at FROM docs WHERE user_id = ? AND db_id = ? AND type = '' AND deleted = FALSE`, userID, uid+"-NOTE_TREE")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var c commit
		var raw string
		if err := rows.Scan(&c.id, &raw, &c.at); err != nil {
			return err
		}
		var body map[string]any
		if err := unmarshal([]byte(raw), &body); err != nil {
			return err
		}
		if id := nativeString(body, "documentUniqueId"); nativeString(body, "commitType") == "1" && c.at >= commits[id].at {
			commits[id] = c
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	written := false
	for id, newest := range notebooks {
		old := commits[id]
		if old.id != "" && old.at >= newest {
			continue
		}
		if err = j.renewCommit(ctx, userID, uid, id, old.id); err != nil {
			break
		}
		written = true
	}
	if written {
		// Also after an error: a retry skips the commits already written.
		err = errors.Join(err, j.putSyncMessage(ctx, userID, uid, "NOTE_TREE"))
	}
	return err
}

func (j *Journal) renewCommit(ctx context.Context, userID, uid, notebook, commitID string) error {
	if commitID != "" {
		doc, err := j.revs.Current(ctx, userID, commitID)
		if err != nil {
			return err
		}
		if doc != nil {
			doc["updatedAt"] = time.Now().UnixMilli()
			_, err = j.put(ctx, userID, commitID, doc)
			return err
		}
	}
	return j.putCommit(ctx, userID, uid, "NOTE_TREE", 1, notebook)
}

// put writes one revision and ingests its projection.
func (j *Journal) put(ctx context.Context, userID, docID string, doc map[string]any) (string, error) {
	rev, err := j.revs.Put(ctx, userID, doc)
	if err != nil {
		return "", err
	}
	return rev, j.Ingest(ctx, userID, Doc{DocID: docID, Body: mustMarshal(doc), Rev: rev})
}
