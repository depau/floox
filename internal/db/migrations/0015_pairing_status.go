package migrations

func init() { Migrations.MustRegister(execSQL(pairingStatusUp), execSQL(pairingStatusDown)) }

// enrollment_codes.device_id is the tablet that redeemed the code; opened_at is
// when the code's short page was first opened.
const pairingStatusUp = `
ALTER TABLE enrollment_codes ADD COLUMN device_id TEXT;
ALTER TABLE enrollment_codes ADD COLUMN opened_at BIGINT;
`
const pairingStatusDown = `
ALTER TABLE enrollment_codes DROP COLUMN device_id;
ALTER TABLE enrollment_codes DROP COLUMN opened_at;
`
