package migrations

func init() { Migrations.MustRegister(execSQL(extrasUp), execSQL(extrasDown)) }

const extrasUp = `
ALTER TABLE users ADD COLUMN onyx_templates BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN onyx_dictionary BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN translate_bing BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE users ADD COLUMN translate_google BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN google_key_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN translate_synced BOOLEAN NOT NULL DEFAULT FALSE;
CREATE TABLE extras_assets (
 id TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 kind TEXT NOT NULL,
 name TEXT NOT NULL,
 oss_key TEXT NOT NULL,
 format TEXT NOT NULL,
 content_type TEXT NOT NULL,
 md5 TEXT NOT NULL,
 bytes BIGINT NOT NULL,
 width INTEGER NOT NULL DEFAULT 0,
 height INTEGER NOT NULL DEFAULT 0,
 created_at BIGINT NOT NULL
);
CREATE INDEX extras_assets_user_kind ON extras_assets(user_id, kind, created_at);
CREATE TABLE extras_backups (
 id TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 package TEXT NOT NULL,
 device_mac TEXT NOT NULL,
 name TEXT NOT NULL,
 created_at BIGINT NOT NULL,
 updated_at BIGINT NOT NULL,
 UNIQUE(user_id, package, device_mac)
);
CREATE TABLE extras_backup_files (
 id TEXT PRIMARY KEY,
 backup_id TEXT NOT NULL REFERENCES extras_backups(id) ON DELETE CASCADE,
 filename TEXT NOT NULL,
 oss_key TEXT NOT NULL,
 url TEXT NOT NULL,
 md5 TEXT NOT NULL,
 bytes BIGINT NOT NULL,
 version TEXT NOT NULL,
 device_name TEXT NOT NULL,
 created_at BIGINT NOT NULL
);
`
const extrasDown = `
DROP TABLE extras_backup_files;
DROP TABLE extras_backups;
DROP TABLE extras_assets;
ALTER TABLE users DROP COLUMN translate_synced;
ALTER TABLE users DROP COLUMN google_key_enc;
ALTER TABLE users DROP COLUMN translate_google;
ALTER TABLE users DROP COLUMN translate_bing;
ALTER TABLE users DROP COLUMN onyx_dictionary;
ALTER TABLE users DROP COLUMN onyx_templates;
`
