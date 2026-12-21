package store

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/uptrace/bun"
)

// dump returns every value of every table as text, by table.
func dump(t *testing.T, db *bun.DB) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, table := range dbtest.Tables(t, db) {
		rows, err := db.QueryContext(t.Context(), "SELECT * FROM ?", bun.Ident(table))
		if err != nil {
			t.Fatal(err)
		}
		columns, _ := rows.Columns()
		for rows.Next() {
			values, targets := make([]any, len(columns)), make([]any, len(columns))
			for i := range values {
				targets[i] = &values[i]
			}
			if err := rows.Scan(targets...); err != nil {
				t.Fatal(err)
			}
			for i, v := range values {
				if raw, ok := v.([]byte); ok {
					v = string(raw)
				}
				out[table] = append(out[table], columns[i]+"="+fmt.Sprint(v))
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	return out
}

// Books can be added on the web before the first tablet is paired. The library
// then moves to the tablet's own account ID, so BOOX doesn't hide its notes.
func TestFirstTabletBringsItsAccountID(t *testing.T) {
	const tabletUID = "0123456789abcdef01234567"
	h := setup(t)
	ctx := context.Background()
	c := newCatalog(t)
	src := h.addSource(c, nil)
	h.do("GET", "/store?full=1", nil, h.cookie)
	added, err := h.store.Add(ctx, h.userID, entryID(src.ID, "urn:walden"), 0)
	if err != nil {
		t.Fatal(err)
	}
	old, err := device.EnsureUID(ctx, h.store.DB, h.userID)
	if err != nil {
		t.Fatal(err)
	}
	// What an earlier tablet, since removed, can have left behind.
	if err := h.devices.PutObject(ctx, h.userID, old+"/note/n1/point/p1", "", []byte("strokes")); err != nil {
		t.Fatal(err)
	}
	if _, err := h.journal.Publish(ctx, h.userID, "n1", map[string]any{"uniqueId": "n1", "type": 1, "title": "Notes"}, "NOTE_TREE"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO extras_assets (id, user_id, kind, name, oss_key, format, content_type, md5, bytes, created_at) VALUES ('a', ?0, 'template', 'a', '` + old + `/a.png', 'png', 'image/png', '', 1, 1)`,
		`INSERT INTO extras_backups VALUES ('b', ?0, 'p', 'm', 'n', 1, 1)`,
		`INSERT INTO extras_backup_files VALUES ('f', 'b', 'f.zip', '` + old + `/backup/f.zip', 'https://floox.test/` + old + `/backup/f.zip', '', 1, '1', '', 1)`,
		`INSERT INTO reading_events VALUES (?0, 'm', 'u', 'd', 1, '` + old + `#x', '', 1, 1, 1, '', '', '', '', '', '', '', '', FALSE, 1)`,
	} {
		if _, err := h.store.DB.NewRaw(q, h.userID).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	before := dump(t, h.store.DB)

	code, err := h.devices.IssueCode(ctx, h.userID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"code": code, "installationId": "0193c0de-0000-7000-8000-000000000001", "nativeDeviceId": "tablet", "model": "NoteAir2P", "nativeUid": tabletUID})
	w := httptest.NewRecorder()
	h.devices.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/boox/enroll", strings.NewReader(string(raw))))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"nativeUid":"`+tabletUID+`"`) {
		t.Fatalf("enroll: %d %s", w.Code, w.Body)
	}

	after := dump(t, h.store.DB)
	for _, table := range []string{"docs", "revs", "objects", "external_books", "extras_assets", "extras_backup_files", "reading_events"} {
		if len(after[table]) != len(before[table]) || !strings.Contains(strings.Join(before[table], "\n"), old) {
			t.Errorf("%s: %d values, had %d", table, len(after[table]), len(before[table]))
		}
	}
	for table, values := range after {
		for _, v := range values {
			if strings.Contains(v, old) || strings.Contains(v, journal.ClusterLang(old)) {
				t.Errorf("%s keeps the old account ID: %.200s", table, v)
			}
		}
	}

	// The book added before pairing still opens, now under the tablet's ID.
	r, err := h.devices.Open(ctx, h.userID, strings.Replace(added.OssKey, old, tabletUID, 1))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(r); len(got) != len(c.book) {
		t.Fatalf("book is %d bytes, want %d", len(got), len(c.book))
	}
	r.Close()
	// Later changes continue the moved documents.
	if _, err := h.journal.Publish(ctx, h.userID, tabletUID+"#"+added.DocID, map[string]any{"title": "Renamed"}, "READER_LIBRARY"); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := h.store.DB.NewRaw("SELECT title FROM docs WHERE user_id = ? AND doc_id = ?", h.userID, tabletUID+"#"+added.DocID).Scan(ctx, &title); err != nil || title != "Renamed" {
		t.Fatalf("title %q %v", title, err)
	}
}
