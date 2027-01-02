# Faz 6 — Web Kokpiti, Eklenti SDK ve Tek İkili Paketleme

> **Uygulama notu (Faz 6a — web kokpiti):** [`internal/web/web.go`](../../internal/web/web.go), sayfa [`internal/web/static`](../../internal/web/static).
>
> - Kokpit, daemon'ın Unix soketinin sıradan bir istemcisidir. İzin, onay, redaksiyon, workspace kilidi ve audit terminaldekiyle aynı koddan geçer; tarayıcı ham komut çalıştıramaz.
> - WebSocket ve xterm.js yerine satır başına bir JSON akıtan düz HTTP yanıtı ve sade bir sayfa kullanılır. Bilgi tek yönde akar, yanıtlar ayrı istektir; yeni bağımlılık yoktur. Ajanın komutları renk ve imleç hareketi olmadan satır satır gelir (`agentd tui` ile aynı).
> - Taslaktaki `CheckOrigin: return true` ve kimliksiz uç noktalar **kullanılmaz**: o haliyle açık olan herhangi bir web sitesi kullanıcının bilgisayarında komut onaylayabilirdi.
> - Erişim: her başlangıçta üretilen 256 bitlik anahtar `Authorization` başlığında istenir (çerez yok, bu yüzden CSRF de yok). Anahtar adresin `#` bölümünde taşınır, sayfa onu adres çubuğundan siler. `Host` başlığı dinlenen adresle aynı olmalıdır (DNS rebinding). Yalnızca loopback dinlenir; TLS olmadığı için ağa açma seçeneği yoktur, uzaktan kullanım için SSH tüneli gerekir.
> - Model, dosya ve komut metni sayfada yalnızca metin olarak gösterilir; CSP satır içi betiği ve dış adresleri kapatır.
> - Onay isteğinin kimliği vardır (`approval_id`). Bayat bir sekme, yanıtlanmış bir kartla sonraki isteği onaylayamaz. Komut düzenlenince "bu oturumda hep izin ver" kapanır.
> - `Replay` isteyen istemciye oturumun geçmişi (son 1000 olay, 3000 çıktı satırı) gönderilir. Biten son 20 oturum bellekte kalır; daha eskilerin konuşması veritabanından okunur (Faz 6f), yarıda kalanlar sürdürülebilir.
> - Tarayıcı bir adrese en fazla 6 bağlantı açar: aynı anda 6 sekmede oturum izlenirse sonraki istekler bekler.
> - Aşağıdaki iskelet tasarım taslağıdır; `pkg/sdk` yerine klasör tabanlı eklentiler yazıldı (Faz 6d notu).

> **Uygulama notu (Faz 6d — eklentiler):** [`internal/plugin`](../../internal/plugin), komut [`cmd/agentd/plugin.go`](../../cmd/agentd/plugin.go).
>
> - Eklenti süreç içinde çalışan Go kodu değil, her çağrıda başlatılan ayrı bir programdır: JSON girdi, metin çıktı. Taslaktaki `SecurityRule` ve `Hook` türleri yazılmadı; eklenti izin kurallarını değiştiremez.
> - `plugin.json` eklenti yazarının, `plugins.json` kullanıcınındır. Yetkiler (açık, onaysız araçlar, ortam değişkenleri, projeler) yalnızca ikincisindedir.
> - Kurulum klasörü kopyalar; gösterilen ve kurulan dosyalar aynıdır. Sembolik bağ kabul edilmez: bağın gösterdiği yer ajanın yazabildiği bir proje olabilir. Başkalarınca yazılabilen dosyalı eklenti açılmaz.
> - Kurulu bir eklentinin dosyalarını kullanıcı elle değiştirirse izinleri sürer; `add` ile yenilenirse onaysız çalışma izni sıfırlanır.
> - Kokpitteki açma isteği, ekranda gösterilen `plugin.json` içeriğinin özetini taşır. Dosya bu arada değiştiyse açılmaz, yeni hali gösterilir.

> **Uygulama notu (Faz 6f — oturum yönetimi):** [`internal/daemon/archive.go`](../../internal/daemon/archive.go), [`internal/store/archive.go`](../../internal/store/archive.go), [`internal/engine/transcript.go`](../../internal/engine/transcript.go).
>
> - Yeni istekler: `history`, `archive` (`session_id` boşsa bitenlerin hepsi), `unarchive`, `delete`; `list` isteğinde `archived`. Çalışan ya da başka bir sürecin (ör. açık `agentd tui`) elindeki oturum `ERR_IN_USE` ile reddedilir.
> - Eski konuşma modele giden geçmişten kurulur: proje notları ve motorun modele kullanıcı ağzından yazdığı hatırlatmalar gösterilmez. Komut çıktıları kırpılmış halleriyledir. Çok uzun geçmişin yalnızca sonu gönderilir.
> - Silme, alt ajan oturumlarını da siler; yoksa üst oturumsuz kalıp listeye girerlerdi. Audit logu güvenlik kaydı olduğu için değişmez, git checkpoint'leri kendi süreleri dolunca silinir.
> - Arşivdeki oturum sürdürülürse arşivden çıkar. Yarıda kalan ve duraklatılan oturumlar topluca arşivlenmez, çünkü sürdürülebilirler.
> - Silme onayı sayfanın içindedir: `Agatha.app` penceresi tarayıcının hazır onay kutusunu göstermez.

> **Uygulama notu (Faz 6g — değişen dosyalar):** [`internal/git/diff.go`](../../internal/git/diff.go), [`internal/daemon/diff.go`](../../internal/daemon/diff.go).
>
> - Fark, oturumun ilk checkpoint'i ile bitişte alınan `session end` checkpoint'i arasındadır. Bitiş checkpoint'i yalnızca o çalıştırmada bir değişiklik adımı olduysa alınır ve `agentd checkpoints` listesinde de görünür.
> - Bitişi saklanmamış oturum (bu sürümden eski ya da çökmüş) klasörün şu anki haliyle karşılaştırılır ve ekranda bu söylenir.
> - Oturum sürerken ya da sürdürülmeden önce kullanıcının yaptığı değişiklikler ayırt edilemez, farkta görünür. `.gitignore`'daki dosyalar checkpoint'e girmediği için görünmez.
> - Mesaj sınırı nedeniyle dosya başına 64 KB gösterilir; sığmayan farkın yerine adı ve satır sayıları kalır.

> **Uygulama notu (Faz 6h — macOS bildirimleri):** [`packaging/macos/Notices.swift`](../../packaging/macos/Notices.swift).
>
> - Oturum listesini sayfa değil uygulama kabuğu 3 saniyede bir izler: gizli pencerede WebKit sayfanın zamanlayıcılarını durdurur. Bildirim yalnızca Agatha önde değilken ya da penceresi kapalıyken gönderilir. 3 saniyeden kısa süren bir iş bildirilmeyebilir.
> - Bildirimde "Onayla" düğmesi yoktur; ne onaylandığı pencerede görülmelidir.
> - Yerel (ad-hoc) imza yeter ve izin yeniden derleyince korunur. macOS geçici klasördeki uygulamaya ise bildirim izni vermez (`UNErrorDomain 1`); denemek için `make install-app` ile kurulmalıdır.

> **Uygulama notu (Faz 6i — yeni görev formu):** [`internal/daemon/form.go`](../../internal/daemon/form.go), [`internal/web/static/form.js`](../../internal/web/static/form.js).
>
> - Klasör seçici sayfanın içindedir: tarayıcı sayfaya seçilen klasörün tam yolunu vermez. Daemon yalnızca açılan klasörün alt klasör adlarını döner; alt klasörlerin içine bakmaz, çünkü macOS Belgeler ve Masaüstü için izin sorar.
> - Son projeler oturum kayıtlarından gelir (arşivdekiler dahil, en fazla 6); artık var olmayan klasörler gösterilmez.
> - Model seçimi `--model`'in yerine geçer; `--strong-model` ayarı değişmez. Token bütçesi ve bağlam penceresi daemon'ın ayarıdır, modele göre değişmez.

> **Uygulama notu (Faz 6j — model ve token göstergesi):** [`internal/web/static/usage.js`](../../internal/web/static/usage.js), `TokensUsed` olayı.
>
> - Gösterilen sayı bütçeye sayılandır: sağlayıcının bildirdiği ile yerel tahminin büyüğü. Eski oturumdaki toplam `token_usage` tablosundan gelir ve sağlayıcının sayısıdır, bu yüzden biraz küçük olabilir.
> - Alt ajan harcamasını kendi kimliğiyle bildirir; bitince ana oturumun olayı `absorbed` ile bunu toplama aldığını söyler, iki kez sayılmaz.
> - Konseyde her konuşmacının ayrı bütçesi olduğu için yalnızca toplam gösterilir.

> **Uygulama notu (Faz 6k — oturum arama ve gruplama):** [`internal/daemon/search.go`](../../internal/daemon/search.go), [`internal/web/static/list.js`](../../internal/web/static/list.js).
>
> - Aramayı daemon yapar, çünkü sayfada yalnızca son 50 oturum vardır. Aranan kelimeler `POST /api/search` gövdesinde gider; adrese yazılmaz.
> - Konuşmanın tamamında aranmaz: yalnızca ilk istek, klasör adı ve model.
> - Plan ve konsey isteğine eklenen dosya listesi artık başlıkta ve aramada görünmez.

> **Uygulama notu (Faz 6l — arka plan işleri):** [`internal/web/static/jobs.js`](../../internal/web/static/jobs.js), `JobsChanged` olayı, `stop_job` isteği.
>
> - Bir iş başlayınca ya da bitince çalışanların tamamı yeniden gönderilir. Daemon yalnızca son listeyi saklar; olay sınırına takılmaz ve sonradan bağlanan da görür.
> - Olay veritabanına yazılmaz: işler oturumla birlikte kapanır, eski oturumda gösterilecek iş yoktur.
> - Komutlar gönderilmeden önce maskelenir.

> **Uygulama notu (Faz 6b — tanı ve paketleme):** [`cmd/agentd/doctor.go`](../../cmd/agentd/doctor.go), [`cmd/agentd/service.go`](../../cmd/agentd/service.go), [`Makefile`](../../Makefile).
>
> - `agentd doctor` yalnızca okur: dizin ya da veritabanı oluşturmaz, modele istek göndermez, MCP sunucularını ve SSH bağlantılarını başlatmaz. Anthropic'e hiç istek atmaz. Çalışmayı engelleyen sorunda çıkış kodu 1'dir, uyarıda 0.
> - Denetimler: model sunucusu, model adı, araç desteği ve bağlam penceresi (Ollama), güçlü model, veri dizini izinleri, veritabanı bütünlüğü ve şema sürümü, `mcp.json`, `nodes.json`, bash, git, daemon.
> - `agentd service` servis dosyasını yazdırır ama kurmaz. Servisler kabuk ayarlarını okumadığı için `PATH` ve `AGENTD_*` dosyaya konur, API anahtarları konmaz.
> - `make dist`: macOS ve Linux için dört paket ve `SHA256SUMS`. goreleaser kullanılmaz; ek araç gerektirmez. CI her PR'da paketleri derler.
> - `v*` etiketi push'lanınca [`release.yml`](../../.github/workflows/release.yml) testleri çalıştırır ve **taslak** sürüm açar; yayınlamak elle yapılır.
> - Paketler imzalı değildir: tarayıcıyla indirilen macOS ikilisini Gatekeeper engeller (`xattr -d com.apple.quarantine agentd`).
> - `make app` / `make install-app` ([`packaging/macos`](../../packaging/macos)): `Agatha.app`, `serve --web`'i başlatıp kokpiti bir WebKit penceresinde açan küçük bir Swift kabuğudur; kural içermez, Go tarafı CGO'suz ve bağımlılıksız kalır. Sürüm `VERSION` dosyasından gelir.
> - Uygulama `agentd`'yi `--until-stdin-closes` ile başlatır: uygulama çökse bile `agentd` kapanır ve temizliğini bitirir.
> - Uygulama yereldir (ad-hoc) imzalıdır ve yalnızca derlendiği işlemci türünde çalışır. Başka bir Mac'e gönderilirse Gatekeeper engeller; dağıtım için Apple Developer imzası ve noter onayı gerekir. Sürüm iş akışı bu yüzden uygulamayı yayınlamaz.
> - launchd dosyasının biçimi `plutil` ile doğrulandı; servis olarak yüklenip denenmedi. systemd dosyası Linux'ta denenmedi.

> **Uygulama notu (Faz 6e — gerçek modelle ölçüm):** [`cmd/agentd/bench.go`](../../cmd/agentd/bench.go), [`internal/bench`](../../internal/bench).
>
> - `agentd bench` işleri gerçek oturum koduyla yaptırır; yalnızca onayı insan yerine dar bir kural verir (`bench.AllowCommand`).
> - Puanı modelin cevabı değil testler belirler: değiştirilen testler geri konur, gizli testler eklenir. Modelin eklediği testler yalnızca işin parçasıysa sayılır.
> - Sunucu çökerse ölçüm durur ve sonuç modele yazılmaz. Süre, token bütçesi ve adım sınırı ise modelin sonucudur.
> - Her koşunun veritabanı, audit logu ve projesi geçici dizindedir; MCP ve SSH kapalıdır. Bitmeyen koşuların dosyaları incelenmek üzere kalır.
> - CI'da çalışmaz: yerel model gerekir ve sonuç koşudan koşuya değişir.

> **Uygulama notu (Faz 6c — planlar ve konsey kokpitte):** [`cmd/agentd/desk.go`](../../cmd/agentd/desk.go), [`internal/web/static/board.js`](../../internal/web/static/board.js).
>
> - Plan ve konsey kuralları tek yerdedir (`desk.go`): `agentd plan`, `agentd council` ve daemon aynı fonksiyonları çağırır, aynı kayıtları kullanır.
> - Model kullanan işlemler (plan yazma, plan çalıştırma, konsey turu, kilitleme) `op` alanı dolu bir `start` ile sıradan birer daemon oturumudur; onay, iptal, geçmiş ve yeniden bağlanma değişmeden çalışır. Diğerleri tek yanıtlı `board` isteğidir.
> - Proje kilidini yalnızca plan çalıştırmak alır ve buna istemci değil daemon karar verir. Çalışan plan değiştirilemez, ikinci kez başlatılamaz.
> - Şimdiden yanlış olduğu belli olan istek (onaysız plan, git deposu olmayan klasör, açık öneri varken kilitleme, belirsiz "tamam") oturum açmadan reddedilir.
> - Kullanıcının yazdığı metinlerdeki sırlar kaydedilmeden maskelenir. Bu, `agentd plan edit` için de yeni bir düzeltmedir: önceden metin veritabanına olduğu gibi yazılıyordu.
> - Konsey turunun iki konuşmacısı oturum listesinde tek satırdır.
> - Kesilen bir plan koşusu `agentd resume` ile değil, planı yeniden çalıştırarak sürer.
> - Kokpitte olmayanlar: modül açıklamasını değiştirme, dolaylı etkilenen görevleri de yeniden yaptırma (`plan edit --deep`), görev kartının JSON hali (`plan card`).
> - Sayfanın JavaScript'i için otomatik test yoktur; tarayıcıda elle denendi.

> **Uygulama notu (Faz 6c-2 — görev sohbeti ve referans damıtma):** [`internal/planner/talk.go`](../../internal/planner/talk.go), [`internal/engine/talk.go`](../../internal/engine/talk.go), [`internal/reference`](../../internal/reference/reference.go).
>
> - Sohbet göreve aittir: model yalnızca o görevi, dayandığı sonuçları, kaynaklarını ve kendi sohbetini görür; projeyi okuyabilir, değiştiremez. Görev başına son 20 tur saklanır.
> - Sohbet geçmişi işi yapan ajana hiç verilmez (taslaktaki `chat_summary` yerine). Model yeni görev metni önerir; kullanıcı kabul ederse (`plan accept`) sonuç `plan edit` ile aynıdır: görev `DRAFT`, ona dayananlar `STALE` olur.
> - Kaynak: web adresi, GitHub dosyası ya da deposu (README), proje dosyası ya da yapıştırılan metin. Görev başına en fazla 3 kaynak, kaynak başına 400 token özet. Kısa metin özetlenmeden aynen eklenir. Kaynak eklemek ve çıkarmak görevi yeniden onaya düşürür.
> - Özetleyen modelin aracı yoktur ve proje bilgisi almaz: sayfaya yazılmış bir talimat ona bir şey okutamaz. Özet her yerde güvenilmez veri zarfıyla taşınır ve sırlar maskelenir.
> - Adresi yalnızca kullanıcı verir; modelin sayfa indiren bir aracı yoktur. Yalnızca http ve https; yerel ağ, bu bilgisayar ve bulut kimlik adresleri, yönlendirmeler dahil, bağlanırken reddedilir. Bu yüzden vekil sunucu ayarları kullanılmaz. En çok 2 MB indirilir, modele ilk 12.000 baytı verilir; kesildiyse kartta yazar.
> - Ham kaynak saklanmaz (taslaktaki `.agent/assets` yok). Sayfa sonradan değişirse özet değişmez; yenilemek için çıkarıp yeniden eklemek gerekir.
> - Ekran görüntüsü okunmaz: varsayılan yerel modeller yalnızca metin okur. İçeriği tarayıcıda JavaScript ile oluşan sayfalar da okunamaz.
> - Cevap yazılırken plan değişirse tur yeni hale eklenir; plan çalışmaya başladıysa cevap gösterilir ama kaydedilmez.

## 1. Amaç ve Kapsam

Bu fazın temel amacı, arka planda çalışan sistem daemon'ını modern, yüksek performanslı bir Web/Masaüstü kontrol paneline kavuşturmak, sistemi harici geliştiricilere açacak modüler bir Go eklenti mimarisi (`pkg/sdk`) inşa etmek ve dağıtım süreçlerini tamamen basitleştirmektir.

- **Web/Masaüstü Kontrol Paneli:** Arka plan servisinin durumunu izlemek, canlı PTY (`xterm.js`) üzerinden terminal erişimi sağlamak ve ajan olay akışını anlık olarak görselleştirmek.
- **Eklenti SDK (**`pkg/sdk`**):** Çekirdek kod tabanına (`internal/`) dokunmadan üçüncü taraf geliştiricilerin yeni araçlar, özel güvenlik kuralları ve model adaptörleri eklemesine olanak tanıyan tip güvenli Go arayüzleri sağlamak.
- **Tek İkili (Single Binary) Dağıtım:** Go 1.16+ `embed.FS` yeteneklerini kullanarak tüm static web arayüzü varlıklarını derleme aşamasında ana ikiliye gömmek; `CGO_ENABLED=0` ile bağımsız, dış kütüphane gereksinimsiz platform paketleri oluşturmak.
## 2. Mimari Bileşenler

```
+-----------------------------------------------------------------------------------+

|                                 SINGLE BINARY                                     |
|                                                                                   |
|  +-----------------------+   +-------------------------------------------------+  |
|  |   web/ (embed.FS)     |   |               internal/api/server.go            |  |
|  |  - xterm.js App       | <--->  REST Endpoints (/api/v1/...)                  |  |
|  |  - Event Stream UI    |   |  WebSocket Engine (/ws/pty/{id})                |  |
|  +-----------------------+   +-------------------------------------------------+  |
|                                                      ^                            |
|                                                      | System Events & PTY Stream |
|                                                      v                            |
|  +-----------------------------------------------------------------------------+  |
|  |                             pkg/sdk (Plugin System)                         |  |
|  |  +--------------------+  +--------------------+  +-----------------------+  |  |
|  |  | ToolPlugin Interf. |  | Lifecycle Hooks    |  | Security Rule Interf. |  |  |
|  |  +--------------------+  +--------------------+  +-----------------------+  |  |
|  +-----------------------------------------------------------------------------+  |
+-----------------------------------------------------------------------------------+
```

### 2.1 REST & WebSocket Kokpit Sunucusu (internal/api/server.go)

- **Oturum ve Görev Yönetimi:** `/api/sessions` üzerinden aktif ajan oturumlarının listelenmesi ve `/api/tasks` üzerinden yeni görevlerin kuyruğa alınması.
- **Güvenlik ve Onay Mekanizması:** Kritik yetki gerektiren sistem komutları için `/api/approvals/{id}` endpoint'i üzerinden kullanıcı onay yanıtlarının işlenmesi.
- **Çift Yönlü WebSocket Köprüsü:** `/ws/pty/{session_id}` uç noktası aracılığıyla, işletim sistemi PTY'si ile ön yüzdeki terminal arasında düşük gecikmeli, tam çift yönlü (full-duplex) veri aktarımı.
### 2.2 Gömülü Web Kokpit Arayüzü (`web/` + `embed.FS`)

- **Sol Panel (Ajan Akışı & Kontrol):** Canlı durum rozetleri (`THINKING`, `WAITING_APPROVAL`, `EXECUTING`), sistem telemetrisi ve beklemedeki komutlar için tek tıkla onay/red butonları.
- **Sağ Panel (Canlı Terminal):** WebSocket üzerinden bağlanan, ANSI renk kodlarını ve karmaşık CLI çıktılarını tam uyumlulukla destekleyen `xterm.js` tabanlı terminal ekranı.
### 2.3 Modüler Eklenti SDK (`pkg/sdk/plugin.go`)

- **İzolasyon ve Esneklik:** Çekirdek mimariyi bozmadan sisteme yeni yetenekler kazandıran katı arayüz sözleşmeleri (`Plugin`, `ToolPlugin`, `Hook`).
- **Yaşam Döngüsü Kancaları:** Görev başlangıcı, komut öncesi denetim, hata durumları ve oturum sonlanması gibi kritik anlarda çalışan olay dinleyicileri.
### 2.4 Tek İkili Derleme ve Dağıtım (`Makefile` / `goreleaser`)

- **Sıfır Bağımlılık:** `CGO_ENABLED=0` ile statik bağlama yapılarak Linux (amd64/arm64) ve macOS (Apple Silicon/Intel) mimarilerine tek komutla çapraz derleme. Windows, ConPTY adaptörü gelene kadar WSL2 üzerinden desteklenir.
- **Servis Entegrasyonları:** Üretim ortamlarında arka plan servisi olarak çalıştırmak üzere hazır `systemd` unit dosyaları ve macOS `launchd` plist şablonları.
## 3. Tam Çalışan Go Kod İskeletleri

### 3.1 SDK Eklenti Sözleşmeleri (`pkg/sdk/plugin.go`)

```go
package sdk

import (
	"context"
	"fmt"
)

// PluginVersion SDK sürümler arası uyumluluk kontrolü için kullanılır.
const PluginVersion = "1.0.0"

// PluginType eklentinin tipini belirler.
type PluginType string

const (
	PluginTypeTool     PluginType = "TOOL"
	PluginTypeSecurity PluginType = "SECURITY"
	PluginTypeHook     PluginType = "HOOK"
)

// Manifest eklenti hakkında meta verileri içerir.
type Manifest struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Version     string     `json:"version"`
	Description string     `json:"description"`
	Type        PluginType `json:"type"`
}

// Plugin tüm eklentilerin uygulamasının zorunlu olduğu temel arayüzdür.
type Plugin interface {
	Manifest() Manifest
	Init(ctx context.Context) error
	Shutdown(ctx context.Context) error
}

// ToolPlugin ajanın çalıştırabileceği özel araçları tanımlar.
type ToolPlugin interface {
	Plugin
	Execute(ctx context.Context, input []byte) ([]byte, error)
	ParameterSchema() string
}

// HookPlugin sistem olaylarını dinleyen yaşam döngüsü kancalarıdır.
type HookPlugin interface {
	Plugin
	OnBeforeExecute(ctx context.Context, cmd string) (bool, error)
	OnAfterExecute(ctx context.Context, cmd string, exitCode int) error
}

// Registry sisteme kayıtlı eklentileri yönetir.
type Registry struct {
	plugins map[string]Plugin
}

func NewRegistry() *Registry {
	return &Registry{
		plugins: make(map[string]Plugin),
	}
}

func (r *Registry) Register(p Plugin) error {
	m := p.Manifest()
	if _, exists := r.plugins[m.ID]; exists {
		return fmt.Errorf("eklenti zaten kayıtlı: %s", m.ID)
	}
	r.plugins[m.ID] = p
	return nil
}

func (r *Registry) GetPlugin(id string) (Plugin, bool) {
	p, ok := r.plugins[id]
	return p, ok
}
```

### 3.2 Web Kokpiti ve Static Embed Sunucusu (internal/api/server.go)

```go
package api

import (
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"sync"

	"github.com/gorilla/websocket"
)

// staticUI gömülü ön yüz dosyalarını tutar.
//go:embed all:web/dist
var staticUI embed.FS

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		return true // Production ortamında origin kontrolü sıkılaştırılmalıdır.
	},
}

type Server struct {
	listenAddr string
	mu         sync.Mutex
	sessions   map[string]bool
}

func NewServer(listenAddr string) *Server {
	return &Server{
		listenAddr: listenAddr,
		sessions:   make(map[string]bool),
	}
}

func (s *Server) Start() error {
	mux := http.NewServeMux()

	// REST API Endpoint'leri
	mux.HandleFunc("/api/v1/sessions", s.handleSessions)
	mux.HandleFunc("/api/v1/approvals/", s.handleApprovals)

	// WebSocket PTY Endpoint
	mux.HandleFunc("/ws/pty/", s.handlePTYWebSocket)

	// Static Dosya Sunucusu (embed.FS)
	subFS, err := fs.Sub(staticUI, "web/dist")
	if err != nil {
		return err
	}
	mux.Handle("/", http.FileServer(http.FS(subFS)))

	log.Printf("Web Kokpiti başlatılıyor: http://%s", s.listenAddr)
	return http.ListenAndServe(s.listenAddr, mux)
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status":   "active",
		"sessions": []string{"sess-01", "sess-02"},
	})
}

func (s *Server) handleApprovals(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Yalnızca POST desteklenir", http.StatusMethodNotAllowed)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"approved": true}`))
}

func (s *Server) handlePTYWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("WebSocket yükseltme hatası: %v", err)
		return
	}
	defer conn.Close()

	log.Println("Yeni PTY WebSocket bağlantısı kuruldu.")
	
	for {
		messageType, p, err := conn.ReadMessage()
		if err != nil {
			log.Printf("Bağlantı kesildi: %v", err)
			break
		}
		// PTY giriş verisini işleme ve istemciye yankılama (Echo/PTY Bridge)
		if err := conn.WriteMessage(messageType, p); err != nil {
			break
		}
	}
}
```

### 3.3 Otomasyon ve Derleme Betiği (Makefile)

Windows hedefi bilerek yoktur: PTY katmanı (`creack/pty`) Unix'e özgüdür. Windows kullanıcıları WSL2 içinde `linux-amd64` ikilisini çalıştırır; yerel ConPTY adaptörü yazılana kadar `GOOS=windows` derlemesi yayınlanmaz (bkz. [Sistem Mimarisi §3](../architecture/01-system-architecture.md)).

```makefile
BINARY_NAME=agentd
VERSION=1.0.0
BUILD_DIR=bin
CGO_ENABLED=0
LDFLAGS=-s -w -X main.Version=$(VERSION)

.PHONY: all build clean cross-compile

all: clean build

build:
	@echo "==> Tek ikili paket derleniyor..."
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=$(CGO_ENABLED) go build -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME) ./cmd/agentd

cross-compile:
	@echo "==> Çapraz platform derlemeleri başlatılıyor..."
	@mkdir -p $(BUILD_DIR)
	# Linux 64-bit (Windows'ta WSL2 içinde de bu ikili kullanılır)
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME)-linux-amd64 ./cmd/agentd
	# Linux ARM64
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME)-linux-arm64 ./cmd/agentd
	# macOS Apple Silicon
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME)-darwin-arm64 ./cmd/agentd
	# macOS Intel
	GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 go build -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME)-darwin-amd64 ./cmd/agentd

clean:
	@echo "==> Derleme dizini temizleniyor..."
	@rm -rf $(BUILD_DIR)
```
---

## 4. Üretim (Production) Doğrulama ve Yayın Kontrol Listesi

| Kategori | Kontrol Adımı | Doğrulama Yöntemi | Durum |
| :--- | :--- | :--- | :---: |
| **Güvenlik** | TLS 1.3 / mTLS yapılandırması | WebSocket ve REST uç noktalarının HTTPS üzerinden doğrulanması. | [ ] |
| **Güvenlik** | Token Tabanlı Yetkilendirme | API ve WS bağlantılarında Bearer JWT doğrulamasının aktifliği. | [ ] |
| **Performans** | `embed.FS` Varlık Sıkıştırma | Gzip/Brotli middleware entegrasyonu ile statik dosya optimizasyonu. | [ ] |
| **Performans** | PTY Akış Limiti | WebSocket başı bant genişliği ve tampon (buffer) bellek sınırları. | [ ] |
| **Telemetri** | Token ve Maliyet Takibi | Metriklerin Prometheus / OpenTelemetry formatında dışa aktarımı. | [ ] |
| **Dağıtım** | Servis Yapılandırması | `systemd` ve `launchd` servislerinin otomatik başlatma doğrulması. | [ ] |
| **Dağıtım** | Cross-Compile İkili Testi | Linux ve macOS çıktılarının (Windows için WSL2 içinde Linux ikilisinin) bağımsız ortamlarda çalıştırılması. | [ ] |
