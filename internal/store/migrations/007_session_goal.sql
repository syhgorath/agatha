-- 007: Kalıcı hedef. Oturum bu komut geçmeden bitmez; yarıda kalan oturum
-- aynı hedefle sürdürülür.
ALTER TABLE sessions ADD COLUMN goal TEXT NOT NULL DEFAULT '';
