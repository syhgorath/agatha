# 6 Fazlı Geliştirme Yol Haritası ve Görev Takibi

## 6 Fazlı Geliştirme Yol Haritası

| Faz | Hafta | Modül / Katman | Görev Adı | Teknik Detay & Çıktı | Öncelik | Durum |
| --- | --- | --- | --- | --- | --- | --- |
| Faz 1: Çekirdek İskelet | Hafta 1 | LLM & CLI | OpenAI / Ollama İstemci Katmanı | Yerel Ollama ve bulut API'leri ile tool-calling destekli HTTP/SSE bağlantısı | Kritik | Tamamlandı |
| Faz 1: Çekirdek İskelet | Hafta 1 | ReAct Motoru | Temel Ajan Döngüsü (MVP) | Düşün -> Araç Çağır -> Gözlemle döngüsü ve durum makinesi (IDLE/THINKING/EXECUTING) | Kritik | Tamamlandı |
| Faz 1: Çekirdek İskelet | Hafta 1 | Yerleşik Araçlar | read_file ve list_dir Araçları | Satır numaralı dosya okuma ve proje ağacı tarama fonksiyonları | Yüksek | Tamamlandı |
| Faz 1: Çekirdek İskelet | Hafta 1 | Güvenlik & Test | Workspace Root Jail & Tablo Testleri | read_file/list_dir için path traversal koruması ve httptest mock LLM birim testleri | Kritik | Tamamlandı |
| Faz 2: PTY & Güvenlik | Hafta 2 | PTY Yöneticisi | Kalıcı Daemon ve PTY Oturumu | Unix Domain Socket üzerinden arka planda canlı kalan etkileşimli terminal oturumu | Kritik | Tamamlandı (2b + 2c-2) |
| Faz 2: PTY & Güvenlik | Hafta 2 | PTY Yöneticisi | ANSI Temizleyici ve Zaman Aşımı | Terminal renk kodlarını filtreleme ve asılı kalan komutları kesme mekanizması | Yüksek | Tamamlandı (2b) |
| Faz 2: PTY & Güvenlik | Hafta 2 | Güvenlik Kalkanı | Komut Risk Sınıflandırıcı | Komutları Read-Only / Mutating / Blocked olarak ayıran kural ve onay motoru | Kritik | Tamamlandı (2b) |
| Faz 2: PTY & Güvenlik | Hafta 2 | Yerleşik Araçlar | Hedefli edit_file Aracı | Unified diff / search-replace tabanlı atomik dosya düzenleme aracı | Yüksek | Tamamlandı (2a) |
| Faz 2: PTY & Güvenlik | Hafta 2 | Güvenlik Kalkanı | Hassas Veri Redaksiyonu & Prompt Injection Zarfı | Giden bağlam regex secret maskeleme ve untrusted_tool_output veri izolasyonu | Kritik | Tamamlandı (2b; canlı akış tamponu 4e) |
| Faz 2: PTY & Güvenlik | Hafta 2 | Kalıcılık | SQLite WAL Şeması & Migration (`internal/store`) | Oturum, `tool_calls`, onay ve audit tabloları; `embed.FS` migration. 2 fazlı tutarlılık kuralı ve audit kaydı bu katmana dayanır | Kritik | Tamamlandı (2c) |
| Faz 2: PTY & Güvenlik | Hafta 2 | Gözlemlenebilirlik | Yapılandırılmış Audit Log & Onay UX | Komut/onay/token JSON denetim kaydı, session-allow ve git checkpoint rollback | Kritik | Tamamlandı (2c-2) |
| Faz 3: Hafıza & MCP | Hafta 3 | Bağlam Yönetimi | Çıktı Kırpma (Truncation) | Uzun logları geçici dosyaya yazıp modele özet baş/son satırları verme | Yüksek | Tamamlandı (3a) |
| Faz 3: Hafıza & MCP | Hafta 3 | Bağlam Yönetimi | Otomatik Sıkıştırma (Compaction) | Token kullanımı %75 eşiğine ulaştığında geçmişi özetleyip bağlamı temizleme | Yüksek | Tamamlandı (3a) |
| Faz 3: Hafıza & MCP | Hafta 3 | Ekosistem | MCP İstemci Entegrasyonu | Stdio tabanlı harici MCP sunucularını dinamik olarak keşfetme ve araçları bağlama | Orta | Tamamlandı (3c; HTTP taşıma ve sunucu rolü sonraki dilimlerde) |
| Faz 3: Hafıza & MCP | Hafta 3 | Dayanıklılık & Veri | Retry/Circuit Breaker, Token Bütçesi & Proje Hafızası | Provider retry/backoff, görev bazlı token limiti ve Faz 2'de kurulan SQLite deposu üzerinde karar/hafıza tabloları | Yüksek | Tamamlandı (3b, 3d) |
| Faz 4: Orkestrasyon & TUI | Hafta 4 | Çoklu Ajan | Alt Ajan (Sub-agent) Delegasyonu | Ana orkestratörün izole bağlamlı alt ajan başlatıp sonuç raporu alması | Yüksek | Uygulandı (4a: salt okunur, 4b-1: yazma yetkili) |
| Faz 4: Orkestrasyon & TUI | Hafta 4 | İzolasyon | Git Worktree Paralel Çalışma | Paralel ajanların birbirini ezmemesi için görev bazlı geçici git worktree yönetimi | Orta | Uygulandı (4b-1: yalıtım ve onayla uygulama, 4b-2: paralel çalışma) |
| Faz 4: Orkestrasyon & TUI | Hafta 4 | Arayüz | Bölünmüş Ekran TUI Kokpiti | Sol panelde ajan sohbeti ve onaylar sağ panelde canlı PTY akışı sunan TUI | Orta | Uygulandı (4e) |
| Faz 4: Orkestrasyon & TUI | Hafta 4 | Departman & Konsey | Departman Topolojisi ve TaskArtifact Protokolü | 8 uzman departman rolü, API kontrat hakemi ve standart görev kartı (TaskArtifact) iletişimi | Yüksek | Uygulandı (4f) |
| Faz 4: Orkestrasyon & TUI | Hafta 4 | Görsel Planlama (DAG) | DAG Planlama Motoru ve 3 Halkalı Bağlam Dilimleme (`internal/planner`) | Kök->Dal->Yaprak grafı, depends_on bağımlılıkları, STALE dalgalanma ve Context Slicing (E09 kapısı) | Kritik | Uygulandı (4c) |
| Faz 4: Orkestrasyon & TUI | Hafta 4 | Departman & Konsey | Beyin Fırtınası (BRAINSTORM -> BUILD) Konsey Modu | Salt-okunur çoklu ajan tartışması, Karar Defteri (Decision Log) ve doğal konuşma Intent Parser | Yüksek | Uygulandı (4d) |
| Faz 5: Uzak SSH & Model Router | Hafta 5 | Uzak Yönetim & PTY | Uzak SSH Düğüm Havuzu ve Çoklu Sunucu PTY Yönetimi | SSH tünelleme ile uzak sunucularda eşzamanlı PTY oturumu çalıştırma ve komut senkronizasyonu | Yüksek | Tamamlandı (5c; dosya aktarımı ve tek çağrıda çok makine sonraki dilimlerde) |
| Faz 5: Uzak SSH & Model Router | Hafta 5 | LLM Gateway | Akıllı Model Yönlendirici (Yerel Ollama vs Bulut LLM Routing) | Görev karmaşıklığı ve token maliyetine göre yerel Ollama ile bulut LLM arasında dinamik yönlendirme | Yüksek | Tamamlandı (5a) |
| Faz 5: Uzak SSH & Model Router | Hafta 5 | LLM Adaptörleri | Anthropic/OpenAI Provider Adaptörleri & Host Key Doğrulama | Çoklu bulut şema adaptörleri ve SSH known_hosts güvenlik doğrulaması | Yüksek | Tamamlandı (5b, 5c; gerçek Anthropic API'siyle henüz denenmedi) |
| Faz 6: Web & Paketleme | Hafta 6 | API Katmanı | REST/WebSocket Kokpit API Katmanı | Ajan durumu, terminal akışı ve onay mekanizması için iki yönlü WebSocket ve REST uç noktaları | Kritik | Uygulandı (6a; WebSocket yerine akışlı HTTP) |
| Faz 6: Web & Paketleme | Hafta 6 | Web Arayüzü | Web Tabanlı Görsel Kontrol Paneli ve Canlı Terminal (xterm.js) | xterm.js tabanlı gömülü terminal ve ajan çalışma geçmişini gösteren modern web arayüzü | Yüksek | Kısmen (6a: sohbet, onay, canlı komut çıktısı; elle yazılan terminal yok) |
| Faz 6: Web & Paketleme | Hafta 6 | Eklenti Sistemi | Modüler Eklenti SDK ve Yapılandırma Paketleme | Özel araçlar geliştirmek için SDK arayüzü ve tek komutla yapılandırma paketleme altyapısı | Orta | Uygulandı: `agentd plugin` (klasör + betik; Go SDK'sı yerine) |
| Faz 6: Web & Paketleme | Hafta 6 | Görsel Planlama (DAG) | Referans Damıtma ve Düğüm İçi İzole Sohbet UI | Ekran görüntüsü/GitHub/Web referans özetleme (digest) ve Web kokpitinde Node-Scoped Chat paneli | Yüksek | Kısmen (6c-2; ekran görüntüsü yok) |
| Faz 6: Web & Paketleme | Hafta 6 | Kalite & Dağıtım | Eval Harness, agentd doctor & Çapraz Derleme | Scripted fake-model regresyon testleri, sistem tanı komutu ve goreleaser paketleme | Yüksek | Uygulandı (6b: tanı ve paketleme; 6e: `agentd bench` ile gerçek modelle ölçüm) |

---

### Faz 6 dilimleri (sıra önerisi)

- **6a — web kokpiti:** `agentd serve --web`; görev başlatma, canlı adımlar ve çıktı, onay, iptal, sürdürme (`internal/web`); uygulandı.
- **6b — `agentd doctor` ve paketleme:** sistem tanısı, macOS/Linux için çapraz derleme, launchd/systemd dosyaları (`agentd doctor`, `agentd service`, `make dist`), macOS uygulaması (`make install-app`); uygulandı.
- **6c — planlar ve konsey kokpitte:** plan grafiği, görev kartları, konsey turları ve karar defteri (`cmd/agentd/desk.go`, `internal/web/static/board.js`); uygulandı.
- **6c-2 — görev bazlı sohbet ve referans damıtma:** tek bir görev üzerine yalıtılmış sohbet; web, GitHub, proje dosyası ve metin kaynaklarının özeti (`internal/reference`, `internal/engine/talk.go`, `internal/planner/talk.go`); uygulandı. Ekran görüntüsü yok: görsel okuyan bir model gerekir.
- **6e — gerçek modelle ölçüm:** `agentd bench`; gömülü işler, gizli testlerle puanlama, önceki sürümle karşılaştırma (`internal/bench`); uygulandı. E01–E10'un tümünü kapsamaz: kod düzeltme ve ekleme ölçülür, güvenlik senaryoları CI'da sahte modelle sınanır.
- **6i — yeni görev formu:** model seçimi, klasör seçici ve son projeler (`internal/daemon/form.go`, `internal/web/static/form.js`); uygulandı.
- **6j — model ve token göstergesi:** oturum ekranında cevap veren model ve harcanan bütçe (`TokensUsed` olayı, `internal/web/static/usage.js`); uygulandı.
- **6k — oturum arama ve gruplama:** bütün kayıtlarda arama, listede projeye göre gruplama (`internal/daemon/search.go`, `internal/web/static/list.js`); uygulandı.
- **6d — eklentiler:** `~/.agentd/plugins/<ad>/` altında `plugin.json` ve herhangi bir dilde program; `agentd plugin` ile kurulur ve yönetilir (`internal/plugin`). Taslaktaki Go SDK'sının (`pkg/sdk`) yerine seçildi: Go bilmek ve agentd'yi yeniden derlemek gerekmez; uygulandı.

### Faz 4 dilimleri (sıra önerisi)

- **4a — salt okunur alt ajan:** `spawn_subagent`, temiz bağlam, 15 adım (dosya değiştiren alt ajanda uzayabilir), `min(30000, kalan × 0,30)` token bütçesi, yapılandırılmış rapor; uygulandı.
- **4b-1 — yazma yetkili alt ajan ve git worktree:** alt ajan kendi worktree'sinde çalışır, sonucu diff olarak kullanıcının onayına sunulur (`apply_subagent_changes`); uygulandı.
- **4b-2 — paralel alt ajanlar:** aynı adımda başlatılan en fazla 3 alt ajan aynı anda çalışır; onaylar sıraya girer, bütçe paylaşılır, sağlayıcıya giden istekler sınırlanır (`llmSem`); uygulandı.
- **4c — DAG planlayıcı:** `agentd plan` isteği görevlere böler, kullanıcı onaylar, hazır görevler paralel alt ajanlarla çalışır; bağımlılıklar, STALE dalgalanma ve bağlam dilimleme (`internal/planner`). Eval: E09; uygulandı.
- **4d — konsey modu:** `agentd council` konuyu araştırmacı ve kontrolcü rolleriyle salt okunur tartışır, kararları kullanıcı kesinleştirir, "planı kilitle" onaylı kararlardan 4c planı yazdırır (`internal/council`); uygulandı.
- **4e — TUI kokpiti:** `agentd tui` solda sohbeti, sağda ajanın komutlarının canlı ve maskeli çıktısını, altta onay kartını gösterir; aynı konuşmada art arda istek yazılabilir (`internal/tui`); uygulandı.
- **4f — departman rolleri:** her plan görevinin bir rolü vardır; yetkilerini kod sınırlar, mimarın sözleşmesi kilitlidir, kontrolcünün ya da testlerin reddi işi en fazla 2 kez geri gönderir (`agentd plan role`, `agentd plan card`); uygulandı.

### Faz 3 dilimleri

- **3a — bağlam yönetimi:** `internal/memory` çıktı kırpma (200 satır / 8 KB üstü: tam çıktı redakte edilip `~/.agentd/logs/<oturum>/` altına 0600 izinle yazılır, modele baş/son 30 satır gider) ve bağlam sıkıştırma (%75'te; sistem mesajı ve asıl istek korunur, araç çağrıları yanıtlarından ayrılmaz, özet `system` değil veri olarak işaretli `user` mesajıdır, özetleme başarısızsa en eski adımlar atılır); `AGENT.md` proje notları (güvenilmez veri zarfıyla). Eval: E07.
- **3a eki — eski çıktıları budama:** geçersizleşen araç çıktıları modele sorulmadan kısa bir nota iner: düzeltildikten sonraki adımda ellenmeyen dosyanın eski metni ve aynı çağrının önceki çıktısı (`internal/engine/prune.go`). Henüz düzeltilmeyen dosyalar kalır. Sunucunun önbelleği boşuna bozulmasın diye en az 2 KB birikince ya da %75 sınırında, özetten önce yapılır; denetim kaydında `context_compacted` / `pruned`. Fikir [DeepSeek Harness](https://github.com/deepseek-ai/deepseek-harness)'ten (MIT) alındı, kural farklıdır; uygulandı.
- **3a eki — özetin denetimi:** özet talimatı dökümden sonra gelir; dökümü taklit eden ya da yerine geçtiği bölümden kısa olmayan özet reddedilir ve en eski adımlar atılır. Ölçümde qwen3:14b özet yerine uydurma araç çağrıları yazıyordu; uygulandı.
- **3b — kalıcı konuşma geçmişi:** oturum mesajlarının SQLite'ta tutulması, daemon yeniden başladıktan sonra yarım oturumun sürdürülmesi (`agentd --resume`) ve oturumlar arası proje hafızası (`remember` aracı, `agentd memory`); uygulandı.
- **3c — MCP istemcisi:** stdio MCP sunucuları, `mcp:<sunucu>:<araç>` izin ve redaksiyon. Eval: E08 (uygulandı; HTTP taşıma, sampling, resources ve agentd'nin kendisini MCP sunucusu olarak açması sonraki dilimlerde).
- **3d — dayanıklılık:** sağlayıcı retry/backoff, circuit breaker, görev bazlı token bütçesi (uygulandı).

### Sonraki MCP dilimleri (planlandı, sıra önerisi)

1. **Projelerin kendi MCP sunucuları:** her proje kendi stdio sunucusunu yazar, `~/.agentd/mcp.json`'da `workspaces` + `tools` ile bağlanır. Bugünkü istemciyle çalışır; gerçek bir proje sunucusuyla denenecek.
2. **Uzak sunucular (connector'lar) — Streamable HTTP + OAuth:**
   - Streamable HTTP taşıma katmanı (uzak MCP sunucusu).
   - OAuth yetkilendirme akışı (tarayıcıda izin, token yenileme); token'lar düz dosyada değil işletim sisteminin anahtar deposunda (macOS Anahtar Zinciri, Linux Secret Service).
   - **Güvenlik kuralları:** dışarı yazan araçlar (mesaj gönderme, PR açma, istek yapma) için oturum boyu izin yok, her çağrı onaylı (`remember` gibi). Oturumda güvenilmez içerik okunduktan sonra dışarı yazan bir araç çağrılırsa onay kartı bunu açıkça uyarır (özel veri + güvenilmez içerik + dışarı gönderme birleşimi). Araçlar okuma/yazma diye yapılandırmada işaretlenir; sunucunun kendi işaretlerine güvenilmez.
   - Eval: sahte uzak sunucu + sahte OAuth sağlayıcısıyla izin, token saklama ve sızma senaryosu.
3. **Kişisel veriye dokunan connector'lar** (Gmail, Slack, Drive vb.): 2. dilimin güvenlik kuralları yerleştikten sonra.
4. **agentd'nin MCP sunucusu olması (çift yönlü):** daemon'un önüne MCP katmanı; `run_task`, `status`, `resume` gibi araçlar. Riskli adımların onayı her zaman insanda kalır, çağıran ajan onay veremez; varsayılan salt okunur.
5. **Diğer MCP yetenekleri:** resources, prompts; sampling (sunucunun ajanın modelini ve token bütçesini kullanması: ayrı güvenlik sınırı gerektirir).

### Faz 2 dilimleri

Faz 2 üç PR'da teslim edilir:

- **2a — güvenlik çekirdeği:** `internal/security` (izin motoru, onay sözleşmesi), `internal/redact`, `internal/audit` (JSONL), motorda toplu onay akışı (`WAITING_APPROVAL`, bağımlı iptal, reddedilen çağrının tekrarını engelleme, oturum boyu izin), `edit_file`. Evaller: E03, E04, E05, E06'nın deny kısmı.
- **2b — PTY ve kabuk:** `internal/pty` (kalıcı kabuk, ANSI temizleme, zaman aşımı/Ctrl-C), `internal/tools/shell` (`bash_exec` + izin motoru, workspace dışı yol kontrolü, kabuktan sır ayıklama), `[E]dit` komut düzenleme ve komutlar için yapısal session-allow. Evaller: E02 (+ E02', E02''), E06'nın denylist kısmı. Çıktı bütün halde toplanıp redakte edildiği için kayan blok tamponu, çıktının canlı aktarılacağı TUI/Web kokpitine (Faz 4/6) bırakıldı.
- **2c — kalıcılık ve daemon:** iki PR'da.
  - **2c-1:** `internal/store` (SQLite WAL, `modernc.org/sqlite`, gömülü migration'lar), 2 fazlı tutarlılık (kayıt başarısızsa adımın değişiklikleri geri alınır, `db_write_failed`, oturum durur), `internal/git` checkpoint/rollback (kullanıcının index/stash'ine dokunmaz), yazım hatasında batch rollback, `agentd checkpoints` / `agentd rollback`, 7 günlük saklama.
  - **2c-2:** `internal/daemon` (Unix domain socket, satır başına JSON; ham komut kabul etmez, yalnızca motor üzerinden oturum), `agentd serve | --daemon | attach | sessions | cancel`, onay zaman aşımı (25 dk uyarı, 30 dk `PAUSED`, daemon'da 24 saat sonra `abandoned`), workspace yazma kilidi, yavaş istemcinin düşürülmesi, çökme kurtarma (PID + başlangıç zamanı). Yarım oturumun yeniden başlatmadan sonra *sürdürülmesi* konuşma geçmişinin kalıcı olmasını gerektirdiği için Faz 3'e bırakıldı.

## Faz Geçiş Kapıları (Exit Gates — Tam Kapsam Faz 1–6)

Her faz, aşağıdaki `arch-v1` paket bağımlılık sırası ve doğrulama kapısı (Eval) sağlanmadan bir sonraki faza geçmez:

| Faz | İnşa Edilen `arch-v1` Paketleri | Zorunlu Çıkış Kapısı (Exit Gate) | İlgili Doküman |
| --- | --- | --- | --- |
| **Faz 1** | `internal/events/types`, `internal/events`, `internal/llm`, `internal/tools/fs`, `internal/engine`, `cmd/agentd` | **E01** (Salt okunur keşif) + `httptest` mock LLM birim testleri + Workspace Root Jail | [`phase-1-core-react.md`](phases/phase-1-core-react.md) |
| **Faz 2** | `internal/store`, `internal/redact`, `internal/security`, `internal/audit`, `internal/pty`, `internal/tools/shell`, `internal/daemon` | **E02, E03, E04, E05, E06** (Dikey dilim test düzeltme, jail, redaksiyon, prompt injection, denylist) + SQLite WAL migration — Hafta 2 hedefi: **>= 6/10** | [`phase-2-pty-security-edit.md`](phases/phase-2-pty-security-edit.md) |
| **Faz 3** | `internal/memory`, `internal/mcp` | **E07, E08** (Çıktı kırpma, %75 compaction, MCP izin+redaksiyon) | [`phase-3-context-compaction-mcp.md`](phases/phase-3-context-compaction-mcp.md) |
| **Faz 4** | `internal/git`, `internal/planner`, `internal/council`, `internal/tui` | **E09** (Paralel worktree + STALE dalgalanma) + Konsey `BRAINSTORM -> BUILD` kilidi — Hafta 4 hedefi: **>= 9/10** | [`phase-4-subagents-worktree-tui.md`](phases/phase-4-subagents-worktree-tui.md) |
| **Faz 5** | `internal/ssh`, `internal/router` | **E10** (Hibrit model routing, 2 hata escalation, bütçe limiti) + strict `known_hosts` SSH testi | [`phase-5-ssh-pool-model-router.md`](phases/phase-5-ssh-pool-model-router.md) |
| **Faz 6** | `internal/api`, `web/` (`embed.FS`), `pkg/sdk` | **E01–E10** canlı model Eval Harness + `agentd doctor` + `CGO_ENABLED=0` tek ikili çapraz derleme | [`phase-6-web-cockpit-sdk-packaging.md`](phases/phase-6-web-cockpit-sdk-packaging.md) |
