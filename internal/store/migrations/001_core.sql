-- 001: Faz 2 çekirdek tabloları (docs/architecture/03-data-schema-concurrency-events.md §2).
-- DAG, karar defteri ve artifact tabloları ilgili fazlarda ayrı migration'larla eklenir.

CREATE TABLE sessions (
    id TEXT PRIMARY KEY,
    trace_id TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('active', 'paused', 'completed', 'failed', 'abandoned')),
    model_profile TEXT NOT NULL,
    workspace_path TEXT NOT NULL,
    parent_session_id TEXT REFERENCES sessions(id) ON DELETE SET NULL,
    archived_at TIMESTAMP
);

-- Büyük PTY çıktıları veritabanına girmez.
CREATE TABLE events (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    trace_id TEXT NOT NULL,
    version INTEGER NOT NULL,
    ts TIMESTAMP NOT NULL,
    kind TEXT NOT NULL,
    payload_json TEXT NOT NULL
);

CREATE TABLE tool_calls (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    tool_name TEXT NOT NULL,
    args_hash TEXT NOT NULL,
    args_json TEXT NOT NULL,
    exit_code INTEGER,
    duration_ms INTEGER,
    truncated INTEGER DEFAULT 0,
    full_log_path TEXT,
    approved_by TEXT,
    approval_decision TEXT,
    ts TIMESTAMP NOT NULL
);

CREATE TABLE approvals (
    id TEXT PRIMARY KEY,
    tool_call_id TEXT NOT NULL REFERENCES tool_calls(id) ON DELETE CASCADE,
    decision TEXT NOT NULL CHECK (decision IN ('approved', 'rejected', 'expired')),
    actor TEXT NOT NULL,
    scope TEXT NOT NULL,
    expires_at TIMESTAMP,
    ts TIMESTAMP NOT NULL
);

CREATE TABLE token_usage (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    node_id TEXT,
    model TEXT NOT NULL,
    provider TEXT NOT NULL,
    ring1_tokens INTEGER DEFAULT 0,
    ring2_tokens INTEGER DEFAULT 0,
    ring3_tokens INTEGER DEFAULT 0,
    overhead_tokens INTEGER DEFAULT 0,
    prompt_tokens INTEGER NOT NULL,
    completion_tokens INTEGER NOT NULL,
    ts TIMESTAMP NOT NULL
);

CREATE TABLE checkpoints (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    git_ref TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    reason TEXT NOT NULL
);

CREATE INDEX idx_sessions_status ON sessions(status, archived_at);
CREATE INDEX idx_events_session_ts ON events(session_id, ts ASC);
CREATE INDEX idx_tokens_session ON token_usage(session_id);
CREATE INDEX idx_tools_session ON tool_calls(session_id, ts);
