// Package replicator is a passive Couchbase Lite replication peer. It speaks
// the BLIP replication protocol (CBMobile_3 and CBMobile_2, default
// collection only, conflict-free like Sync Gateway) to tablets in place of
// Sync Gateway. Revision trees live in revs, checkpoints in checkpoints and
// attachments in the blob store, per user. Every accepted revision is
// projected through journal.Ingest.
//
// Protocol reference: the Couchbase Lite Core "Replication Protocol" and
// "BLIP Protocol" documents; framing is github.com/couchbase/go-blip pinned
// to its last Apache-2.0 commit.
package replicator

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/db"
	"github.com/depau/floox/internal/journal"
	"github.com/uptrace/bun"
)

// ErrConflict reports a revision whose history does not contain the
// document's current revision.
var ErrConflict = errors.New("replicator: conflict")

// maxHistory bounds the revision history kept and sent per revision.
const maxHistory = 20

type Replicator struct {
	db      *bun.DB
	blobs   blob.Store
	journal *journal.Journal
	Logger  *slog.Logger

	// ponytail: one writer lock for every user; per-user locks if write
	// throughput ever matters (Floox runs a single replica).
	mu   sync.Mutex
	subs map[string]map[chan struct{}]struct{}
}

// New builds a replicator over the database, the blob store holding
// attachments and the journal every accepted revision is ingested into.
func New(db *bun.DB, blobs blob.Store, j *journal.Journal) *Replicator {
	return &Replicator{db: db, blobs: blobs, journal: j, Logger: slog.Default(), subs: map[string]map[chan struct{}]struct{}{}}
}

// revision is one stored revision; Body is nil for superseded ancestors.
type revision struct {
	DocID, RevID string
	Deleted      bool
	Body         []byte
	Seq          int64
}

func (r *Replicator) current(ctx context.Context, db bun.IDB, userID, docID string) (revision, bool, error) {
	v := revision{DocID: docID}
	var body sql.NullString
	err := db.QueryRowContext(ctx, `SELECT rev_id, deleted, body, seq FROM revs WHERE user_id = ? AND doc_id = ? AND seq > 0`,
		userID, docID).Scan(&v.RevID, &v.Deleted, &body, &v.Seq)
	if errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	}
	v.Body = []byte(body.String)
	return v, err == nil, err
}

// known reports whether revID is stored for the document, current or not.
func (r *Replicator) known(ctx context.Context, userID, docID, revID string) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM revs WHERE user_id = ? AND doc_id = ? AND rev_id = ?`, userID, docID, revID).Scan(&n)
	return n > 0, err
}

// put stores revID as the document's new current revision. history lists
// its ancestors, newest first. It is a no-op (stored=false) when revID is
// already known, and ErrConflict unless history contains the current
// revision, the document is new, or a tombstone is recreated from scratch.
func (r *Replicator) put(ctx context.Context, userID, docID, revID string, history []string, deleted bool, body []byte) (stored bool, err error) {
	write := func(ctx context.Context, tx bun.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM revs WHERE user_id = ? AND doc_id = ? AND rev_id = ?`, userID, docID, revID).Scan(&n); err != nil || n > 0 {
			return err
		}
		cur, exists, err := r.current(ctx, tx, userID, docID)
		if err != nil {
			return err
		}
		if exists && !contains(history, cur.RevID) && !(cur.Deleted && len(history) == 0) {
			return ErrConflict
		}
		var seq int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) + 1 FROM revs WHERE user_id = ?`, userID).Scan(&seq); err != nil {
			return err
		}
		if len(history) > maxHistory {
			history = history[:maxHistory]
		}
		for i, ancestor := range history {
			parent := ""
			if i+1 < len(history) {
				parent = history[i+1]
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO revs (user_id, doc_id, rev_id, parent_rev, deleted, body, seq)
				VALUES (?, ?, ?, ?, FALSE, NULL, 0) ON CONFLICT DO NOTHING`, userID, docID, ancestor, parent); err != nil {
				return err
			}
		}
		if exists {
			if _, err := tx.ExecContext(ctx, `UPDATE revs SET seq = 0, body = NULL WHERE user_id = ? AND doc_id = ? AND rev_id = ?`, userID, docID, cur.RevID); err != nil {
				return err
			}
		}
		parent := ""
		if len(history) > 0 {
			parent = history[0]
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO revs (user_id, doc_id, rev_id, parent_rev, deleted, body, seq) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			userID, docID, revID, parent, deleted, string(body), seq); err != nil {
			return err
		}
		stored = true
		return nil
	}
	if tx, ok := db.Tx(ctx); ok { // Atomically holds the lock and notifies
		err = write(ctx, tx)
		return stored && err == nil, err
	}
	r.mu.Lock()
	err = r.db.RunInTx(ctx, nil, write)
	r.mu.Unlock()
	if stored && err == nil {
		r.notify(userID)
	}
	return stored && err == nil, err
}

// Atomically implements journal.Revisions. It takes the writer lock before the
// transaction, like put, so the two can't wait for each other.
func (r *Replicator) Atomically(ctx context.Context, userID string, fn func(ctx context.Context) error) error {
	r.mu.Lock()
	err := func() error {
		defer r.mu.Unlock()
		return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error { return fn(db.WithTx(ctx, tx)) })
	}()
	if err == nil {
		r.notify(userID)
	}
	return err
}

// ingest projects a stored revision into the journal.
func (r *Replicator) ingest(ctx context.Context, userID, docID, revID string, deleted bool, body []byte) error {
	if deleted {
		return r.journal.Ingest(ctx, userID, journal.Doc{DocID: docID, Rev: revID, Deleted: true})
	}
	full, err := withMeta(body, docID, revID)
	if err != nil {
		return err
	}
	return r.journal.Ingest(ctx, userID, journal.Doc{DocID: docID, Rev: revID, Body: full})
}

// Reproject ingests the current revisions the journal doesn't have, for example
// because the server stopped between storing and projecting one. It returns how
// many it repaired.
func (r *Replicator) Reproject(ctx context.Context) (repaired int, err error) {
	rows, err := r.db.QueryContext(ctx, `SELECT r.user_id, r.doc_id, r.rev_id, r.deleted, COALESCE(r.body, '') FROM revs r
		LEFT JOIN docs d ON d.user_id = r.user_id AND d.doc_id = r.doc_id
		WHERE r.seq > 0 AND (d.doc_id IS NULL OR d.rev <> r.rev_id) ORDER BY r.seq`)
	if err != nil {
		return 0, err
	}
	type missed struct {
		user string
		revision
	}
	var list []missed
	for rows.Next() {
		var m missed
		if err = rows.Scan(&m.user, &m.DocID, &m.RevID, &m.Deleted, &m.Body); err != nil {
			break
		}
		list = append(list, m)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	for _, m := range list {
		if e := r.ingest(ctx, m.user, m.DocID, m.RevID, m.Deleted, m.Body); e != nil {
			err = errors.Join(err, fmt.Errorf("replicator: project %s: %w", m.DocID, e))
			continue
		}
		repaired++
	}
	return repaired, err
}

// history walks revID's ancestors, newest first, stopping after a revision
// the peer already has or at limit entries.
func (r *Replicator) history(ctx context.Context, userID, docID, revID string, limit int, have map[string]bool) ([]string, error) {
	var out []string
	for len(out) < limit && !have[revID] {
		var parent string
		err := r.db.QueryRowContext(ctx, `SELECT parent_rev FROM revs WHERE user_id = ? AND doc_id = ? AND rev_id = ?`, userID, docID, revID).Scan(&parent)
		if errors.Is(err, sql.ErrNoRows) || parent == "" {
			break
		}
		if err != nil {
			return nil, err
		}
		out = append(out, parent)
		revID = parent
	}
	return out, nil
}

// changes lists current revisions after since, oldest first. DbID is the
// document's database scope, read from its body or, for tombstones, from
// the journal projection.
type change struct {
	revision
	DbID string
}

func (r *Replicator) changes(ctx context.Context, userID string, since int64, limit int) ([]change, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT r.seq, r.doc_id, r.rev_id, r.deleted, r.body, COALESCE(d.db_id, '')
		FROM revs r LEFT JOIN docs d ON d.user_id = r.user_id AND d.doc_id = r.doc_id
		WHERE r.user_id = ? AND r.seq > ? ORDER BY r.seq LIMIT ?`, userID, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []change
	for rows.Next() {
		var c change
		var body sql.NullString
		if err := rows.Scan(&c.Seq, &c.DocID, &c.RevID, &c.Deleted, &body, &c.DbID); err != nil {
			return nil, err
		}
		c.Body = []byte(body.String)
		var scope struct {
			DbID string `json:"dbId"`
		}
		if json.Unmarshal(c.Body, &scope) == nil && scope.DbID != "" {
			c.DbID = scope.DbID
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// subscribe returns a channel signalled after each of the user's writes.
func (r *Replicator) subscribe(userID string) (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	r.mu.Lock()
	if r.subs[userID] == nil {
		r.subs[userID] = map[chan struct{}]struct{}{}
	}
	r.subs[userID][ch] = struct{}{}
	r.mu.Unlock()
	return ch, func() {
		r.mu.Lock()
		delete(r.subs[userID], ch)
		r.mu.Unlock()
	}
}

func (r *Replicator) notify(userID string) {
	r.mu.Lock()
	for ch := range r.subs[userID] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	r.mu.Unlock()
}

// Current implements journal.Revisions: the live current revision as a
// native document with _id and _rev, or nil when missing or deleted.
func (r *Replicator) Current(ctx context.Context, userID, docID string) (map[string]any, error) {
	cur, exists, err := r.current(ctx, db.Conn(ctx, r.db), userID, docID)
	if err != nil || !exists || cur.Deleted {
		return nil, err
	}
	raw, err := withMeta(cur.Body, docID, cur.RevID)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	return doc, dec.Decode(&doc)
}

// Put implements journal.Revisions: it writes doc (carrying _id and, for
// an update, the parent _rev) as a new server revision and returns its id.
// The caller ingests it.
func (r *Replicator) Put(ctx context.Context, userID string, doc map[string]any) (string, error) {
	docID, _ := doc["_id"].(string)
	parent, _ := doc["_rev"].(string)
	body := make(map[string]any, len(doc))
	for k, v := range doc {
		if k != "_id" && k != "_rev" && k != "_deleted" && k != "_revisions" {
			body[k] = v
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	var history []string
	if parent != "" {
		history = []string{parent}
	} else if cur, exists, err := r.current(ctx, db.Conn(ctx, r.db), userID, docID); err != nil {
		return "", err
	} else if exists && !cur.Deleted {
		return "", ErrConflict
	}
	revID := fmt.Sprintf("%d-%x", generation(parent)+1, md5.Sum(append([]byte(parent+"\x00"), raw...)))
	if _, err := r.put(ctx, userID, docID, revID, history, false, raw); err != nil {
		return "", err
	}
	return revID, nil
}

// checkpoint returns a stored checkpoint body and its rev.
func (r *Replicator) checkpoint(ctx context.Context, userID, client string) (rev string, body []byte, err error) {
	var text string
	err = r.db.QueryRowContext(ctx, `SELECT rev, body FROM checkpoints WHERE user_id = ? AND client = ?`, userID, client).Scan(&rev, &text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	return rev, []byte(text), err
}

// setCheckpoint stores a checkpoint when rev matches the stored one ("" for
// a new checkpoint) and returns the new rev, or ErrConflict.
func (r *Replicator) setCheckpoint(ctx context.Context, userID, client, rev string, body []byte) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, _, err := r.checkpoint(ctx, userID, client)
	if err != nil {
		return "", err
	}
	if stored != rev {
		return "", ErrConflict
	}
	n, _ := strconv.Atoi(strings.TrimPrefix(stored, "0-"))
	next := "0-" + strconv.Itoa(n+1)
	_, err = r.db.ExecContext(ctx, `INSERT INTO checkpoints (user_id, client, rev, body) VALUES (?, ?, ?, ?)
		ON CONFLICT (user_id, client) DO UPDATE SET rev = excluded.rev, body = excluded.body`, userID, client, next, string(body))
	return next, err
}

// generation is the numeric prefix of a revision id; 0 when absent.
func generation(rev string) int {
	n, _ := strconv.Atoi(rev[:max(strings.IndexByte(rev, '-'), 0)])
	return n
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// withMeta returns body with _id and _rev set, as Sync Gateway documents carry them.
func withMeta(body []byte, docID, revID string) ([]byte, error) {
	var doc map[string]json.RawMessage
	if len(body) > 0 {
		if err := json.Unmarshal(body, &doc); err != nil {
			return nil, err
		}
	}
	if doc == nil {
		doc = map[string]json.RawMessage{}
	}
	doc["_id"], _ = json.Marshal(docID)
	doc["_rev"], _ = json.Marshal(revID)
	return json.Marshal(doc)
}

// stripMeta removes the special properties a revision carries outside its body.
func stripMeta(doc map[string]json.RawMessage) {
	for _, k := range []string{"_id", "_rev", "_deleted", "_revisions", "_removed"} {
		delete(doc, k)
	}
}

// blobKey is the per-user blob store key of an attachment digest, so one
// user's attachments are never reachable from another's documents.
func blobKey(userID, digest string) string {
	return "replicator/" + userID + "/" + base64.RawURLEncoding.EncodeToString([]byte(digest))
}
