package dbtest

import (
	"context"
	"github.com/depau/floox/internal/db"
	"testing"
)

func TestOpen(t *testing.T) {
	first := Open(t)
	second := Open(t)
	ctx := context.Background()
	if _, err := first.ExecContext(ctx, "INSERT INTO users (id,email,name,is_admin,created_at,updated_at) VALUES ('a','alice@example.test','Alice',TRUE,1,1)"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := second.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("databases not isolated")
	}
	if err := db.Migrate(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := first.ExecContext(ctx, "INSERT INTO sessions(id_hash,user_id,csrf,created_at,expires_at) VALUES ('hash','a','token',1,2)"); err != nil {
		t.Fatal(err)
	}
	if _, err := first.ExecContext(ctx, "DELETE FROM users WHERE id='a'"); err != nil {
		t.Fatal(err)
	}
	if err := first.QueryRowContext(ctx, "SELECT count(*) FROM sessions").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("sessions did not cascade")
	}
	// New pooled connections must use the same schema and SQLite pragmas.
	c1, err := first.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	c2, err := first.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if err = c2.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if _, err = c2.ExecContext(ctx, "INSERT INTO sessions(id_hash,user_id,csrf,created_at,expires_at) VALUES ('bad','unknown','token',1,2)"); err == nil {
		t.Fatal("foreign keys disabled")
	}
}
