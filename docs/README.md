# Agatha — Dokümantasyon Merkezi

Bu klasör, **Agatha** (Go tabanlı, tek ikili dosya / single-binary, yerel + bulut hibrit otonom ajan ve orkestrasyon platformu) projesinin tüm mimari tasarım, güvenlik, veri şeması, davranış spesifikasyonu ve faz bazlı uygulama dokümanlarını içerir.

> Orijinal `.docx` ve `.xlsx` kaynak dosyaları değişiklik yapılmadan [`_archive/`](_archive/) dizininde arşivlenmiştir. Arşiv güncellenmez; güncel kaynak bu Markdown belgeleridir.

---

## Klasör Yapısı

```text
docs/
├── README.md                                  # Bu dizin ve okuma rehberi
├── roadmap.md                                 # 6 fazlı geliştirme yol haritası ve görev takip tablosu
├── architecture/                              # Çekirdek mimari ve sistem tasarımı
│   ├── 01-system-architecture.md              # Katmanlı mimari, Go paket ağacı, tasarım kararları
│   ├── 02-security-and-tool-contracts.md      # İzin motoru, araç sözleşmeleri, redaksiyon, jail, audit
│   ├── 03-data-schema-concurrency-events.md   # SQLite WAL şeması, aktör/semafor modeli, typed event bus
│   ├── 04-agent-topology-and-protocol.md      # 8 departman rolü, köprü katmanlar, BRAINSTORM vs BUILD
│   ├── 05-visual-dag-and-context-slicing.md   # Görsel DAG ağacı, 3 halkalı context slicing, STALE dalgalanma
│   └── 06-brainstorm-council-and-intents.md   # Konsey oturumu, Karar Defteri, Niyet Ayrıştırıcı (IntentParser)
├── specs/                                     # Ürün davranışı, yapılandırma ve doğrulama (Eval) spesifikasyonları
│   ├── product-behavior-and-eval-plan.md      # 5'li davranış matrisleri, E01–E10 eval planı, dikey dilim
│   └── configuration-schema.md                # policy.default.yaml şeması, AGENTD_* ortam değişkenleri, CLI bayrakları
├── phases/                                    # 6 fazlı adım adım uygulama kılavuzları (Go kod iskeletleri)
│   ├── phase-1-core-react.md                  # Faz 1: Go başlangıç iskeleti ve minimal ReAct döngüsü
│   ├── phase-2-pty-security-edit.md           # Faz 2: PTY daemon, komut izin motoru ve edit_file aracı
│   ├── phase-3-context-compaction-mcp.md      # Faz 3: Çıktı kırpma, otomatik sıkıştırma ve MCP istemcisi
│   ├── phase-4-subagents-worktree-tui.md      # Faz 4: Alt ajan delegasyonu, Git worktree ve TUI kokpiti
│   ├── phase-5-ssh-pool-model-router.md       # Faz 5: Uzak SSH düğüm havuzu ve akıllı model yönlendirici
│   └── phase-6-web-cockpit-sdk-packaging.md   # Faz 6: Web kokpiti, macOS uygulaması, eklenti SDK ve paketleme
└── _archive/                                  # Orijinal Word (.docx) ve Excel (.xlsx) dosyaları
```

---

## Önerilen Okuma Sırası

1. **Genel Bakış & Yol Haritası**
   - [Sistem Mimarisi ve Teknik Tasarım](architecture/01-system-architecture.md)
   - [6 Fazlı Geliştirme Yol Haritası ve Görev Takibi](roadmap.md)
2. **Güvenlik, Kalıcılık ve Çekirdek Altyapı**
   - [Güvenlik Politikası ve Araç Sözleşmeleri](architecture/02-security-and-tool-contracts.md)
   - [Çekirdek Veri Şeması (SQLite), Concurrency Modeli ve Event Bus](architecture/03-data-schema-concurrency-events.md)
3. **Çoklu Ajan, Planlama ve Konsey Katmanı**
   - [Çoklu Ajan Departman Topolojisi ve İletişim Protokolü](architecture/04-agent-topology-and-protocol.md)
   - [Görsel Planlama Ağacı (DAG), Düğüm İçi Sohbet ve Bağlam Dilimleme](architecture/05-visual-dag-and-context-slicing.md)
   - [Beyin Fırtınası Konseyi (Council), Karar Defteri ve Niyet Ayrıştırıcı](architecture/06-brainstorm-council-and-intents.md)
4. **Davranış Sözleşmesi, Yapılandırma & Eval Planı**
   - [Ürün Katmanı Davranış Spesifikasyonu ve Dikey Dilim Eval Planı](specs/product-behavior-and-eval-plan.md)
   - [Yapılandırma Şeması (`policy.default.yaml`), Ortam Değişkenleri ve CLI Bayrakları](specs/configuration-schema.md)
5. **Faz Bazlı Uygulama Kılavuzları**
   - [Faz 1 — Go Başlangıç İskeleti ve Minimal ReAct Döngüsü](phases/phase-1-core-react.md)
   - [Faz 2 — PTY Daemon, Komut İzin Motoru ve Edit Aracı](phases/phase-2-pty-security-edit.md)
   - [Faz 3 — Bağlam Yönetimi, Otomatik Sıkıştırma ve MCP Entegrasyonu](phases/phase-3-context-compaction-mcp.md)
   - [Faz 4 — Çoklu Ajan Orkestrasyonu, Git Worktree ve TUI Kokpiti](phases/phase-4-subagents-worktree-tui.md)
   - [Faz 5 — Uzak SSH Düğüm Havuzu ve Akıllı Model Yönlendirici](phases/phase-5-ssh-pool-model-router.md)
   - [Faz 6 — Web Kokpiti, Eklenti SDK ve Tek İkili Paketleme](phases/phase-6-web-cockpit-sdk-packaging.md)

---

## Orijinal Dosya Eşleme Tablosu

| Orijinal Dosya | Yeni Konum |
| --- | --- |
| `01 - Sistem Mimarisi ve Teknik Tasarım.docx` | [`architecture/01-system-architecture.md`](architecture/01-system-architecture.md) |
| `02 - 6 Fazlı Geliştirme Yol Haritası ve Görev Takibi.xlsx` | [`roadmap.md`](roadmap.md) |
| `03 - Güvenlik Politikası ve Araç Sözleşmeleri.docx` | [`architecture/02-security-and-tool-contracts.md`](architecture/02-security-and-tool-contracts.md) |
| `04 - Faz 1 Go Başlangıç İskeleti ve Minimal ReAct Döngüsü.docx` | [`phases/phase-1-core-react.md`](phases/phase-1-core-react.md) |
| `05 - Faz 2 PTY Daemon, Komut İzin Motoru ve Edit Aracı.docx` | [`phases/phase-2-pty-security-edit.md`](phases/phase-2-pty-security-edit.md) |
| `06 - Faz 3 Bağlam Yönetimi, Otomatik Sıkıştırma ve MCP Entegrasyonu.docx` | [`phases/phase-3-context-compaction-mcp.md`](phases/phase-3-context-compaction-mcp.md) |
| `07 - Faz 4 Çoklu Ajan Orkestrasyonu, Git Worktree ve TUI Kokpiti.docx` | [`phases/phase-4-subagents-worktree-tui.md`](phases/phase-4-subagents-worktree-tui.md) |
| `08 - Faz 5 Uzak SSH Düğüm Havuzu ve Akıllı Model Yönlendirici.docx` | [`phases/phase-5-ssh-pool-model-router.md`](phases/phase-5-ssh-pool-model-router.md) |
| `09 - Faz 6 Web Kokpiti, Eklenti SDK ve Tek İkili Paketleme.docx` | [`phases/phase-6-web-cockpit-sdk-packaging.md`](phases/phase-6-web-cockpit-sdk-packaging.md) |
| `10 - Çoklu Ajan Departman Topolojisi ve İletişim Protokolü.docx` | [`architecture/04-agent-topology-and-protocol.md`](architecture/04-agent-topology-and-protocol.md) |
| `11 - Görsel Planlama Ağacı (DAG), Düğüm İçi Sohbet ve Bağlam Dilimleme.docx` | [`architecture/05-visual-dag-and-context-slicing.md`](architecture/05-visual-dag-and-context-slicing.md) |
| `12 - Beyin Fırtınası Konseyi (Council), Karar Defteri ve Niyet Ayrıştırıcı.docx` | [`architecture/06-brainstorm-council-and-intents.md`](architecture/06-brainstorm-council-and-intents.md) |
| `13 - Çekirdek Veri Şeması (SQLite), Concurrency Modeli ve Event Bus.docx` | [`architecture/03-data-schema-concurrency-events.md`](architecture/03-data-schema-concurrency-events.md) |
| `14 - Ürün Katmanı Davranış Spesifikasyonu ve Dikey Dilim Eval Planı.docx` | [`specs/product-behavior-and-eval-plan.md`](specs/product-behavior-and-eval-plan.md) |
