-- 005: Planlar (Faz 4c). Düğümler tek JSON belgesindedir: her zaman birlikte
-- okunur ve yazılırlar. version, iki sürecin birbirinin yazdığını ezmesini
-- önler; owner_*, planı o an çalıştıran süreçtir.
CREATE TABLE plans (
    id TEXT PRIMARY KEY,
    workspace_path TEXT NOT NULL,
    version INTEGER NOT NULL,
    body_json TEXT NOT NULL,
    owner_pid INTEGER NOT NULL DEFAULT 0,
    owner_started TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL
);

CREATE INDEX idx_plans_workspace ON plans(workspace_path, created_at);
