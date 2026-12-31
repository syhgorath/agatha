# Agatha (`agentd`) — Sistem Mimarisi ve Teknik Tasarım Belgesi

**Hedef:** Tek ikili dosya (single binary) ve minimal, denetlenmiş çalışma zamanı bağımlılığı ile; yerel Ollama, Anthropic Claude ve OpenAI-uyumlu bulut API'leri arasında hibrit yönlendirme destekleyen, uzak SSH düğüm orkestrasyonu yapabilen, çoklu PTY oturumu ve modüler eklenti (plugin/SDK) sınırlarına sahip otonom ajan ve orkestrasyon platformu.

### 1. Katmanlı Mimari Özeti

Sistem 6 bağımsız ancak birbiriyle sıkı tanımlanmış arayüzler (interface) üzerinden haberleşen katmandan oluşur:

1. **Katman 1: Kalıcı Çalışma Zamanı & PTY Daemon Katmanı:**
  - Arka planda sürekli çalışan, SSH bağlantısı kopsa bile ajan oturumlarını canlı tutan servis (Unix Domain Socket / gRPC).
  - Her görev için izole PTY (Pseudo-Terminal) oturumu ve Git worktree / konteyner çalışma alanı.
  - ANSI escape dizilerini temizleyerek LLM bağlamına uygun saf çıktı üreten akış filtresi.
  - Durum Makinesi (State Machine): `IDLE` -> `THINKING` -> `EXECUTING` -> `WAITING_APPROVAL` -> `COMPLETED` / `ERROR`.
2. **Katman 2: ReAct Yürütme Motoru & Araç/MCP Katmanı:**
  - Standartlaştırılmış *Düşün -> Araç Çağır -> Gözlemle (Observe)* döngüsü.
  - **Temel Yerleşik Araçlar:**
    - `bash_exec`: Zaman aşımı (timeout) ve çıktı kırpma kontrollü PTY komut çalıştırıcı.
    - `read_file`: Satır numaralı ve aralık (`start_line`, `end_line`) destekli dosya okuyucu.
    - `edit_file`: Token tasarrufu ve yüksek doğruluk için hedefli blok değiştirme (`search_replace` / `unified diff`).
    - `grep_search` & `list_dir`: Hızlı kod tabanı indeksleme ve arama.
  - **MCP (Model Context Protocol) İstemcisi:** Standart stdio ve SSE tabanlı MCP sunucularına bağlanarak harici araç ekosistemini (Docker, Veritabanı, Tarayıcı, GitHub) dinamik olarak yükleme.
3. **Katman 3: Bağlam (Context), Hafıza & Redaksiyon Katmanı:**
  - **Kısa Süreli Çalışma Hafızası:** Uzun terminal loglarını (örn. derleme/test çıktıları) doğrudan bağlama gömmek yerine özetleyip tam çıktıyı geçici dosyaya yönlendiren akıllı kırpma (truncation).
  - **Otomatik Sıkıştırma (Compaction):** Bağlam penceresi doluluğu %75 eşiğini aştığında geçmiş adımları özetleyerek token bütçesini sıfırlama.
  - **Kalıcı Hafıza & Alt Ajan Delegasyonu (Sub-agents):** Proje kökünde `AGENT.md` / SQLite tabanlı bilgi deposu; ana orkestratörün bağlamını kirletmemek için alt görevleri izole alt ajanlara devredip yalnızca sonuç raporunu alma.
  - **Hassas Veri Temizleme & Güvenlik Zarflama (Redaction):** LLM'e giden bağlam ve istem paketlerinde API anahtarlarını, şifreleri ve hassas verileri filtreleyen redaksiyon katmanı.
4. **Katman 4: Güvenlik Kalkanı (Guardrails), Audit Log & Terminal Arayüzü:**
  - **Komut Sınıflandırma ve İzin Motoru:**
    - *Read-Only (Otomatik İzin):* `ls`, `cat`, `git status`, `git diff`, `grep`.
    - *Mutating (Kullanıcı Onayı):* Dosya yazma, `git commit/push`, paket kurulumu, servis yeniden başlatma.
    - *Blocked (Engelli):* Kök dizin silme (`rm -rf /`), hassas anahtar/ortam dosyası dışa aktarımı.
    - *Yapılandırılmış Denetim Kayıtları (Audit Logging):* Çalıştırılan tüm komutlar, araç çağrıları ve izin kararları güvenlik ve geriye dönük izlenebilirlik için JSON formatında kayıt altına alınır.
  - **Arayüzler:** Bölünmüş ekranlı TUI kokpiti (sol panel: ajan akışı ve onaylar, sağ panel: canlı PTY terminali) ve daemon API'sine bağlanan hafif Web arayüzü.
5. **Katman 5: Uzak SSH Düğüm Orkestrasyonu, Sağlayıcı Adaptörleri & Web Kokpiti:**
  - Çoklu uzak sunucu üzerinde SSH/PTY oturum yönetimi ve tünelleme.
  - Tarayıcıda ya da macOS uygulamasında (`Agatha.app`) açılan kokpit; WebSocket ve xterm.js yerine akışlı HTTP kullanır (`internal/web`).
  - Ollama, OpenAI-uyumlu API'ler ve Anthropic Messages API gibi farklı bulut/yerel sağlayıcıları soyutlayan `Provider` arayüzü; çağrı bazlı retry/backoff/circuit-breaker, token bütçeleme ve akıllı çoklu model yönlendiricisi (Model Router).
6. **Katman 6: Görsel Planlama Ağacı (DAG) & Beyin Fırtınası Konseyi:**
  - Kök -> Dal -> Yaprak hiyerarşisi ve `depends_on` çapraz bağımlılıkları ile karmaşık görevlerin yönlü devirsel olmayan grafik (DAG) olarak modellenmesi.
  - 3 halkalı bağlam dilimleme (çekirdek hedef, doğrudan ebeveynler, girdi üreten bağımlılıklar) ve referans damıtma mekanizması.
  - `BRAINSTORM` (konsey tartışması, karar defteri, niyet ayrıştırma) ve `BUILD` (otonom ReAct yürütme) iki modlu çalışma düzeni.
### 2. Önerilen Proje Klasör Yapısı (Go)

```
agatha/
├── cmd/
│   └── agentd/              # Tek ikili dosya (CLI + Daemon giriş noktası)
├── internal/
│   ├── daemon/              # Unix socket sunucusu, oturum yaşam döngüsü
│   ├── pty/                 # Pseudo-terminal yöneticisi ve ANSI temizleyici
│   ├── ssh/                 # Uzak sunucu bağlantı havuzu ve tünel yönetimi
│   ├── engine/              # ReAct döngüsü, durum makinesi, alt ajan orkestrasyonu
│   ├── events/              # Katmanlar arası tiplenmiş olay veri yolu (typed event bus)
│   │   └── types/           # Döngüsel importu önleyen saf olay tipleri
│   ├── store/               # SQLite WAL kalıcılık katmanı ve migration yönetimi
│   ├── git/                 # Git worktree izolasyon ve checkpoint yöneticisi
│   ├── planner/             # Görsel DAG planlama grafı, 3 halkalı context slicing, STALE dalgalanma motoru ve referans damıtma
│   ├── council/             # Beyin fırtınası konsey oturumu, Karar Defteri ve doğal konuşma -> görev kartı Intent Parser
│   ├── llm/                 # Provider arayüzü, OpenAI, Anthropic ve yerel Ollama adaptörleri
│   ├── router/              # Görev karmaşıklığına göre yerel Ollama vs bulut model yönlendirme, retry & token bütçeleme
│   ├── memory/              # Bağlam kırpma, otomatik sıkıştırma (compaction), AGENT.md deposu
│   ├── redact/              # Bağlam redaksiyonu, hassas veri filtreleme ve prompt injection zarflama
│   ├── tools/               # Yerleşik araçlar
│   │   ├── fs/              # Dosya araçları: read, edit, list — PTY'den bağımsız
│   │   └── shell/           # bash_exec — internal/pty'ye bağımlı
│   ├── mcp/                 # Model Context Protocol (MCP) istemci yöneticisi
│   ├── security/            # Komut risk analizi ve izin politikası motoru
│   ├── bench/               # Gerçek modelle ölçüm: gömülü işler, puanlama, geçmiş (agentd bench)
│   ├── audit/               # Yapılandırılmış JSON denetim (audit) kayıt motoru
│   ├── web/                 # Web kokpiti: akışlı HTTP sunucusu ve gömülü sayfa
│   └── tui/                 # Bölünmüş ekran terminal kokpiti (agentd tui)
├── pkg/
│   └── sdk/                 # Harici eklenti/modül arayüzü (planlandı, yazılmadı)
├── packaging/
│   └── macos/               # Agatha.app: Swift pencere kabuğu, simge ve derleme betiği
├── configs/
│   └── policy.default.yaml  # Varsayılan güvenlik ve model ayarları
├── go.mod
└── README.md
```

### 3. Kritik Tasarım Kararları

- **Minimal ve Denetlenmiş Bağımlılık:** Çekirdek sistem standart Go kütüphanesi üzerine kurulur; ancak işletim sistemi PTY emülasyonu (`creack/pty`) ve TUI (`golang.org/x/term`) gibi düşük seviyeli zorunlu alanlar için lisansı denetlenmiş (MIT, BSD-2/3 veya Apache-2.0) minimal kütüphaneler istisna olarak kullanılacaktır. Saf Go SQLite sürücüsü `modernc.org/sqlite` ve bağımlılıkları BSD-3 / MIT lisanslıdır.
- **İzolasyon:** Paralel çalışan ajanların birbirinin dosya değişikliklerini ezmemesi için her paralel görev otomatik oluşturulan bir `git worktree` dizininde izole edilecektir.
- **Hibrit Model Yönlendirme (Model Routing):** Basit komutlar ve yerel işlemler için düşük gecikmeli yerel Ollama modelleri kullanılırken, yüksek akıl yürütme gerektiren karmaşık kod analizleri otomatize edilmiş yönlendirici kuralları ile bulut API modellerine (örn. Claude/GPT) aktarılacaktır.
- **Soyut LLM Sağlayıcı (Provider) ve Adaptör Mimarisi:** Yerel Ollama, OpenAI-uyumlu API'ler ve Anthropic Messages API gibi farklı veri şemalarına sahip bulut sağlayıcıları tek bir soyut `Provider` arayüzü altında toplanacak; çağrı bazlı retry/backoff, circuit-breaker ve dinamik token bütçeleme mekanizmaları ile desteklenecektir.
- **Platform ve Dağıtım Hedefleri:** PTY çalışma zamanı ve daemon mimarisi için birincil işletim sistemi hedefleri Linux ve macOS olarak belirlenmiştir. Windows platform desteği Faz 6'da WSL2 entegrasyonu veya yerel ConPTY adaptörü üzerinden ele alınacaktır.
- **Modüler Eklenti Sınırları (SDK):** Sistemi genişletmek isteyen geliştiriciler için core mimariyi bozmadan harici araçlar ve entegrasyonlar yazmayı sağlayan modüler `pkg/sdk/` katmanı sunulacaktır.
- **3 Halkalı Bağlam Dilimleme (Context Slicing):** Büyük kod tabanlarında ve karmaşık DAG yapılarında token bütçesini korumak adına bağlam; yalnızca çekirdek hedef, doğrudan ebeveyn düğümler ve çıktı üreten bağımlılık halkaları üzerinden dinamik olarak dilimlenecek ve süzülecektir.
- **İki Modlu İş Akışı (BRAINSTORM vs BUILD):** Sistem, fikirlerin tartışıldığı ve kararların Karar Defteri'ne işlendiği serbest fikir aşaması (BRAINSTORM) ile netleşen görevlerin otonom olarak kodlandığı ve test edildiği yürütme aşamasını (BUILD) kesin hatlarla ayıracaktır.
- **Bottom-Up Derleme ve İnşa Sırası (v1 Baseline:** `arch-v1`**):** Paket bağımlılık yönü `internal/events/types -> internal/events -> internal/store -> internal/redact -> internal/security -> internal/llm -> internal/tools/fs -> internal/pty -> internal/tools/shell -> internal/engine -> cmd/agentd` sırasıyla ilerler ve mimarinin bu ilk sürümüne belgelerde `arch-v1` denir. Bu ad bir sürüm ya da paket değildir; aynı adlı git etiketi o hâli işaretler ve sürüm yayınlamaz.
### 4. Kapsam Dışı Hedefler (Non-Goals)

Projenin net sınırlarını belirlemek ve odak noktasını korumak adına aşağıdaki alanlar kapsam dışı bırakılmıştır:

- **Genel Amaçlı Bulut SaaS Platformu:** Sistem bir multi-tenant bulut SaaS hizmeti değildir; yerel odaklı, geliştirici ve sistem mühendisi öncelikli bir CLI/daemon aracıdır.
- **Tarayıcı Otomasyonu ve RPA:** Web tarayıcısı üzerinden görsel otomasyon veya RPA işlemleri yerine doğrudan sistem seviyesi mühendislik, PTY ve kod tabanı müdahalesine odaklanır.
- **MVP Aşamasında Birincil Web GUI:** Faz 1–3'te arayüz CLI'dır, Faz 4'ten itibaren birincil arayüz TUI kokpitidir; Web tabanlı arayüz (Faz 6) ikincil bir denetim ve izleme aracı olarak konumlandırılır.
