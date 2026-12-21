package migrations

func init() { Migrations.MustRegister(execSQL(dropGatewayUp), execSQL(dropGatewayDown)) }

// The built-in replicator replaced Sync Gateway: its changes-feed cursor and the
// per-grant gateway sessions are unused.
const dropGatewayUp = `
DROP TABLE journal_state;
ALTER TABLE device_grants DROP COLUMN backend_session_id;
ALTER TABLE device_grants DROP COLUMN backend_expires_at;
`

const dropGatewayDown = `
CREATE TABLE journal_state (name TEXT PRIMARY KEY, value TEXT NOT NULL);
ALTER TABLE device_grants ADD COLUMN backend_session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE device_grants ADD COLUMN backend_expires_at BIGINT;
`
