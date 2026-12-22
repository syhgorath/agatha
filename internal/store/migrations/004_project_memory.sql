-- 004: Oturumlar arası proje hafızası (Faz 3b). Model "remember" aracıyla,
-- kullanıcının onayladığı kısa notları kaydeder; aynı workspace'te açılan
-- sonraki oturumlara güvenilmez veri olarak verilir. Notlar redakte edilir.
CREATE TABLE project_memory (
    id TEXT PRIMARY KEY,
    workspace_path TEXT NOT NULL,
    note TEXT NOT NULL,
    session_id TEXT,
    created_at TIMESTAMP NOT NULL
);

CREATE INDEX idx_memory_workspace ON project_memory(workspace_path, created_at);
