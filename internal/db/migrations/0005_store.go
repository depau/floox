package migrations

func init() { Migrations.MustRegister(execSQL(storeUp), execSQL(storeDown)) }

const storeUp = `
CREATE TABLE catalogues (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, url TEXT NOT NULL,
 username TEXT NOT NULL, password_enc TEXT NOT NULL, created_at BIGINT NOT NULL
);
CREATE TABLE sources (
 id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 name TEXT NOT NULL, opds_url TEXT NOT NULL, username TEXT NOT NULL, password_enc TEXT NOT NULL,
 in_library BOOLEAN NOT NULL, in_store BOOLEAN NOT NULL, kosync_enabled BOOLEAN NOT NULL,
 kosync_url TEXT NOT NULL, kosync_username TEXT NOT NULL, kosync_password_enc TEXT NOT NULL,
 created_at BIGINT NOT NULL
);
CREATE INDEX sources_user ON sources(user_id);
CREATE TABLE external_books (
 id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 source_id TEXT NOT NULL, opds_id TEXT NOT NULL, title TEXT NOT NULL, author TEXT NOT NULL,
 fingerprint TEXT NOT NULL, koreader_md5 TEXT NOT NULL, size BIGINT NOT NULL,
 format TEXT NOT NULL, download_url TEXT NOT NULL, doc_id TEXT NOT NULL, oss_key TEXT NOT NULL,
 added_at BIGINT NOT NULL,
 UNIQUE(user_id, source_id, opds_id, format)
);
CREATE INDEX external_books_doc ON external_books(user_id, doc_id);
CREATE INDEX external_books_object ON external_books(user_id, oss_key);
CREATE TABLE store_entries (
 id TEXT PRIMARY KEY, source_id TEXT NOT NULL, owner_id TEXT NOT NULL,
 opds_id TEXT NOT NULL, match_key TEXT NOT NULL, metadata TEXT NOT NULL,
 UNIQUE(source_id, opds_id)
);
CREATE INDEX store_entries_match ON store_entries(match_key);
CREATE TABLE store_links (
 token_hash TEXT PRIMARY KEY, device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
 expires_at BIGINT NOT NULL
);
CREATE TABLE store_sessions (
 token_hash TEXT PRIMARY KEY, device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
 csrf TEXT NOT NULL, expires_at BIGINT NOT NULL
);
`
const storeDown = `
DROP TABLE store_sessions;
DROP TABLE store_links;
DROP TABLE store_entries;
DROP TABLE external_books;
DROP TABLE sources;
DROP TABLE catalogues;
`
