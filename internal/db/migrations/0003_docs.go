package migrations

func init() {
	Migrations.MustRegister(execSQL(docsUp), execSQL(docsDown))
}

const docsUp = `
CREATE TABLE docs (
	user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	doc_id TEXT NOT NULL,
	db_id TEXT NOT NULL,
	type TEXT NOT NULL,
	rev TEXT NOT NULL,
	deleted BOOLEAN NOT NULL,
	title TEXT NOT NULL,
	parent TEXT NOT NULL,
	fingerprint TEXT NOT NULL,
	path TEXT NOT NULL,
	status TEXT NOT NULL,
	body TEXT NOT NULL,
	updated_at BIGINT NOT NULL,
	PRIMARY KEY (user_id, doc_id)
);
CREATE INDEX docs_user_type ON docs (user_id, type);
CREATE INDEX docs_user_fingerprint ON docs (user_id, fingerprint);
CREATE TABLE journal_state (
	name TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

const docsDown = `
DROP TABLE journal_state;
DROP TABLE docs;
`
