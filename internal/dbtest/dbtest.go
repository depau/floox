// Package dbtest opens isolated, migrated databases for tests.
package dbtest

import (
	"context"
	"github.com/depau/floox/internal/db"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func Open(t *testing.T) *bun.DB {
	t.Helper()
	ctx := context.Background()
	address := os.Getenv("FLOOX_TEST_DATABASE_URL")
	if address == "" {
		address = "sqlite://" + filepath.Join(t.TempDir(), "test.db")
	}
	if strings.HasPrefix(address, "postgres://") {
		admin, err := db.Open(ctx, address)
		if err != nil {
			t.Fatal(err)
		}
		schema := "floox_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		if _, err = admin.ExecContext(ctx, "CREATE SCHEMA ?", bun.Ident(schema)); err != nil {
			admin.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() {
			defer admin.Close()
			if _, err := admin.ExecContext(ctx, "DROP SCHEMA ? CASCADE", bun.Ident(schema)); err != nil {
				t.Error(err)
			}
		})
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		address = u.String()
	}
	database, err := db.Open(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err = db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	return database
}

// Tables lists the database's tables.
func Tables(t *testing.T, database *bun.DB) (tables []string) {
	t.Helper()
	q := "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'"
	if database.Dialect().Name() == dialect.PG {
		q = "SELECT tablename FROM pg_tables WHERE schemaname = current_schema()"
	}
	if err := database.NewRaw(q).Scan(context.Background(), &tables); err != nil {
		t.Fatal(err)
	}
	return tables
}
