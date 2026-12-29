-- 006: Konsey oturumları (Faz 4d). Turlar ve karar defteri tek JSON
-- belgesindedir; version iki sürecin birbirinin yazdığını ezmesini önler.
CREATE TABLE councils (
    id TEXT PRIMARY KEY,
    workspace_path TEXT NOT NULL,
    version INTEGER NOT NULL,
    body_json TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL
);

CREATE INDEX idx_councils_workspace ON councils(workspace_path, created_at);
