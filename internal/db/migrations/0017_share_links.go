package migrations

func init() { Migrations.MustRegister(execSQL(shareLinksUp), execSQL(shareLinksDown)) }

// share_links are the public links behind the tablets' QR codes. A link names
// the file's content (sha256), not the stored object: it keeps serving that
// file when the tablet uploads another one with the same name, and the blob GC
// keeps the content while the row exists.
const shareLinksUp = `
CREATE TABLE share_links (
 token_hash TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 native_key TEXT NOT NULL,
 sha256 TEXT NOT NULL,
 bytes BIGINT NOT NULL,
 expires_at BIGINT NOT NULL
);
CREATE INDEX share_links_user ON share_links(user_id, native_key);
`
const shareLinksDown = `
DROP TABLE share_links;
`
