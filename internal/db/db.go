// Package db opens Floox's database and applies registered migrations.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/depau/floox/internal/db/migrations"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/dialect/sqlitedialect"
	"github.com/uptrace/bun/driver/pgdriver"
	"github.com/uptrace/bun/migrate"
	_ "modernc.org/sqlite"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func Open(ctx context.Context, address string) (*bun.DB, error) {
	var database *bun.DB
	switch {
	case strings.HasPrefix(address, "sqlite://"):
		path := strings.TrimPrefix(address, "sqlite://")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
		u := url.URL{Scheme: "file", Path: path}
		q := u.Query()
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "busy_timeout(5000)")
		q.Add("_pragma", "foreign_keys(1)")
		// A deferred transaction that reads, then writes, fails with SQLITE_BUSY
		// at once when another writer holds the lock (busy_timeout doesn't apply
		// to that upgrade); taking the write lock at BEGIN makes it wait instead.
		q.Add("_txlock", "immediate")
		u.RawQuery = q.Encode()
		raw, err := sql.Open("sqlite", u.String())
		if err != nil {
			return nil, err
		}
		database = bun.NewDB(raw, sqlitedialect.New())
	case strings.HasPrefix(address, "postgres://"):
		raw := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(address)))
		// A tablet's first sync would otherwise open a connection per document at
		// once. Keeping them saves the handshakes.
		raw.SetMaxOpenConns(16)
		raw.SetMaxIdleConns(16)
		raw.SetConnMaxIdleTime(5 * time.Minute)
		database = bun.NewDB(raw, pgdialect.New())
	default:
		return nil, fmt.Errorf("db: URL must use sqlite:// or postgres://")
	}
	if err := database.PingContext(ctx); err != nil {
		database.Close()
		return nil, err
	}
	return database, nil
}

func Migrate(ctx context.Context, database *bun.DB) error {
	m := migrate.NewMigrator(database, migrations.Migrations, migrate.WithMarkAppliedOnSuccess(true))
	if err := m.Init(ctx); err != nil {
		return err
	}
	if err := m.Lock(ctx); err != nil {
		return err
	}
	defer m.Unlock(ctx)
	_, err := m.Migrate(ctx)
	return err
}
