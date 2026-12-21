package migrations

func init() { Migrations.MustRegister(execSQL(appearanceUp), execSQL(appearanceDown)) }

// users.appearance is "", "light" or "dark"; "" follows the browser.
const appearanceUp = `
ALTER TABLE users ADD COLUMN appearance TEXT NOT NULL DEFAULT '';
`
const appearanceDown = `
ALTER TABLE users DROP COLUMN appearance;
`
