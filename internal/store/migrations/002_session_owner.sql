-- 002: Oturumu çalıştıran sürecin kimliği (çökme kurtarma, docs/architecture/03 §3).
-- PID yeniden kullanımına karşı PID ile birlikte sürecin başlangıç zamanı tutulur.
ALTER TABLE sessions ADD COLUMN owner_pid INTEGER;
ALTER TABLE sessions ADD COLUMN owner_started TEXT;
