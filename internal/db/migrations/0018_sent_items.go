package migrations

func init() { Migrations.MustRegister(execSQL(sentItemsUp), execSQL(sentItemsDown)) }

// sent_items remembers who sent a user a book or notebook. item_id is its native
// uniqueId. Tablets drop record fields they don't know, so it can't live there.
const sentItemsUp = `
CREATE TABLE sent_items (
	user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	item_id TEXT NOT NULL,
	sender_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	PRIMARY KEY (user_id, item_id)
);
`
const sentItemsDown = `
DROP TABLE sent_items;
`
