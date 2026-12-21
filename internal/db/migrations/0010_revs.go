package migrations

func init() {
	Migrations.MustRegister(execSQL(revsUp), execSQL(revsDown))
}

// revs holds each user's revision trees. The current revision of a document
// is the one row with seq > 0; superseded ancestors keep seq 0 and no body.
const revsUp = `
CREATE TABLE revs (
	user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	doc_id TEXT NOT NULL,
	rev_id TEXT NOT NULL,
	parent_rev TEXT NOT NULL,
	deleted BOOLEAN NOT NULL,
	body TEXT,
	seq BIGINT NOT NULL,
	PRIMARY KEY (user_id, doc_id, rev_id)
);
CREATE INDEX revs_user_seq ON revs (user_id, seq);
CREATE TABLE checkpoints (
	user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	client TEXT NOT NULL,
	rev TEXT NOT NULL,
	body TEXT NOT NULL,
	PRIMARY KEY (user_id, client)
);
`

const revsDown = `
DROP TABLE checkpoints;
DROP TABLE revs;
`
