package db

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/uptrace/bun"
)

// Concurrent read-then-write transactions, as the replicator runs them, must
// wait for each other on SQLite rather than fail with SQLITE_BUSY.
func TestSQLiteConcurrentWriteTransactions(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, "sqlite://"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err = database.ExecContext(ctx, "CREATE TABLE n (v INTEGER)"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Go(func() {
			errs <- database.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
				var count int
				if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM n").Scan(&count); err != nil {
					return err
				}
				_, err := tx.ExecContext(ctx, "INSERT INTO n VALUES (?)", count)
				return err
			})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}
