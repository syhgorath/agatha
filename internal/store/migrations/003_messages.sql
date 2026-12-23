-- 003: Kalıcı konuşma geçmişi (Faz 3b). Yarım kalan oturumun yeniden
-- başlatmadan sonra sürdürülebilmesi için motorun mesaj listesi tutulur.
-- İçerik yazılmadan önce redakte edilir; araç çıktıları zaten redakte edilmiştir.
CREATE TABLE messages (
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    seq INTEGER NOT NULL,
    role TEXT NOT NULL,
    message_json TEXT NOT NULL,
    PRIMARY KEY (session_id, seq)
);

-- Sürdürmede aynı araç setiyle kurulabilmesi için.
ALTER TABLE sessions ADD COLUMN read_only INTEGER NOT NULL DEFAULT 0;
