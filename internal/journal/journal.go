// Derived from Aragonite Alexandria Server internal/boox/{journal,publication,book_management,reading,recovery}.go, Apache-2.0.
//
// # Field mapping
//
// Ingest extracts the projection columns from the native document body on
// write, so queries never parse it. The mapping, ported from Alexandria's
// projections (journal.go domains, book_management.go librarySnapshot.apply,
// reading.go readingFromBody, library_browser.go, recovery.go readerRecord):
//
//	doc_id      _id
//	db_id       dbId, one of "<uid>-NOTE_TREE", "<uid>-READER_LIBRARY",
//	            "<uid>-MESSAGE", or another scope
//	type        "type" when the body carries it: NOTE_TREE documents use
//	            "0" = notebook page and "1" = notebook; READER_LIBRARY
//	            book records use it for the file format ("pdf", "epub").
//	            Absent (MESSAGE docs, commits) projects as "".
//	rev         _rev
//	deleted     _deleted
//	title       NOTE_TREE: "title" (page or notebook name);
//	            READER_LIBRARY: "title", falling back to "name"
//	            (annotations and bookmarks carry "title"; books both)
//	parent      NOTE_TREE: "parentUniqueId" (a page's notebook, a
//	            notebook's folder);
//	            READER_LIBRARY mode 5 (membership): "libraryUniqueId"
//	            (the shelf the book is on);
//	            READER_LIBRARY modes 1/2 (annotation, bookmark):
//	            "documentId" (the book they belong to)
//	fingerprint READER_LIBRARY mode 4 (book): "hashTag", the BOOX sampled
//	            fingerprint (first/middle/last 512 bytes, not a checksum).
//	            Other docs project "".
//	path        READER_LIBRARY mode 4: "nativeAbsolutePath". Other docs "".
//	status      "status" as text; native records use "0" live and "1"
//	            removed. Reading progress ("readingStatus") stays in the
//	            body only.
//	updated_at  "updatedAt", unix milliseconds
//
// Commit records (NOTE_TREE bodies carrying "commitType") and _user/_role
// rows are sync machinery; they are ingested for rev tracking but project
// empty fields.
//
// # Attachments
//
// Notebooks carry no Sync Gateway attachments. Shape/point zip archives and
// page data ride the tablet's OSS endpoint into the blob store under
// "<uid>/note/<notebookId>/…" (Alexandria's boox_blob_live keys), which the
// renderer reads directly; the journal therefore exposes no Attachment
// method and none is ported.
//
// # Isolation
//
// Every document names its owner in body "user" (a boox_uid); Run resolves
// that uid to a Floox user through users.boox_uid and ingests under that
// user only. A document whose uid matches no user is skipped until its user
// exists.
package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/depau/floox/internal/gateway"
	"github.com/uptrace/bun"
)

// Doc is one user's projected sync document. Body is the raw native
// document JSON; the other fields are the extracted projection and can be
// empty for tombstones.
type Doc struct {
	UserID, DocID, DbID, Type, Rev string
	Deleted                        bool
	Title, Parent                  string
	Fingerprint, Path, Status      string
	Body                           []byte
	UpdatedAt                      int64
}

// ErrUserNotFound reports a Floox user id or boox_uid no users row owns.
var ErrUserNotFound = errors.New("journal: user not found")

// Journal follows the Sync Gateway admin changes feed and projects each
// user's documents into docs. Ingest is the single write path: Run from
// the feed, the replicator (milestone 11) and Publish's own writes all go
// through it.
type Journal struct {
	db   *bun.DB
	gw   *gateway.Client
	revs Revisions

	mu        sync.Mutex
	listeners []func(context.Context, Doc)
}

// New builds a Journal over db and the Sync Gateway admin client.
func New(db *bun.DB, gw *gateway.Client) *Journal { return &Journal{db: db, gw: gw} }

// OnChange registers a hook fired after every accepted Ingest.
func (j *Journal) OnChange(fn func(context.Context, Doc)) {
	if fn == nil {
		return
	}
	j.mu.Lock()
	j.listeners = append(j.listeners, fn)
	j.mu.Unlock()
}

func (j *Journal) notify(ctx context.Context, d Doc) {
	j.mu.Lock()
	listeners := append([]func(context.Context, Doc){}, j.listeners...)
	j.mu.Unlock()
	for _, fn := range listeners {
		fn(ctx, d)
	}
}

// unmarshal decodes a native document with json.Number, so large
// millisecond timestamps survive round-trips exactly.
func unmarshal(raw []byte, out *map[string]any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	return dec.Decode(out)
}

// nativeString reads a body field whatever numeric shape JSON gave it.
func nativeString(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		if v {
			return "true"
		}
		return "false"
	}
	return ""
}

// extract maps a native body to the projection fields per the package doc
// comment. It never fails; unknown shapes project as opaque rows.
func extract(body map[string]any) Doc {
	var d Doc
	if v, ok := body["_id"].(string); ok {
		d.DocID = v
	}
	if v, ok := body["dbId"].(string); ok {
		d.DbID = v
	}
	if _, ok := body["type"]; ok {
		d.Type = nativeString(body, "type")
	}
	if v, ok := body["_rev"].(string); ok {
		d.Rev = v
	}
	d.Deleted = body["_deleted"] == true
	commit := false
	if v, ok := body["commitType"]; ok && v != nil {
		commit = true
	}
	if d.DocID != "" && d.DbID != "" {
		switch {
		case strings.HasSuffix(d.DbID, "-NOTE_TREE"):
			d.Title = nativeString(body, "title")
			d.Parent = nativeString(body, "parentUniqueId")
		case strings.HasSuffix(d.DbID, "-READER_LIBRARY") && !commit:
			switch nativeString(body, "modeType") {
			case "4": // book
				d.Title = nativeString(body, "title")
				if d.Title == "" {
					d.Title = nativeString(body, "name")
				}
				d.Fingerprint = nativeString(body, "hashTag")
				d.Path = nativeString(body, "nativeAbsolutePath")
			case "5": // membership: the shelf the book is on
				d.Parent = nativeString(body, "libraryUniqueId")
			default: // annotation, bookmark, progress
				d.Title = nativeString(body, "title")
				if d.Title == "" {
					d.Title = nativeString(body, "name")
				}
				d.Parent = nativeString(body, "documentId")
			}
		}
	}
	d.Status = nativeString(body, "status")
	if at, err := strconv.ParseInt(nativeString(body, "updatedAt"), 10, 64); err == nil {
		d.UpdatedAt = at
	}
	return d
}

// uidForUser resolves a Floox user id to its boox_uid.
func (j *Journal) uidForUser(ctx context.Context, userID string) (string, error) {
	if userID == "" {
		return "", ErrUserNotFound
	}
	var uid string
	err := j.db.QueryRowContext(ctx, `SELECT boox_uid FROM users WHERE id = ?`, userID).Scan(&uid)
	if errors.Is(err, sql.ErrNoRows) || uid == "" {
		return "", ErrUserNotFound
	}
	return uid, err
}
func (j *Journal) userForUID(ctx context.Context, uid string) (string, error) {
	if uid == "" {
		return "", ErrUserNotFound
	}
	var id string
	err := j.db.QueryRowContext(ctx, `SELECT id FROM users WHERE boox_uid = ?`, uid).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUserNotFound
	}
	return id, err
}

// Ingest records one changed document under userID, which must be a Floox
// user id. Body is the raw native document; a Doc with no Body is a
// tombstone: the existing row keeps its projection and is marked deleted,
// and a tombstone for an unseen document records the bare fact.
func (j *Journal) Ingest(ctx context.Context, userID string, d Doc) error {
	if userID == "" {
		return ErrUserNotFound
	}
	if _, err := j.uidForUser(ctx, userID); err != nil {
		return err
	}
	var body map[string]any
	if len(d.Body) > 0 {
		if err := unmarshal(d.Body, &body); err != nil {
			return fmt.Errorf("journal: doc %s: %w", d.DocID, err)
		}
	} else {
		body = map[string]any{}
	}
	if _, ok := body["_id"]; !ok && d.DocID != "" {
		// Extraction (and callers reading body fields) need the id the
		// gateway always carries; the raw body is stored unchanged.
		body["_id"] = d.DocID
	}
	p := extract(body)
	p.UserID = userID
	for _, f := range []struct {
		dst *string
		src string
	}{
		{&p.DocID, d.DocID}, {&p.DbID, d.DbID}, {&p.Type, d.Type}, {&p.Rev, d.Rev},
		{&p.Title, d.Title}, {&p.Parent, d.Parent}, {&p.Fingerprint, d.Fingerprint},
		{&p.Path, d.Path}, {&p.Status, d.Status},
	} {
		if f.src != "" {
			*f.dst = f.src
		}
	}
	if d.Deleted {
		p.Deleted = true
	}
	if d.UpdatedAt != 0 {
		p.UpdatedAt = d.UpdatedAt
	}
	if p.DocID == "" {
		return errors.New("journal: doc id required")
	}
	if p.Deleted && len(d.Body) == 0 {
		return j.ingestTombstone(ctx, p)
	}
	p.Body = rawOrEmpty(d.Body, body)
	if _, err := j.db.ExecContext(ctx, `INSERT INTO docs
		(user_id, doc_id, db_id, type, rev, deleted, title, parent, fingerprint, path, status, body, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (user_id, doc_id) DO UPDATE SET
			db_id = excluded.db_id, type = excluded.type, rev = excluded.rev,
			deleted = excluded.deleted, title = excluded.title, parent = excluded.parent,
			fingerprint = excluded.fingerprint, path = excluded.path, status = excluded.status,
			body = excluded.body, updated_at = excluded.updated_at`,
		p.UserID, p.DocID, p.DbID, p.Type, p.Rev, p.Deleted, p.Title, p.Parent,
		p.Fingerprint, p.Path, p.Status, string(p.Body), timestamp(p.UpdatedAt)); err != nil {
		return err
	}
	j.notify(ctx, p)
	return nil
}

// rawOrEmpty stores the gateway's bytes verbatim; decoded-only bodies are
// re-encoded (numbers keep precision through json.Number).
func rawOrEmpty(raw []byte, body map[string]any) []byte {
	if len(raw) > 0 {
		return raw
	}
	if len(body) == 0 {
		return []byte("{}")
	}
	out, err := json.Marshal(body)
	if err != nil {
		return []byte("{}")
	}
	return out
}

// ingestTombstone marks a row deleted without a body: keep the projection,
// track the new rev. An unseen document gets a bare tombstone row so a
// later rescan can still tell it existed.
func (j *Journal) ingestTombstone(ctx context.Context, p Doc) error {
	res, err := j.db.ExecContext(ctx, `UPDATE docs SET deleted = TRUE, rev = ?, updated_at = ? WHERE user_id = ? AND doc_id = ?`,
		p.Rev, timestamp(p.UpdatedAt), p.UserID, p.DocID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err = j.db.ExecContext(ctx, `INSERT INTO docs
			(user_id, doc_id, db_id, type, rev, deleted, title, parent, fingerprint, path, status, body, updated_at)
			VALUES (?, ?, '', '', ?, TRUE, '', '', '', '', '', '{}', ?)`,
			p.UserID, p.DocID, p.Rev, timestamp(p.UpdatedAt)); err != nil {
			return err
		}
	}
	j.notify(ctx, p)
	return nil
}

func timestamp(at int64) int64 {
	if at == 0 {
		return time.Now().UnixMilli()
	}
	return at
}

// mustMarshal is for already-decoded native maps; Publish bodies are plain
// JSON types, so it cannot fail.
func mustMarshal(body map[string]any) []byte {
	raw, err := json.Marshal(body)
	if err != nil {
		return []byte("{}")
	}
	return raw
}

// marshalNumbers re-encodes a decoded map without changing json.Number
// values, so the stored body matches the gateway's document.
func marshalNumbers(body map[string]any) ([]byte, error) {
	return json.Marshal(body)
}
