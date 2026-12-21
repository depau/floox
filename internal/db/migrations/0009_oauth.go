package migrations

func init() { Migrations.MustRegister(execSQL(oauthUp), execSQL(oauthDown)) }

const oauthUp = `
CREATE TABLE oauth_clients (
 id TEXT PRIMARY KEY,
 name TEXT NOT NULL,
 redirect_uris TEXT NOT NULL,
 created_at BIGINT NOT NULL
);
CREATE TABLE oauth_codes (
 code_hash TEXT PRIMARY KEY,
 client_id TEXT NOT NULL REFERENCES oauth_clients(id) ON DELETE CASCADE,
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 redirect_uri TEXT NOT NULL,
 challenge TEXT NOT NULL,
 expires_at BIGINT NOT NULL
);
CREATE TABLE oauth_tokens (
 token_hash TEXT PRIMARY KEY,
 refresh BOOLEAN NOT NULL,
 client_id TEXT NOT NULL REFERENCES oauth_clients(id) ON DELETE CASCADE,
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 expires_at BIGINT NOT NULL
);
CREATE INDEX oauth_tokens_user ON oauth_tokens(user_id, client_id);
`
const oauthDown = `
DROP TABLE oauth_tokens;
DROP TABLE oauth_codes;
DROP TABLE oauth_clients;
`
