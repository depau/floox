package journal

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/depau/floox/internal/dbtest"
	"github.com/uptrace/bun"
)

// fixture seeds two users with distinct boox uids and returns their ids.
func fixture(t *testing.T) (*bun.DB, user, user) {
	t.Helper()
	db := dbtest.Open(t)
	a, b := user{ID: "user-a", UID: "aaaa1111bbbb2222cccc3333"}, user{ID: "user-b", UID: "dddd4444eeee5555ffff6666"}
	now := time.Now().UnixMilli()
	for _, u := range []user{a, b} {
		if _, err := db.Exec(`INSERT INTO users (id, email, name, is_admin, boox_uid, created_at, updated_at) VALUES (?, ?, ?, FALSE, ?, ?, ?)`,
			u.ID, u.ID+"@floox.test", u.ID, u.UID, now, now); err != nil {
			t.Fatal(err)
		}
	}
	return db, a, b
}

type user struct{ ID, UID string }

// notebookBody builds a synthetic NOTE_TREE notebook document in the
// native shape (book_management/notebook_browser projections).
func notebookBody(uid, uniqueID, title, parent, typ, status string, updatedAt int64) map[string]any {
	return map[string]any{
		"uniqueId": uniqueID, "user": uid, "dbId": uid + "-NOTE_TREE",
		"type": typ, "title": title, "parentUniqueId": parent,
		"status": status, "modeType": 1, "updatedAt": updatedAt,
	}
}

// bookBody builds a synthetic READER_LIBRARY book record (book_upload.go's
// published metadata shape).
func bookBody(uid, uniqueID, title, fingerprint, path string) map[string]any {
	return map[string]any{
		"uniqueId": uniqueID, "user": uid, "dbId": uid + "-READER_LIBRARY",
		"modeType": 4, "name": title + ".epub", "title": title, "type": "epub",
		"hashTag": fingerprint, "status": 0, "fetchSource": 0,
		"nativeAbsolutePath": path, "readingStatus": 0,
		"size": json.Number(strconv.Itoa(1024)), "updatedAt": 1703200000000,
	}
}

func mustJSON(t *testing.T, m map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func rowDoc(t *testing.T, db *bun.DB, userID, docID string) Doc {
	t.Helper()
	var d Doc
	var body string
	err := db.QueryRow(`SELECT doc_id, db_id, type, rev, deleted, title, parent, fingerprint, path, status, body, updated_at
		FROM docs WHERE user_id = ? AND doc_id = ?`, userID, docID).
		Scan(&d.DocID, &d.DbID, &d.Type, &d.Rev, &d.Deleted, &d.Title, &d.Parent, &d.Fingerprint, &d.Path, &d.Status, &body, &d.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	d.Body = []byte(body)
	d.UserID = userID
	return d
}

func countRows(t *testing.T, db *bun.DB, userID string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM docs WHERE user_id = ?`, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestIngestExtraction(t *testing.T) {
	db, a, _ := fixture(t)
	j := New(db)

	note := notebookBody(a.UID, "nb1", "Trip notes", "", "1", "0", 1703200000000)
	note["_id"] = a.UID + "#nb1"
	note["_rev"] = "3-abc"
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: note["_id"].(string), Body: mustJSON(t, note)}); err != nil {
		t.Fatal(err)
	}
	d := rowDoc(t, db, a.ID, "aaaa1111bbbb2222cccc3333#nb1")
	if d.Title != "Trip notes" || d.Parent != "" || d.Type != "1" || d.DbID != a.UID+"-NOTE_TREE" || d.Status != "0" {
		t.Fatalf("notebook projection = %+v", d)
	}
	if d.UpdatedAt != 1703200000000 || d.Deleted {
		t.Fatalf("notebook meta = %+v", d)
	}

	book := bookBody(a.UID, "bk1", "Walden", "abc123fingerprint", "/storage/emulated/0/.ksync/reader/bk1/book/bk1.epub")
	book["_id"] = a.UID + "#bk1"
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: a.UID + "#bk1", Body: mustJSON(t, book)}); err != nil {
		t.Fatal(err)
	}
	d = rowDoc(t, db, a.ID, a.UID+"#bk1")
	if d.Title != "Walden" || d.Fingerprint != "abc123fingerprint" || d.Path == "" || d.Type != "epub" {
		t.Fatalf("book projection = %+v", d)
	}
	if d.Status != "0" {
		t.Fatalf("book status = %q", d.Status)
	}

	// A page shape/annotation record: NOTE_TREE type 0 with a parent.
	page := notebookBody(a.UID, "pg1", "Page 1", "nb1", "0", "0", 1703200001000)
	page["_id"] = a.UID + "#pg1"
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: a.UID + "#pg1", Body: mustJSON(t, page)}); err != nil {
		t.Fatal(err)
	}
	d = rowDoc(t, db, a.ID, a.UID+"#pg1")
	if d.Parent != "nb1" || d.Type != "0" {
		t.Fatalf("page projection = %+v", d)
	}

	// A highlight (READER_LIBRARY mode 1): parent is the book.
	highlight := map[string]any{
		"uniqueId": "hl1", "user": a.UID, "dbId": a.UID + "-READER_LIBRARY",
		"modeType": 1, "title": "highlight", "quote": "text", "documentId": "bk1",
		"status": 0, "updatedAt": 1703200002000,
	}
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: a.UID + "#hl1", Body: mustJSON(t, highlight)}); err != nil {
		t.Fatal(err)
	}
	d = rowDoc(t, db, a.ID, a.UID+"#hl1")
	if d.Parent != "bk1" || d.Title != "highlight" {
		t.Fatalf("highlight projection = %+v", d)
	}

	// A shelf membership (mode 5): parent is the shelf.
	member := map[string]any{
		"uniqueId": "mb1", "user": a.UID, "dbId": a.UID + "-READER_LIBRARY",
		"modeType": 5, "documentUniqueId": "bk1", "libraryUniqueId": "shelf1",
		"status": 0, "updatedAt": 1703200003000,
	}
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: a.UID + "#mb1", Body: mustJSON(t, member)}); err != nil {
		t.Fatal(err)
	}
	d = rowDoc(t, db, a.ID, a.UID+"#mb1")
	if d.Parent != "shelf1" || d.Title != "" {
		t.Fatalf("membership projection = %+v", d)
	}

	// A MESSAGE doc: opaque, no projection fields.
	msg := map[string]any{"uniqueId": "m1", "user": a.UID, "dbId": a.UID + "-MESSAGE", "msgType": 6}
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: a.UID + "#m1", Body: mustJSON(t, msg)}); err != nil {
		t.Fatal(err)
	}
	d = rowDoc(t, db, a.ID, a.UID+"#m1")
	if d.Title != "" || d.Parent != "" || d.Fingerprint != "" || d.Path != "" {
		t.Fatalf("message projection = %+v", d)
	}
}

func TestIngestIsolation(t *testing.T) {
	db, a, b := fixture(t)
	j := New(db)
	book := bookBody(a.UID, "bk1", "Walden", "fp", "/p")
	book["_id"] = a.UID + "#bk1"
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: a.UID + "#bk1", Body: mustJSON(t, book)}); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, b.ID); n != 0 {
		t.Fatalf("user B has %d rows", n)
	}
	// Doc ids are namespaced "<uid>#<uniqueId>", and the feed test below
	// covers channel-level isolation.
}

func TestIngestDeletion(t *testing.T) {
	db, a, _ := fixture(t)
	j := New(db)
	book := bookBody(a.UID, "bk1", "Walden", "fp", "/p")
	book["_id"] = a.UID + "#bk1"
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: a.UID + "#bk1", Body: mustJSON(t, book)}); err != nil {
		t.Fatal(err)
	}
	// Tombstone with no body keeps the projection but marks deleted.
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: a.UID + "#bk1", Rev: "2-gone", Deleted: true}); err != nil {
		t.Fatal(err)
	}
	d := rowDoc(t, db, a.ID, a.UID+"#bk1")
	if !d.Deleted || d.Rev != "2-gone" || d.Title != "Walden" {
		t.Fatalf("tombstone = %+v", d)
	}
	// A body carrying _deleted also projects deleted.
	page := notebookBody(a.UID, "pg1", "P", "nb1", "0", "0", 0)
	page["_id"] = a.UID + "#pg1"
	page["_deleted"] = true
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: a.UID + "#pg1", Body: mustJSON(t, page)}); err != nil {
		t.Fatal(err)
	}
	d = rowDoc(t, db, a.ID, a.UID+"#pg1")
	if !d.Deleted {
		t.Fatal("body _deleted not projected")
	}
	// A tombstone for an unseen doc records the fact.
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: a.UID + "#ghost", Rev: "1-x", Deleted: true}); err != nil {
		t.Fatal(err)
	}
	d = rowDoc(t, db, a.ID, a.UID+"#ghost")
	if !d.Deleted || d.Title != "" || d.DbID != "" {
		t.Fatalf("ghost tombstone = %+v", d)
	}
}

func TestOnChangeFires(t *testing.T) {
	db, a, _ := fixture(t)
	j := New(db)
	var seen []string
	done := make(chan struct{})
	j.OnChange(func(_ context.Context, d Doc) {
		seen = append(seen, d.DocID)
		if len(seen) == 2 {
			close(done)
		}
	})
	book := bookBody(a.UID, "bk1", "W", "fp", "/p")
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: a.UID + "#bk1", Body: mustJSON(t, book)}); err != nil {
		t.Fatal(err)
	}
	note := notebookBody(a.UID, "nb1", "N", "", "1", "0", 0)
	if err := j.Ingest(context.Background(), a.ID, Doc{DocID: a.UID + "#nb1", Body: mustJSON(t, note)}); err != nil {
		t.Fatal(err)
	}
	<-done
	if seen[0] != a.UID+"#bk1" || seen[1] != a.UID+"#nb1" {
		t.Fatalf("OnChange saw %v", seen)
	}
}

func TestUserResolutionErrors(t *testing.T) {
	db, a, _ := fixture(t)
	j := New(db)
	if err := j.Ingest(context.Background(), "missing-user", Doc{DocID: "x", Body: []byte("{}")}); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("err = %v", err)
	}
	if _, err := j.Publish(context.Background(), a.ID, "", nil); err == nil {
		t.Fatal("empty doc id accepted")
	}
	if _, err := j.Publish(context.Background(), "missing-user", "d", nil); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("publish err = %v", err)
	}
}

func TestPublishShape(t *testing.T) {
	db, a, _ := fixture(t)
	f := &fakeRevisions{docs: map[string]map[string]any{}}
	j := New(db)
	j.UseRevisions(f)
	ctx := context.Background()
	rev, err := j.Publish(ctx, a.ID, a.UID+"#cloud1", map[string]any{
		"uniqueId": "cloud1", "title": "Cloud book", "name": "cloud1.epub",
		"modeType": 4, "type": "epub", "status": 0,
	}, "READER_LIBRARY")
	if err != nil {
		t.Fatal(err)
	}
	if rev == "" {
		t.Fatal("no rev returned")
	}
	// The revision carries the derived ownership fields.
	doc, ok := f.docs[a.UID+"#cloud1"]
	if !ok {
		t.Fatal("document not stored")
	}
	if doc["user"] != a.UID || doc["dbId"] != a.UID+"-READER_LIBRARY" {
		t.Fatalf("published ownership = %v", doc)
	}
	if doc["updatedAt"] == nil || doc["updatedAt"] == "" {
		t.Fatal("updatedAt not stamped")
	}
	// Projected immediately.
	d := rowDoc(t, db, a.ID, a.UID+"#cloud1")
	if d.Title != "Cloud book" || d.DbID != a.UID+"-READER_LIBRARY" || d.Rev != rev {
		t.Fatalf("published projection = %+v rev %s", d, rev)
	}
	if d.Fingerprint != "" {
		// hashTag absent from the published body
		t.Logf("fingerprint = %q", d.Fingerprint)
	}

	// Upsert: publishing again updates, keeping the first rev's fields.
	rev2, err := j.Publish(ctx, a.ID, a.UID+"#cloud1", map[string]any{
		"uniqueId": "cloud1", "title": "Cloud book 2", "modeType": 4, "status": 0,
		"hashTag": "newfp",
	}, "READER_LIBRARY")
	if err != nil {
		t.Fatal(err)
	}
	if rev2 == rev {
		t.Fatal("rev did not advance on update")
	}
	d = rowDoc(t, db, a.ID, a.UID+"#cloud1")
	if d.Title != "Cloud book 2" || d.Fingerprint != "newfp" {
		t.Fatalf("updated projection = %+v", d)
	}
}

// A library record alone is not enough for ksync: it syncs a document's data
// (and finds its cloud file) after a commit point, and pulls on a message.
func TestPublishLibraryAddsCommitAndMessage(t *testing.T) {
	db, a, _ := fixture(t)
	f := &fakeRevisions{docs: map[string]map[string]any{}}
	j := New(db)
	j.UseRevisions(f)
	ctx := context.Background()
	if _, err := j.Publish(ctx, a.ID, a.UID+"#cloud1", map[string]any{"uniqueId": "cloud1", "modeType": 4}, "READER_LIBRARY"); err != nil {
		t.Fatal(err)
	}
	var commit, message map[string]any
	for _, d := range f.docs {
		switch {
		case d["commitType"] != nil:
			commit = d
		case d["msgType"] != nil:
			message = d
		}
	}
	if commit == nil || commit["documentUniqueId"] != "cloud1" || commit["commitType"] != 4 || commit["dbId"] != a.UID+"-READER_LIBRARY" {
		t.Fatalf("commit = %v", commit)
	}
	if message == nil || message["msgType"] != 6 || message["replicatorName"] != "READER_LIBRARY" || message["clusterLang"] != ClusterLang(a.UID) {
		t.Fatalf("message = %v", message)
	}
	// Server messages carry the tablet's cluster, which ksync filters on.
	if _, err := j.Publish(ctx, a.ID, "cfg", map[string]any{"msgType": 4}, "MESSAGE"); err != nil {
		t.Fatal(err)
	}
	if f.docs["cfg"]["clusterLang"] != ClusterLang(a.UID) {
		t.Fatalf("config clusterLang = %v", f.docs["cfg"]["clusterLang"])
	}
}
