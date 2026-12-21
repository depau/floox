package demo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/notes"
	"github.com/depau/floox/internal/page/fixturegen"
	"github.com/depau/floox/internal/replicator"
	"github.com/depau/floox/internal/stats"
	"github.com/depau/floox/internal/web"
	"github.com/uptrace/bun/dialect"
)

func count(t *testing.T, e Env, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.DB.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSeedPagesAndPurge(t *testing.T) {
	ctx := context.Background()
	db := dbtest.Open(t)
	dir := t.TempDir()
	blobs := blob.NewLocal(filepath.Join(dir, "blobs"))
	j := journal.New(db)
	j.UseRevisions(replicator.New(db, blobs, j))
	e := Env{DB: db, Journal: j, Devices: &device.Service{DB: db, Objects: blobs}, DataDir: dir}

	// A regular account with a book and an object sharing its bytes with a
	// demo notebook page.
	keep, err := auth.AddUser(ctx, db, "keep@floox.test", "Keep", true)
	if err != nil {
		t.Fatal(err)
	}
	keepBooks := books.New(db, j, e.Devices)
	keepBook, err := keepBooks.Upload(ctx, keep.ID, "Kept.txt", strings.NewReader("kept book"))
	if err != nil {
		t.Fatal(err)
	}
	f := fixturegen.Notebook(101, notebooks[0].Pages)
	shared := f.Assets[f.Keys[0]]
	if err = e.Devices.PutObject(ctx, keep.ID, "keep/shared", "", shared); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	if _, err = e.Seed(ctx, "demo@floox.test", "Demo Reader"); err != nil {
		t.Fatal(err)
	}
	t.Logf("seed took %s", time.Since(start))
	if _, err = e.Seed(ctx, "Demo@floox.test", "Again"); err == nil {
		t.Fatal("second seed accepted")
	}
	if _, err = e.Seed(ctx, "keep@floox.test", "Keep"); err == nil {
		t.Fatal("seed over a regular account accepted")
	}
	demo := new(auth.User)
	if err = db.NewSelect().Model(demo).Where("email = 'demo@floox.test' AND demo = TRUE").Scan(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(t, e, "SELECT count(*) FROM users"); n != 2 {
		t.Fatalf("users = %d", n)
	}

	l, err := keepBooks.List(ctx, demo.ID, books.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if l.Total != 38 || len(l.Shelves) != 5 || l.Counts["finished"] != 14 || l.Counts["reading"] != 8 {
		t.Fatalf("library: total %d, shelves %d, counts %v", l.Total, len(l.Shelves), l.Counts)
	}
	for _, sh := range l.Shelves {
		if sh.Count == 0 {
			t.Fatalf("empty shelf %q", sh.Name)
		}
	}
	if b, err := keepBooks.Get(ctx, demo.ID, l.Books[0].ID); err != nil || !b.Downloadable() || b.CoverURL == "" || b.Author == "" {
		t.Fatalf("book %+v: %v", b, err)
	}
	if n := count(t, e, "SELECT count(*) FROM devices WHERE user_id = ?", demo.ID); n != 2 {
		t.Fatalf("devices = %d", n)
	}
	var first, last int64
	if err = db.QueryRow("SELECT min(at), max(at) FROM reading_events WHERE user_id = ?", demo.ID).Scan(&first, &last); err != nil {
		t.Fatal(err)
	}
	if span := time.Duration(last-first) * time.Millisecond; span < 88*24*time.Hour || last > time.Now().UnixMilli() {
		t.Fatalf("events span %s, last %s", span, time.UnixMilli(last))
	}
	if n := count(t, e, "SELECT count(DISTINCT doc_id) FROM reading_events WHERE user_id = ? AND type = 6", demo.ID); n != 14 {
		t.Fatalf("finished events = %d", n)
	}
	if n := count(t, e, "SELECT count(DISTINCT device_id) FROM reading_events WHERE user_id = ?", demo.ID); n != 2 {
		t.Fatalf("event tablets = %d", n)
	}
	if n := count(t, e, "SELECT count(*) FROM catalogues WHERE url = ?", gutenberg); n != 1 {
		t.Fatalf("catalogues = %d", n)
	}
	rendered, _ := filepath.Glob(filepath.Join(dir, "cache", "pages", demo.ID, "*", "*@936.png"))
	pages := 0
	for _, n := range notebooks {
		pages += n.Pages
	}
	if notebookDirs, _ := filepath.Glob(filepath.Join(dir, "cache", "pages", demo.ID, "*")); len(notebookDirs) != 6 || len(rendered) != pages {
		t.Fatalf("rendered %d notebooks, %d pages", len(notebookDirs), len(rendered))
	}

	srv := &web.Server{DB: db, Config: config.Config{PublicURL: "https://floox.test"}, Mux: http.NewServeMux()}
	books.Register(srv, j, e.Devices)
	defer notes.Register(srv, j, e.Devices, blobs, dir).Close()
	stats.Register(srv, e.Devices)
	rec := httptest.NewRecorder()
	if err = srv.CreateSession(ctx, rec, demo); err != nil {
		t.Fatal(err)
	}
	cookie := rec.Result().Cookies()[0]
	handler := srv.Sessions(srv.Mux)
	for target, want := range map[string]string{
		"/library": "Strange Tales", "/library?q=thoreau": "Walden", "/library/" + l.Books[0].ID: html.EscapeString(l.Books[0].Title),
		"/notes": "Reading journal", "/library/statistics?range=month&date=" + time.UnixMilli(last).Format(time.DateOnly): "Reading time by tablet",
	} {
		r := httptest.NewRequest("GET", target, nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("GET %s = %d, want %q", target, w.Code, want)
		}
	}

	var digests []string
	if err = db.NewSelect().Table("objects").ColumnExpr("DISTINCT sha256").Where("user_id = ?", demo.ID).Scan(ctx, &digests); err != nil {
		t.Fatal(err)
	}
	if n, err := e.Purge(ctx); n != 1 || err != nil {
		t.Fatalf("purge = %d, %v", n, err)
	}
	tables := "SELECT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) p WHERE m.type = 'table' AND p.name = 'user_id'"
	if db.Dialect().Name() == dialect.PG {
		tables = "SELECT table_name FROM information_schema.columns WHERE column_name = 'user_id' AND table_schema = current_schema()"
	}
	var names []string
	if err = db.NewRaw(tables).Scan(ctx, &names); err != nil || len(names) < 10 {
		t.Fatalf("user tables %v: %v", names, err)
	}
	for _, table := range names {
		if n := count(t, e, "SELECT count(*) FROM "+table+" WHERE user_id = ?", demo.ID); n != 0 {
			t.Errorf("%s keeps %d demo rows", table, n)
		}
	}
	sum := sha256.Sum256(shared)
	for _, digest := range digests {
		_, err := blobs.Stat(ctx, "boox/"+digest)
		if keepIt := digest == hex.EncodeToString(sum[:]); keepIt != (err == nil) {
			t.Errorf("blob %s kept = %t", digest, err == nil)
		}
	}
	if _, err = os.Stat(filepath.Join(dir, "cache", "pages", demo.ID)); !os.IsNotExist(err) {
		t.Errorf("render cache left: %v", err)
	}
	if b, err := keepBooks.Get(ctx, keep.ID, keepBook); err != nil || !b.Downloadable() {
		t.Fatalf("regular book: %v", err)
	}
	if r, err := e.Devices.Open(ctx, keep.ID, "keep/shared"); err != nil {
		t.Fatalf("shared object: %v", err)
	} else {
		r.Close()
	}
	if n := count(t, e, "SELECT count(*) FROM catalogues"); n != 1 {
		t.Fatalf("catalogues = %d", n)
	}
	if n, err := e.Purge(ctx); n != 0 || err != nil {
		t.Fatalf("second purge = %d, %v", n, err)
	}
}
