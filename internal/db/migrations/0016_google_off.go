package migrations

func init() { Migrations.MustRegister(execSQL(googleOffUp), execSQL(googleOffDown)) }

// users.google_off is set by users who turn Google translation off while the
// server provides a key, which turns it on for everyone else.
const googleOffUp = `
ALTER TABLE users ADD COLUMN google_off BOOLEAN NOT NULL DEFAULT FALSE;
`
const googleOffDown = `
ALTER TABLE users DROP COLUMN google_off;
`
