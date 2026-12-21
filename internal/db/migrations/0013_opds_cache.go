package migrations

func init() { Migrations.MustRegister(execSQL(opdsCacheUp), execSQL(opdsCacheDown)) }

// opds_cache keeps fetched OPDS feeds across restarts. url_key holds the URL
// and a hash of the credentials, so one account's feed never serves another.
const opdsCacheUp = `
CREATE TABLE opds_cache (
 url_key TEXT PRIMARY KEY, scope TEXT NOT NULL, base_url TEXT NOT NULL, body TEXT NOT NULL,
 etag TEXT NOT NULL, last_modified TEXT NOT NULL, kind INTEGER NOT NULL, size BIGINT NOT NULL,
 fetched_at BIGINT NOT NULL, expires_at BIGINT NOT NULL
);
CREATE INDEX opds_cache_scope ON opds_cache(scope);
CREATE INDEX opds_cache_fetched ON opds_cache(fetched_at);
`
const opdsCacheDown = `
DROP TABLE opds_cache;
`
