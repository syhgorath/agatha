# Çekirdek Veri Şeması (SQLite), Daemon Concurrency Modeli ve Typed Event Bus

Sistem mimarisinin kalıcılık katmanı, eşzamanlı çalışma runtime'ı ve katmanlar arası olay iletişim mimarisi için Teknik Tasarım Dokümanı.

## 1. Amaç ve Kapsam

Bu doküman, sistem mimarisinin Faz 2 geliştirme aşamasına geçmeden önce kod tabanındaki mimari borç ve geriye dönük uyumsuzluk (rework) risklerini bertaraf etmek amacıyla hazırlanmıştır. Mimari istikrarı sağlamak adına aşağıdaki ana bileşenler kesin sınırlarıyla tanımlanmıştır:

- **Kalıcılık Katmanı (SQLite WAL):** CGO bağımlılığı olmayan saf Go sürücüsü ile yüksek performanslı, transactional kalıcılık mimarisi.
- **Eşzamanlılık ve Aktör Modeli (Daemon Concurrency):** Oturum bazlı izolasyon, backpressure ve kaynak sınırlamaları içeren eşzamanlılık runtime'ı.
- **Tip Korumalı Olay Veri Yolu (**`internal/events`**):** Katmanlar arası asenkron iletişimi ve izlenebilirliği (tracing) güvenceye alan versiyonlu event bus.
- **Yapılandırma Öncelik Hiyerarşisi (Config Precedence):** Katmanlı konfigürasyon yönetimi ve hot-reload mekanizmasının kapsamı.
## 2. SQLite Sürücü Seçimi, PRAGMA Seti ve Çekirdek Tablo Şemaları

### Sürücü Kararı ve Konfigürasyon

Dağıtım karmaşıklığını en aza indirmek ve `CGO_ENABLED=0` ile tek bir statik ikili (single binary) derleme hedefini korumak amacıyla saf Go SQLite sürücüsü olan `modernc.org/sqlite` tercih edilmiştir.

Veritabanı bağlantısı açılırken eşzamanlı erişim güvenliğini ve okuma/yazma başarımını artırmak için aşağıdaki PRAGMA seti zorunlu olarak uygulanır:

```sql
PRAGMA journal_mode = WAL;
PRAGMA busy_timeout = 5000;
PRAGMA foreign_keys = ON;
PRAGMA synchronous = NORMAL;
```

### Şema Göç Yönetimi (Schema Migrations)

Veritabanı şema güncellemeleri `embed.FS` ile ikili dosyaya gömülü SQL dosyaları üzerinden yürütülür. Migration durumları aşağıdaki tablo ile izlenir:

```sql
CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER PRIMARY KEY,
    applied_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP NOT NULL
);
```

### DDL Çekirdek Tablo Şemaları

> **Uygulama notu (Faz 2c):** Faz 2'de kullanılan tablolar (`sessions`, `events`, `tool_calls`, `approvals`, `token_usage`, `checkpoints`) ve indeksleri [`internal/store/migrations/001_core.sql`](../../internal/store/migrations/001_core.sql) ile kurulur. `decisions`, `dag_*` ve `artifacts` tabloları ilgili fazlarda (Faz 4/6) ayrı migration'larla eklenecektir. `sessions.status` 24 saat devam ettirilmeyen `PAUSED` oturumlar için `abandoned` değerini de kabul eder. Faz 3b: `003_messages.sql` kalıcı konuşma geçmişi için `messages(session_id, seq, role, message_json)` tablosunu ve `sessions.read_only` sütununu ekler; geçmişi kayıtlı oturumlar çökme sonrası `paused` kalır ve `agentd --resume` ile sürdürülür. Faz 4c planları tek `plans` tablosunda tutar ([`005_plans.sql`](../../internal/store/migrations/005_plans.sql)); `dag_*` ve `artifacts` kurulmadı.

```sql
-- Oturum Yönetimi Tablosu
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

-- Olay Günlüğü Tablosu (Büyük PTY çıktıları veritabanına girmez, harici dosya yolu tutulur)
CREATE TABLE events (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    trace_id TEXT NOT NULL,
    version INTEGER NOT NULL,
    ts TIMESTAMP NOT NULL,
    kind TEXT NOT NULL,
    payload_json TEXT NOT NULL
);

-- Araç Çağrıları (Tool Calls)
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

-- Onay İzleme Tablosu
CREATE TABLE approvals (
    id TEXT PRIMARY KEY,
    tool_call_id TEXT NOT NULL REFERENCES tool_calls(id) ON DELETE CASCADE,
    decision TEXT NOT NULL CHECK (decision IN ('approved', 'rejected', 'expired')),
    actor TEXT NOT NULL,
    scope TEXT NOT NULL,
    expires_at TIMESTAMP,
    ts TIMESTAMP NOT NULL
);

-- Karar Defteri (Architectural & Agentic Decisions)
CREATE TABLE decisions (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    topic TEXT NOT NULL,
    decision TEXT NOT NULL,
    rationale TEXT NOT NULL,
    alternatives_json TEXT,
    status TEXT NOT NULL,
    ts TIMESTAMP NOT NULL
);

-- DAG (Directed Acyclic Graph) Çalıştırma İzleme
CREATE TABLE dag_runs (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    status TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    completed_at TIMESTAMP
);

CREATE TABLE dag_nodes (
    id TEXT PRIMARY KEY,
    run_id TEXT NOT NULL REFERENCES dag_runs(id) ON DELETE CASCADE,
    node_name TEXT NOT NULL,
    status TEXT NOT NULL,
    started_at TIMESTAMP,
    ended_at TIMESTAMP
);

CREATE TABLE dag_edges (
    from_id TEXT NOT NULL REFERENCES dag_nodes(id) ON DELETE CASCADE,
    to_id TEXT NOT NULL REFERENCES dag_nodes(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    PRIMARY KEY (from_id, to_id)
);

-- Çıktı ve Cache Yönetimi (Artifacts)
CREATE TABLE artifacts (
    id TEXT PRIMARY KEY,
    run_id TEXT NOT NULL REFERENCES dag_runs(id) ON DELETE CASCADE,
    node_id TEXT NOT NULL REFERENCES dag_nodes(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    summary TEXT,
    file_path TEXT NOT NULL,
    content_hash TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL
);

-- Harcanan Jeton (Token) Kullanım Takibi
CREATE TABLE token_usage (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    node_id TEXT REFERENCES dag_nodes(id) ON DELETE SET NULL,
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

-- Durum Kurtarma Noktaları (Checkpoints)
CREATE TABLE checkpoints (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    git_ref TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    reason TEXT NOT NULL
);
```

### Performans İndeksleri ve Arşivleme Politikası

| Tablo | İndeks Adı | Hedef Kolonlar | Kullanım Amacı |
| --- | --- | --- | --- |
| `sessions` | `idx_sessions_status` | `status`, `archived_at` | Aktif ve arşivlenmemiş oturumları hızlı sorgulama |
| `events` | `idx_events_session_ts` | `session_id`, `ts ASC` | Oturum olay akışını kronolojik sıralı çekme |
| `artifacts` | `idx_artifacts_hash` | `content_hash` | Deterministik özet ve çıktı cache kontrolü |
| `token_usage` | `idx_tokens_session` | `session_id` | Oturum bazlı maliyet ve jeton analizi |
| `tool_calls` | `idx_tools_session` | `session_id`, `ts` | Oturum araç çağrı geçmişini sıralama |

**Soft-Archive Politikası:** Silme işlemleri yerine `sessions.archived_at` alanı güncellenir. `archived_at IS NOT NULL` olan oturumlar salt-okunur kabul edilir ve aktif runtime bellek süreçlerinden düşürülür.

## 3. Daemon Concurrency Modeli

Daemon eşzamanlılık mimarisi; Aktör Modeli (Actor-Style), kaynak sınırlayıcı semaforlar ve katı bir backpressure mekanizması üzerine inşa edilmiştir.

```
İstemci (CLI/TUI) 
    │
    │ Command Queue (chan Command cap=8)
    ▼
┌────────────────────────────────────────────────────────┐
│ Session Actor (Per-Session Goroutine)                  │
│                                                        │
│  ├── Worktree Lease Lock (Bellek içi dizin kilidi)     │
│  └── Semaphore Acquisition:                            │
│       ├── llmSem (Ollama / OpenAI / Anthropic)         │
│       ├── ptySem (Terminal simülasyonu)                │
│       ├── diskSem (Worktree I/O)                       │
│       └── dagWorkerSem (Paralel yaprak sınırı)         │
└────────────────────────────────────────────────────────┘
```

### Oturum İçi Single-Flight ve Backpressure

- Her oturum, yaşam döngüsü boyunca **tek bir aktör goroutine** tarafından yönetilir.
- Aktöre gelen istekler `chan Command` (kapasite: 8) üzerinden iletilir.
- Kuyruk dolduğunda aktör gelen yeni istekleri bloklamaz; derhal istemciye `ERR_BUSY` hatası dönülür ve yanıt başlığında `retry_after_ms` değeri bildirilir.
### Kaynak Semaforları (Global Semaphores)

Sistem kaynaklarının aşırı kullanımını önlemek amacıyla global düzeyde semaforlar (buffered channel) tanımlanmıştır:

1. `llmSem`**:** Sağlayıcı bazlı eşzamanlı istek sınırları (`ollama`: 1, `openai`: 10).
   > **Uygulama notu (Faz 4b-2):** `llm.Semaphore`; daemon'daki tüm oturumlar paylaşır, yalnızca istek sürerken tutulur (yeniden deneme beklemesinde bırakılır). Yerel sunucuda varsayılan 1'dir: ölçümde Ollama, `OLLAMA_NUM_PARALLEL` ayarlanmamışken iki isteği sırayla işledi (tek istek 4,9 sn, iki eşzamanlı istek 9,8 sn). Değiştirmek için `--llm-concurrency` / `AGENTD_LLM_CONCURRENCY`.
2. `ptySem`**:** Aktif eşzamanlı PTY süreç sayısı sınırı.
3. `diskSem`**:** Worktree üzerindeki ağır disk I/O operasyonlarının sınırlandırılması.
4. `dagWorkerSem`**:** Bir DAG çalıştırmasında paralel yürütülebilecek maksimum yaprak düğüm sınırı (varsayılan: 4; Faz 4c'de alt ajan sınırı olan 3 kullanılır). ReAct döngüsü içerisindeki araç çağrıları her zaman **sıralı (sequential)** yürütülür.
### Worktree Lease Kilidi

Aynı `git worktree` dizinine birden fazla oturumun veya aktörün eşzamanlı yazma işlemi yapmasını engellemek amacıyla bellek içinde thread-safe bir `worktreeLease` haritası tutulur. Dizin kilitliyken gelen yazma talepleri reddedilir.

### Context İptali, Watchdog ve Graceful Shutdown

- **İptal Zinciri:** İptal sinyali yukarıdan aşağıya doğru sıralı olarak iletilir: `İstemci (HTTP/gRPC) -> Loop -> Engine -> LLM HTTP Context -> ptySession.Kill(ctx)`.
- **Watchdog:** Her adım için bağımsız bir watchdog zaman aşımı süresi tanımlanır. Süre aşıldığında ilgili context otomatik olarak sonlandırılır.
- **Graceful Shutdown:** Daemon kapanış sinyali aldığında (`SIGTERM`/`SIGINT`):
  1. Yeni komut kabulü durdurulur.
  2. Aktif adımların tamamlanması beklenir veya güvenli noktada durdurulur.
  3. Git checkpoint'i alınır ve SQLite WAL buffer'ları diske flush edilir.
  4. PID dosyası kontrol edilerek yetim (orphan) kalmış PTY alt süreçleri temizlenir.
### PTY Ring Buffer & Slow Consumer Politikası

Terminal çıktıları, sabit boyutlu bir bellek içi **Ring Buffer** üzerinden yayınlanır. Yavaş okuyan TUI veya Web istemcilerinin aktör goroutine'ini bloklamasını önlemek için "Slow Consumer" politikası uygulanır: İstemci okuma tamponu dolduğunda istemci bağlantısı düşürülür (drop), ancak aktör çalışmaya devam eder.

### Yaşam Döngüsü, Onay Zaman Aşımı ve Çökme Kurtarma Kuralları

1. **WAITING_APPROVAL Zaman Aşımı ve Semafor Davranışı:** Kullanıcı onayı bekleyen oturumlar için varsayılan `approval_timeout = 30m` uygulanır; süre aşımında oturum `PAUSED` durumuna çekilir. `PAUSED` durumuna geçen oturumlar 24 saat boyunca devam ettirilmezse otomatik olarak `ABANDONED` durumuna alınır ve ilgili kaynaklar serbest bırakılır. Bekleme veya uzun süreli komut sırasında `llmSem` serbest bırakılır (starvation önlenir), ancak çalışan PTY süreci varsa `ptySem` süreç bitene kadar tutulur.
> **Uygulama notu (Faz 2c-2):** Oturum kaydına sahibi olan sürecin PID'si ve başlangıç zamanı (`ps -o lstart=`) yazılır; çökme kurtarma her açılışta çalışır. Sahibi ölmüş `active` oturum `failed`, `paused` oturum `abandoned` olur. Konuşma geçmişi henüz kalıcı olmadığından "resume kuyruğu" Faz 3'e bırakılmıştır. Daemon içinde ise duraklatılan oturum bellekte bekler ve kullanıcı 24 saat içinde `agentd attach` ile bağlanıp onay verirse kaldığı yerden sürer.

2. **Daemon Restart & Crash Recovery (Akıllı Orphan Tespiti):** Başlangıçta `sessions` tablosu taranır; `COMPLETED` oturumlara dokunulmaz, `WAITING_APPROVAL` oturumlar `PAUSED` durumuna alınır. `RUNNING` durumundaki oturumlarda yalnızca süreye bakılmaz; Linux'ta PID wrap riskine karşı PID recycling koruması olarak yalnızca PID varlığı değil, `PID + süreç başlangıç zamanı` (`/proc/<pid>/stat` starttime / `ps -o lstart=`) birlikte doğrulanır. Süreç hâlâ işletim sisteminde canlıysa süreç zorla öldürülmez, audit loga `orphan_reattach_denied` düşülerek kullanıcıya bildirim gönderilir. Yalnızca PID ölü ve son güncelleme (`updated_at`) 30 dakikadan eskiyse süreç orphan kabul edilip oturum `FAILED` işaretlenir; 30 dakikadan yeniyse güvenli kurtarma (resume) kuyruğuna alınır.
3. **Worktree Crash Recovery ve Prune:** Başlangıçta `git worktree list` çıktısı ile `sessions.workspace_path` kayıtları karşılaştırılır; aktif veya son 24 saat içinde güncellenmiş bir oturuma bağlı olmayan sahipsiz worktree dizinleri `git worktree prune` ile temizlenir.
4. **Compaction ↔ Ring İnşası Single-Flight Kuralı:** Bir oturum için otomatik bağlam sıkıştırma (compaction) çalışırken o oturumun yeni LLM çağrısı ve 3 halkalı context slicing inşası tekil aktör döngüsü içinde beklenir (single-flight); böylece sıkıştırma yarımken eski/tutarsız özetle bağlam dilimi kurulmaz. Compaction devam ederken gelen yeni kullanıcı komutları reddedilmez; oturumun bounded komut kuyruğuna alınır ve TUI/Web istemcilerine `compaction_in_progress` durum olayı yayınlanır.
## 4. Typed Event Bus ve Config Precedence

### Katmanlar Arası Versiyonlu Olay Veri Yolu (`internal/events`)

Sistem içerisindeki tüm durum değişiklikleri, geriye dönük uyumluluk sağlamak adına versiyonlanmış ve trace id içeren olaylar (events) halinde yayınlanır.

**Event Bus ↔ Audit DB Yazım Sırası ve İdempotency Kuralı:** Oturum aktörü önce kalıcı SQLite kaydını (`events` / `tool_calls` — `event_id` benzersiz anahtarıyla idempotent) yazar, ardından TUI/Web tüketicileri için `internal/events` veri yoluna yayınlar. SQLite audit kaydı tamamlandıktan sonra yapılan `internal/events` yayını best-effort çalışır; aktif TUI/Web tüketicisi yoksa veya kanal doluysa oturum durdurulmaz, yerel audit loga `bus_publish_failed` uyarısı düşülerek ajan yürütmeye devam eder. DB yazımı başarısız olursa olay yayınlanmaz ve yerel JSON fallback audit dosyasına hata kaydedilir.

**Desteklenen Tip Korumalı Olaylar:**

- `StateChanged` (v1): Oturum durum değişiklikleri.
- `ToolCallRequested` (v1): Araç çalıştırma talebi.
- `ApprovalRequested` (v1): Kullanıcı veya sistem onay bekleyen işlemler.
- `OutputChunkRef` (v1): Akış halindeki PTY/Model çıktı referansı.
- `ContextCompacted` (v1): Jeton sınırı sebebiyle bağlam sıkıştırma olayı.
- `NodeStatusChanged` (v1): DAG düğüm durum güncellemeleri.
- `TokensUsed` (v1): oturumun modeli, bütçeye sayılan token ve bütçe; her model çağrısından sonra.
### Yapılandırma Öncelik Sırası (Config Precedence)

Yapılandırma parametreleri yüklenirken aşağıdaki sıra uygulanır (yukarıdan aşağıya doğru öncelik artar):

1. **Varsayılan Konfigürasyon:** `configs/policy.default.yaml`
2. **Kullanıcı Konfigürasyonu:** `~/.agentd/user.yaml`
3. **Ortam Değişkenleri:** `AGENTD_*` (Örn: `AGENTD_LOG_LEVEL`)
4. **CLI Bayrakları:** `--flag` (Örn: `--port=8080`)
**Hot-Reload Kapsamı:** Yalnızca `security` ve `router` kuralları çalışma zamanında dosya değişimine göre yeniden yüklenebilir (hot-reload). Motor çekirdek ayarları ve veritabanı PRAGMA konfigürasyonları yapılan değişikliklerin etkinleşmesi için daemon'ın yeniden başlatılmasını gerektirir.

## 5. Tam Çalışan Go Kod İskeletleri

### `internal/events/bus.go`

```go
package events

import (
	"context"
	"fmt"
	"sync"
	"time"
)

type EventKind string

const (
	KindStateChanged      EventKind = "StateChanged"
	KindToolCallRequested EventKind = "ToolCallRequested"
	KindApprovalRequested EventKind = "ApprovalRequested"
	KindOutputChunkRef    EventKind = "OutputChunkRef"
	KindContextCompacted  EventKind = "ContextCompacted"
	KindNodeStatusChanged EventKind = "NodeStatusChanged"
)

type EventEnvelope struct {
	ID        string    `json:"id"`
	SessionID string    `json:"session_id"`
	TraceID   string    `json:"trace_id"`
	Version   int       `json:"version"`
	Timestamp time.Time `json:"timestamp"`
	Kind      EventKind `json:"kind"`
	Payload   any       `json:"payload"`
}

type Handler func(ctx context.Context, event EventEnvelope) error

type Bus struct {
	mu       sync.RWMutex
	handlers map[EventKind][]Handler
}

func NewBus() *Bus {
	return &Bus{
		handlers: make(map[EventKind][]Handler),
	}
}

func (b *Bus) Subscribe(kind EventKind, h Handler) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handlers[kind] = append(b.handlers[kind], h)
}

func (b *Bus) Publish(ctx context.Context, event EventEnvelope) error {
	b.mu.RLock()
	handlers, exists := b.handlers[event.Kind]
	b.mu.RUnlock()

	if !exists || len(handlers) == 0 {
		return nil
	}

	var errs []error
	for _, handler := range handlers {
		if err := handler(ctx, event); err != nil {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("event publishing encountered %d errors", len(errs))
	}
	return nil
}
```

### internal/store/sqlite.go

```go
package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

type DB struct {
	conn *sql.DB
}

func NewSQLiteStore(dbPath string) (*DB, error) {
	// PRAGMA ve bağlantı parametreleri dsn üzerinden iletilir
	dsn := fmt.Sprintf("%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)", dbPath)
	
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlite connection failed: %w", err)
	}

	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(1 * time.Hour)

	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("sqlite ping failed: %w", err)
	}

	store := &DB{conn: db}
	if err := store.migrate(context.Background()); err != nil {
		return nil, fmt.Errorf("migration failure: %w", err)
	}

	return store, nil
}

func (s *DB) migrate(ctx context.Context) error {
	query := `
	CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		applied_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP NOT NULL
	);`
	
	_, err := s.conn.ExecContext(ctx, query)
	return err
}

func (s *DB) Close() error {
	return s.conn.Close()
}
```
