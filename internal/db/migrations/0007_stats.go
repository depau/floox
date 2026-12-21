package migrations

func init() { Migrations.MustRegister(execSQL(statsUp), execSQL(statsDown)) }

// reading_events keeps the tablets' OnyxStatisticsModel rows. A row is keyed
// by the tablet's own (mac, uuid); device_id has no foreign key so history
// survives removing a tablet.
const statsUp = `
CREATE TABLE reading_events (
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 mac TEXT NOT NULL,
 uuid TEXT NOT NULL,
 device_id TEXT NOT NULL,
 row_id BIGINT NOT NULL,
 doc_id TEXT NOT NULL,
 md5 TEXT NOT NULL,
 type INTEGER NOT NULL,
 at BIGINT NOT NULL,
 duration_ms BIGINT NOT NULL,
 title TEXT NOT NULL,
 name TEXT NOT NULL,
 author TEXT NOT NULL,
 chapter TEXT NOT NULL,
 position TEXT NOT NULL,
 org_text TEXT NOT NULL,
 note TEXT NOT NULL,
 progress TEXT NOT NULL,
 hidden BOOLEAN NOT NULL,
 updated_at BIGINT NOT NULL,
 PRIMARY KEY (user_id, mac, uuid)
);
CREATE INDEX reading_events_at ON reading_events(user_id, type, at);
CREATE INDEX reading_events_doc ON reading_events(user_id, doc_id);
`
const statsDown = `
DROP TABLE reading_events;
`
