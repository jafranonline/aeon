-- Aeon Cloud — fixed physical schema. Domain schemas are DATA, not DDL:
-- new life domains are rows in `collections`, never migrations.

CREATE TABLE collections (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  slug TEXT NOT NULL UNIQUE,
  description TEXT NOT NULL DEFAULT '',
  fields TEXT NOT NULL, -- JSON array: [{name, type: str|num|bool|date|ref, required?, ref?, description?}]
  version INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE records (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  collection_id INTEGER NOT NULL REFERENCES collections(id),
  slug TEXT,                -- human handle for named entities ("pulsar"); NULL for event rows
  data TEXT NOT NULL,       -- JSON, validated against the collection's field spec
  occurred_at TEXT,         -- ISO 8601; when the event happened (not when it was logged)
  created_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX idx_records_slug ON records(collection_id, slug) WHERE slug IS NOT NULL;
CREATE INDEX idx_records_coll_time ON records(collection_id, occurred_at);

CREATE TABLE relations (
  from_record INTEGER NOT NULL REFERENCES records(id),
  to_record INTEGER NOT NULL REFERENCES records(id),
  rel_type TEXT NOT NULL DEFAULT 'belongs_to',
  PRIMARY KEY (from_record, to_record, rel_type)
);

CREATE INDEX idx_relations_to ON relations(to_record);

CREATE TABLE messages (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  chat_id TEXT NOT NULL,
  role TEXT NOT NULL CHECK (role IN ('user', 'assistant')),
  content TEXT NOT NULL,
  created_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX idx_messages_chat ON messages(chat_id, id);

-- Seed collection: reminders (swept by the cron trigger).
INSERT INTO collections (slug, description, fields) VALUES (
  'reminders',
  'One-shot reminders. due_at is ISO 8601 UTC. The system notifies the user when due_at passes, then sets notified=true. Set done=true when the user completes or cancels it.',
  '[{"name":"title","type":"str","required":true},
    {"name":"due_at","type":"date","required":true},
    {"name":"notes","type":"str"},
    {"name":"done","type":"bool"},
    {"name":"notified","type":"bool"}]'
);
