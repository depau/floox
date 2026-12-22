package web

import (
	"context"
	"database/sql"
	"errors"

	"github.com/uptrace/bun"
)

// Person is another user of this server, as shown to someone sending something.
type Person struct{ ID, Name string }

// ErrNoPerson refuses sending to oneself or to an account that isn't there.
var ErrNoPerson = errors.New("That person has no account here. Nothing was sent.")

// People lists the users userID can send something to.
func People(ctx context.Context, database bun.IDB, userID string) ([]Person, error) {
	var out []Person
	err := database.NewSelect().Table("users").Column("id", "name").Where("id <> ?", userID).OrderExpr("LOWER(name), id").Scan(ctx, &out)
	return out, err
}

// CheckPerson answers ErrNoPerson unless from can send something to the user to.
func CheckPerson(ctx context.Context, database bun.IDB, from, to string) error {
	ok, err := database.NewSelect().Table("users").Where("id = ? AND id <> ?", to, from).Exists(ctx)
	if err == nil && !ok {
		err = ErrNoPerson
	}
	return err
}

// RecordSent remembers that from sent the user to a book or notebook, by its native ID.
func RecordSent(ctx context.Context, database bun.IDB, from, to, item string) error {
	_, err := database.ExecContext(ctx, "INSERT INTO sent_items (user_id, item_id, sender_id) VALUES (?, ?, ?)", to, item, from)
	return err
}

// SentBy names who sent the user a book or notebook, "" when nobody did or
// their account is gone.
func SentBy(ctx context.Context, database bun.IDB, userID, item string) (string, error) {
	var name string
	err := database.QueryRowContext(ctx, "SELECT u.name FROM sent_items s JOIN users u ON u.id = s.sender_id WHERE s.user_id = ? AND s.item_id = ?", userID, item).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return name, err
}
