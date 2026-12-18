CREATE TABLE IF NOT EXISTS resource (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    kind TEXT NOT NULL,
    key TEXT NOT NULL,
    value TEXT NOT NULL,
    meta TEXT,
    UNIQUE(kind, key)
);
CREATE INDEX IF NOT EXISTS idx_kind ON resource(kind);
CREATE INDEX IF NOT EXISTS idx_key ON resource(key);
CREATE INDEX IF NOT EXISTS idx_kind_key ON resource(kind, key);
