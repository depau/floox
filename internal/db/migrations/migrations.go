package migrations

import (
	"context"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/migrate"
	"strings"
)

var Migrations = migrate.NewMigrations()

// SQL registered here contains plain DDL; semicolons delimit statements.
func execSQL(text string) migrate.MigrationFunc {
	return func(ctx context.Context, database *bun.DB) error {
		return database.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
			for _, statement := range strings.Split(text, ";") {
				if strings.TrimSpace(statement) == "" {
					continue
				}
				if _, err := tx.ExecContext(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		})
	}
}
