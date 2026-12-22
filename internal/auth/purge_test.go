package auth_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/dbtest"
	"github.com/uptrace/bun/dialect"
)

// TestPurge fills every table of the live schema with one row per account,
// every text column set to the account's id so foreign keys between rows
// line up, then purges one account. A new table that keeps rows of a purged
// account fails here until purge handles it or it is listed as global.
func TestPurge(t *testing.T) {
	ctx := context.Background()
	db := dbtest.Open(t)
	dir := t.TempDir()
	blobs := blob.NewLocal(filepath.Join(dir, "blobs"))
	// Not per account: skipped, or filled but kept by a purge.
	skip := map[string]bool{"users": true, "journal_state": true, "catalogues": true}
	global := map[string]bool{"oauth_clients": true}

	query := `SELECT m.name AS tbl, p.name AS col, p.type AS typ FROM sqlite_master m JOIN pragma_table_info(m.name) p
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' ORDER BY m.name, p.cid`
	if db.Dialect().Name() == dialect.PG {
		query = `SELECT table_name AS tbl, column_name AS col, data_type AS typ FROM information_schema.columns
			WHERE table_schema = current_schema() ORDER BY table_name, ordinal_position`
	}
	var columns []struct{ Tbl, Col, Typ string }
	if err := db.NewRaw(query).Scan(ctx, &columns); err != nil {
		t.Fatal(err)
	}
	cols := map[string][]string{}
	types := map[string][]string{}
	var tables []string
	for _, c := range columns {
		if skip[c.Tbl] || strings.HasPrefix(c.Tbl, "bun_") {
			continue
		}
		if cols[c.Tbl] == nil {
			tables = append(tables, c.Tbl)
		}
		cols[c.Tbl] = append(cols[c.Tbl], c.Col)
		types[c.Tbl] = append(types[c.Tbl], strings.ToLower(c.Typ))
	}
	insert := func(table, id string) error {
		args := make([]any, len(cols[table]))
		for i, typ := range types[table] {
			switch {
			case strings.Contains(typ, "text"), strings.Contains(typ, "char"):
				args[i] = id
			case strings.Contains(typ, "int"):
				args[i] = 0
			case strings.Contains(typ, "bool"):
				args[i] = false
			default:
				t.Fatalf("%s: unhandled type %s", table, typ)
			}
		}
		_, err := db.ExecContext(ctx, "INSERT INTO "+table+" ("+strings.Join(cols[table], ", ")+") VALUES (?"+strings.Repeat(", ?", len(args)-1)+")", args...)
		return err
	}
	count := func(table, id string) int {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+table+" WHERE "+cols[table][0]+" = ?", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	var users []*auth.User
	for _, email := range []string{"gone@example.test", "kept@example.test"} {
		u, err := auth.AddUser(ctx, db, email, "Synthetic", false)
		if err != nil {
			t.Fatal(err)
		}
		users = append(users, u)
		// Parents before children: retry until a pass inserts nothing new.
		for pending := tables; len(pending) > 0; {
			var failed []string
			var last error
			for _, table := range pending {
				if err := insert(table, u.ID); err != nil {
					failed, last = append(failed, table), err
				}
			}
			if len(failed) == len(pending) {
				t.Fatalf("cannot fill %v: %v", failed, last)
			}
			pending = failed
		}
		if _, err := blobs.Put(ctx, "replicator/"+u.ID+"/attachment", bytes.NewReader([]byte("synthetic"))); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "cache", "pages", u.ID, "notebook"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "cache", "thumbs", u.ID), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gone, kept := users[0], users[1]

	if err := auth.Purge(ctx, db, blobs, dir, nil, gone); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		want := 0
		if global[table] {
			want = 1
		}
		if n := count(table, gone.ID); n != want {
			t.Errorf("%s: %d rows of the purged account, want %d", table, n, want)
		}
		if n := count(table, kept.ID); n != 1 {
			t.Errorf("%s: %d rows of the other account, want 1", table, n)
		}
	}
	if n, err := db.NewSelect().Model((*auth.User)(nil)).Count(ctx); err != nil || n != 1 {
		t.Fatalf("users = %d, %v", n, err)
	}
	for _, u := range users {
		_, blobErr := blobs.Stat(ctx, "replicator/"+u.ID+"/attachment")
		_, cacheErr := os.Stat(filepath.Join(dir, "cache", "pages", u.ID))
		_, thumbErr := os.Stat(filepath.Join(dir, "cache", "thumbs", u.ID))
		if want := u == kept; (blobErr == nil) != want || (cacheErr == nil) != want || (thumbErr == nil) != want {
			t.Errorf("%s: attachment %v, cache %v, previews %v", u.Email, blobErr, cacheErr, thumbErr)
		}
	}
}
