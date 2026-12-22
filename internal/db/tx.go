package db

import (
	"context"

	"github.com/uptrace/bun"
)

type txKey struct{}

// WithTx returns a context that carries tx to code using Conn.
func WithTx(ctx context.Context, tx bun.Tx) context.Context {
	return context.WithValue(ctx, txKey{}, tx)
}

// Tx returns the transaction ctx carries.
func Tx(ctx context.Context) (tx bun.Tx, ok bool) {
	tx, ok = ctx.Value(txKey{}).(bun.Tx)
	return tx, ok
}

// Conn returns the transaction ctx carries, or else database.
func Conn(ctx context.Context, database *bun.DB) bun.IDB {
	if tx, ok := Tx(ctx); ok {
		return tx
	}
	return database
}
