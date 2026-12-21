package migrations

func init() { Migrations.MustRegister(execSQL(demoUp), execSQL(demoDown)) }

// demo marks accounts made by "floox demo seed", which "floox demo purge" removes.
const demoUp = `
ALTER TABLE users ADD COLUMN demo BOOLEAN NOT NULL DEFAULT FALSE;
`
const demoDown = `
ALTER TABLE users DROP COLUMN demo;
`
