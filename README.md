# Agatha (`agentd`)

Go ile yazılan, tek ikili dosya (single binary) olarak dağıtılan, yerel ve bulut modelleri birlikte kullanabilen otonom kodlama ajanı ve orkestrasyon platformu.

> **Durum: tasarım aşaması.** Bu depoda henüz uygulama kodu yok; yalnızca mimari, güvenlik, veri şeması ve faz bazlı uygulama belgeleri bulunuyor. Belgelerdeki Go kod iskeletleri, uygulamaya geçildiğinde başlangıç noktası olarak kullanılacak.

## Ne yapacak?

- **ReAct döngüsü:** Düşün → araç çağır → gözlemle. Dosya okuma, hedefli düzenleme (`edit_file`), dizin listeleme ve kalıcı PTY oturumunda komut çalıştırma araçları.
- **Güvenlik önce:** Komutlar salt okunur / onay gerektiren / engelli olarak sınıflandırılır; dosya erişimi çalışma dizinine hapsedilir (workspace root jail); LLM'e giden bağlamda gizli bilgiler maskelenir; tüm araç çağrıları ve onaylar audit loguna yazılır.
- **Hibrit model yönlendirme:** Basit adımlar yerel Ollama'da, zor adımlar bulut modellerde (Anthropic, OpenAI uyumlu API'ler); ardışık hatalarda buluta yükseltme ve token bütçesi.
- **Bağlam yönetimi:** Uzun çıktıları kırpma, bağlam %75 dolduğunda otomatik sıkıştırma, MCP sunucularından araç yükleme.
- **Çoklu ajan:** Alt ajan delegasyonu, paralel görevler için ayrı `git worktree`, uzman departman rolleri, beyin fırtınası (BRAINSTORM) ve inşa (BUILD) modları, DAG tabanlı görev planı.
- **Arayüzler:** Önce CLI, ardından bölünmüş ekran TUI kokpiti, son olarak xterm.js tabanlı web kokpiti.

Kapsam dışı: çok kiracılı bulut SaaS, tarayıcı otomasyonu / RPA.

## Yol haritası

Her faz, kendi eval kapısı geçilmeden bir sonrakine geçmez (ayrıntı: [docs/roadmap.md](docs/roadmap.md)).

| Faz | Odak | Çıkış kapısı |
| --- | --- | --- |
| 1 | Go iskeleti, LLM istemcisi, minimal ReAct döngüsü, dosya araçları ve jail | E01 |
| 2 | PTY daemon, komut izin motoru, `edit_file`, redaksiyon, SQLite kalıcılık, audit | E02–E06 |
| 3 | Çıktı kırpma, otomatik sıkıştırma, MCP istemcisi | E07–E08 |
| 4 | Alt ajanlar, git worktree, DAG planlayıcı, konsey modu, TUI | E09 |
| 5 | Uzak SSH düğüm havuzu, akıllı model yönlendirici | E10 |
| 6 | Web kokpiti, eklenti SDK'sı, tek ikili paketleme, canlı model eval'leri | E01–E10 |

## Belgeler

Tüm tasarım belgeleri [`docs/`](docs/) altında; okuma sırası için [docs/README.md](docs/README.md) dosyasına bakın. Başlangıç için:

- [Sistem mimarisi](docs/architecture/01-system-architecture.md)
- [Güvenlik politikası ve araç sözleşmeleri](docs/architecture/02-security-and-tool-contracts.md)
- [Ürün davranışı ve eval planı](docs/specs/product-behavior-and-eval-plan.md)
- [Faz 1 — Go iskeleti ve minimal ReAct döngüsü](docs/phases/phase-1-core-react.md)

[`docs/_archive/`](docs/_archive/) altındaki .docx ve .xlsx dosyaları belgelerin ilk kaynağıdır ve artık güncellenmemektedir; güncel kaynak Markdown belgeleridir.

## Lisans

[MIT](LICENSE)
