package migrations

func init() { Migrations.MustRegister(execSQL(aiUp), execSQL(aiDown)) }

const aiUp = `
CREATE TABLE ai_conversations (
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 id TEXT NOT NULL,
 name TEXT NOT NULL,
 doc_id TEXT NOT NULL,
 created_at BIGINT NOT NULL,
 updated_at BIGINT NOT NULL,
 PRIMARY KEY (user_id, id)
);
CREATE INDEX ai_conversations_user_created ON ai_conversations(user_id, created_at);
CREATE TABLE ai_records (
 user_id TEXT NOT NULL,
 id TEXT NOT NULL,
 conversation_id TEXT NOT NULL,
 account TEXT NOT NULL,
 action TEXT NOT NULL,
 content TEXT NOT NULL,
 engine TEXT NOT NULL,
 model TEXT NOT NULL,
 highlight_text TEXT NOT NULL,
 highlight_around_context TEXT NOT NULL,
 status INTEGER NOT NULL,
 user_record TEXT NOT NULL,
 created_at BIGINT NOT NULL,
 updated_at BIGINT NOT NULL,
 PRIMARY KEY (user_id, id),
 FOREIGN KEY (user_id, conversation_id) REFERENCES ai_conversations(user_id, id) ON DELETE CASCADE
);
CREATE INDEX ai_records_conversation ON ai_records(user_id, conversation_id, created_at);
CREATE TABLE ai_minutes (
 ticket TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 status INTEGER NOT NULL,
 result TEXT NOT NULL,
 created_at BIGINT NOT NULL
);
`
const aiDown = `
DROP TABLE ai_minutes;
DROP TABLE ai_records;
DROP TABLE ai_conversations;
`
