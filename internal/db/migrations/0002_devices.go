package migrations

func init() {
	Migrations.MustRegister(execSQL(devicesUp), execSQL(devicesDown))
}

// Tablet-facing credentials are per-device capabilities, never Onyx account
// credentials. Enrollment codes are short-lived human-entered pairings.
const devicesUp = `
CREATE TABLE devices (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	model TEXT NOT NULL DEFAULT '',
	mac TEXT NOT NULL DEFAULT '',
	token_hash TEXT,
	identity_hint TEXT NOT NULL DEFAULT '',
	account TEXT NOT NULL UNIQUE,
	login_hash TEXT NOT NULL,
	companion_hash TEXT NOT NULL,
	bearer_hash TEXT,
	bearer_expires BIGINT,
	installation_id TEXT UNIQUE,
	requested_channels TEXT NOT NULL DEFAULT '[]',
	created_at BIGINT NOT NULL,
	last_seen_at BIGINT NOT NULL
);
CREATE INDEX devices_user ON devices (user_id);
CREATE TABLE enrollment_codes (
	code_hash TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	expires_at BIGINT NOT NULL,
	used_at BIGINT
);
CREATE INDEX enrollment_codes_user ON enrollment_codes (user_id);
CREATE TABLE device_grants (
	id TEXT PRIMARY KEY,
	device_id TEXT NOT NULL REFERENCES devices (id) ON DELETE CASCADE,
	kind TEXT NOT NULL,
	secret TEXT NOT NULL DEFAULT '',
	security_token TEXT NOT NULL DEFAULT '',
	backend_session_id TEXT NOT NULL DEFAULT '',
	backend_expires_at BIGINT,
	expires_at BIGINT NOT NULL
);
CREATE INDEX device_grants_device ON device_grants (device_id);
CREATE TABLE objects (
	user_id TEXT NOT NULL,
	native_key TEXT NOT NULL,
	sha256 TEXT NOT NULL,
	md5 TEXT NOT NULL,
	bytes BIGINT NOT NULL,
	content_type TEXT NOT NULL,
	updated_at BIGINT NOT NULL,
	PRIMARY KEY (user_id, native_key)
);
CREATE INDEX objects_user ON objects (user_id);
`

const devicesDown = `
DROP TABLE objects;
DROP TABLE device_grants;
DROP TABLE enrollment_codes;
DROP TABLE devices;
`
