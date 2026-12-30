# Faz 5 — Uzak SSH Düğüm Havuzu ve Akıllı Model Yönlendirici

Bu doküman, sistemin dağıtık mimariye geçişini sağlayan Uzak SSH Düğüm Havuzu ile görev karmaşıklığına dayalı Akıllı Model Yönlendirici bileşenlerinin teknik tasarımını ve tam çalışan Go uygulamasını içerir.

> **Uygulama notu (Faz 5a — model yönlendirici):** [`internal/router/router.go`](../../internal/router/router.go).
>
> - İki katman vardır: varsayılan model (`--model`) ve isteğe bağlı güçlü model (`--strong-model`). Güçlü model verilmezse yönlendirme kapalıdır. İkisi aynı sunucuda ya da güçlü olan başka bir OpenAI uyumlu adreste (`--strong-url`, `--strong-api-key-env`) olabilir. Claude için `--strong-provider anthropic` (Faz 5b, aşağıda).
> - Kural sırası: art arda 2 başarısızlık → etiket (`--tag architecture|security`) → 6.000 token üstü → 2.500 token ve üstünde son 3 turda 3 düzenleme → aksi halde varsayılan model. `plan new`, konsey ve `architect` görevleri `architecture`, `reviewer` görevleri `security` etiketini kendiliğinden alır.
> - Başarısızlık nedeniyle güçlü modele geçen istek, düşen testler geçene kadar onda kalır. Ölçümde iş iki model arasında gidip geldiği için dağılıyordu.
> - Testler düşerken bitirmeye kalkan modelin işi de testler geçene kadar güçlü modele geçer. Ölçümde `qwen3:8b` dört koşunun ikisinde hiç düzenleme denemeden bıraktı ve güçlü modele sıra gelmedi.
> - Başarısızlık sayısına belgedekinden fazlası girer: bozuk araç çağrısı, boş ya da uydurma yanıt ve aynı dosyada başarısız düzenleme. Gerçek denemede 8B modelin takıldığı yer sunucu hataları değil bunlardı.
> - Seçilen sunucu yeniden denemelere rağmen yanıt vermezse (429, 5xx, bağlantı) diğer model denenir. Model yanıtı reddeder ya da yanıt yarıda kesilirse de öyle. Kalıcı hata (ör. yanlış anahtar) yedeğe geçirmez, kullanıcıya gösterilir. `--model-tier local|strong` kilitler; kilitliyken yedeğe geçilmez.
> - Uzak güçlü modele giden mesajlar gizli bilgi filtresinden geçer, ama okunan proje dosyaları oraya gider; oturum başında uyarı yazılır. Uzak adres `https` olmalıdır.
> - Yanıtlayan model ve nedeni audit kaydında, modele göre token sayısı `token_usage` tablosundadır. Token bütçesi iki model için ortaktır.
> - Aşağıdaki iskelet tasarım taslağıdır; SSH havuzu henüz yazılmadı.

> **Uygulama notu (Faz 5b — Anthropic adaptörü):** [`internal/llm/claude/claude.go`](../../internal/llm/claude/claude.go).
>
> - Resmi Go SDK'sı (`anthropic-sdk-go/v2`) kullanılır; ikili dosyayı yaklaşık 3,6 MB büyütür. SDK'nın kendi yeniden denemesi kapalıdır: yeniden deneme, devre kesici ve yedek model öbür sağlayıcılarla ortaktır.
> - Yanıt akışla alınır. `--timeout` tüm yanıtı değil, yanıtın başlamasını ve iki parça arasındaki sessizliği sınırlar; zor bir adım dakikalarca sürebilir.
> - Claude'un düşünme blokları sonraki isteklerde değişmeden geri gönderilir. Bellekte tutulurlar, veritabanına yazılmazlar. Bağlam sıkıştırılınca API eski blokları reddeder; o zaman bloklar bırakılır ve istek bir kez onlarsız gönderilir.
> - Yerel modelin geçmişi uyarlanır: bozuk araç argümanı bir nesneye sarılır, API'nin kabul etmediği çağrı kimlikleri değiştirilir.
> - Yarıda kesilen yanıttaki araç çağrısı çalıştırılmaz. Kimlik bilgisi yoksa istek hiç gönderilmez. `ant auth login` oturumu yalnızca Anthropic'in kendi adresine gider.
> - SDK'nın sunucu taraflı yedek modeli (`fallbacks`) kullanılmaz: reddedilen adımı kullanıcının seçtiği `--model` yapar.
> - Testler sahte bir sunucuyladır; gerçek API ile henüz denenmedi.

## 1. Amaç ve Kapsam

Bu fazın temel amacı, ajanın çalışma alanını tek bir yerel makineden SSH protokolü ile bağlanan dağıtık Linux sunucu havuzuna genişletmek ve işlem maliyet/başarım dengesini optimize eden dinamik bir LLM yönlendirme mimarisi kurmaktır.

- **Dağıtık PTY Yönetimi:** Ajanın yalnızca yerel sistemde değil, uzak Linux düğümleri üzerinde eşzamanlı ve kalıcı PTY (Pseudo-Terminal) oturumları açıp yönetmesi sağlanır.
- **Akıllı Yük Yönlendirme:** Gelen isteklerin karmaşıklığı analiz edilerek yerel Ollama modelleri ile bulut tabanlı yüksek akıl yürütme LLM'leri arasında dinamik ve maliyet etkin bir yönlendirme mekanizması kurulur.
## 2. Mimari Bileşenler

> **Uygulama notu (Faz 5c — uzak düğümler):** [`internal/node/node.go`](../../internal/node/node.go), [`internal/tools/shell/remote.go`](../../internal/tools/shell/remote.go).
>
> - `golang.org/x/crypto/ssh` yerine sistemdeki `ssh` programı kullanılır. Yeni bağımlılık gelmez, agentd özel anahtarı okumaz; `~/.ssh/config` (ProxyJump dahil), ssh-agent ve `known_hosts` olduğu gibi geçerlidir. Uzak bash, yereldekiyle aynı kalıcı kabuk koduyla sürülür.
> - Düğümler yalnızca kullanıcının `~/.agentd/nodes.json` dosyasından gelir. Parola girişi, agent ve port yönlendirme kapalıdır; `StrictHostKeyChecking=yes` zorunludur. TOFU agentd'de yoktur: kullanıcı makineye ilk kez kendi terminalinden bağlanır.
> - Uzakta salt okunur komutlar da onay ister. Oturum izni yalnızca aynı düğümde geçerlidir. Alt ajanlar, plan görevleri, konsey ve salt okunur oturumlar uzak makineye erişemez.
> - Kopan bağlantı sonraki komutta yeniden kurulur. Yarım kalan komut yinelenmez; model, sonucunu denetlemesi için uyarılır. Kendiliğinden 1/3/10 sn'lik yeniden deneme yoktur.
> - Henüz yok: dosya aktarma, tek çağrıyla birden çok düğümde çalıştırma, oturuma özel `/tmp/agentd-workspaces` dizini (komutlar düğümün `dir` dizininde çalışır).
> - Testler geçici bir yerel `sshd` ile gerçek ssh üzerinden de koşar; başka bir makineyle denenmedi.

### Uzak SSH Düğüm Havuzu (`internal/ssh/pool.go`)

- `golang.org/x/crypto/ssh` paketi üzerine kurgulanmış ed25519 anahtar tabanlı yetkilendirme mimarisi.
- Bağlantı kopmalarına karşı otomatik arkaplan `Keep-Alive` kontrolleri ve şeffaf `Reconnect` mekanizması.
- Oturum düzeyinde uzak sunucuda `RequestPty` ile tam donanımlı interaktif terminal desteği.
- Çoklu düğüm desteği: İstek bazlı `target_node` parametresi ile hedeflenen sunucuya yönlendirme.
### Akıllı Model Yönlendirici (`internal/router/router.go`)

Görevin yapısını ve mesaj geçmişini analiz eden kural ve sınıflandırıcı tabanlı hibrit karar katmanı:

| Katman | Desteklenen Modeller | Kullanım Senaryoları ve Görev Tipleri |
| --- | --- | --- |
| **Yerel Hızlı Katman** | Ollama (Qwen2.5-Coder, Llama3.2) | Dosya okuma/yazma, basit `grep`/`ls` komutları, log özetleme ve düşük riskli rutin adımlar. |
| **Yüksek Akıl Yürütme Katmanı** | Bulut API (Claude 3.5 Sonnet, GPT-4o) | Çok dosyalı mimari refaktör, karmaşık hata ayıklama, güvenlik audit'leri veya yerel modelin 2 kez başarısız olması. |

- **Fallback Escalation Engine:** Yerel katmanda gerçekleşen üst üste 2 başarısızlık durumunda otomatik olarak üst katman bulut modeline geçiş (escalation).
## 3. Tam Çalışan Go Kod İskeletleri

### 3.1 `internal/ssh/pool.go`

```go
package ssh

import (
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// NodeConfig uzak SSH düğümünün yapılandırma parametreleridir.
type NodeConfig struct {
	ID             string
	Addr           string // "host:port"
	User           string
	KeyPath        string
	KnownHostsPath string // Varsayılan: ~/.ssh/known_hosts (strict)
	Timeout        time.Duration
}

// NodeConn SSH istemcisini ve durum bilgisini tutar.
type NodeConn struct {
	Config NodeConfig
	Client *ssh.Client
	mu     sync.Mutex
}

// SSHPool tüm uzak düğüm bağlantılarını yönetir.
type SSHPool struct {
	nodes map[string]*NodeConn
	mu    sync.RWMutex
}

func NewSSHPool() *SSHPool {
	return &SSHPool{
		nodes: make(map[string]*NodeConn),
	}
}

// AddNode havuza yeni bir SSH düğümü ekler ve bağlantıyı başlatır.
func (p *SSHPool) AddNode(cfg NodeConfig) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	key, err := os.ReadFile(cfg.KeyPath)
	if err != nil {
		return fmt.Errorf("özel anahtar okunamadı (%s): %w", cfg.KeyPath, err)
	}

	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return fmt.Errorf("anahtar ayrıştırılamadı: %w", err)
	}

	hostKeyCallback, err := knownhosts.New(cfg.KnownHostsPath)
	if err != nil {
		return fmt.Errorf("known_hosts yüklenemedi (%s): %w", cfg.KnownHostsPath, err)
	}

	sshConfig := &ssh.ClientConfig{
		User:            cfg.User,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: hostKeyCallback,
		Timeout:         cfg.Timeout,
	}

	client, err := ssh.Dial("tcp", cfg.Addr, sshConfig)
	if err != nil {
		return fmt.Errorf("ssh bağlantısı başarısız (%s): %w", cfg.Addr, err)
	}

	nodeConn := &NodeConn{
		Config: cfg,
		Client: client,
	}

	p.nodes[cfg.ID] = nodeConn
	go p.keepAliveWorker(nodeConn)

	return nil
}

// OpenPTY belirtilen düğüm üzerinde interaktif bir PTY oturumu açar.
func (p *SSHPool) OpenPTY(nodeID string, stdout, stderr io.Writer, stdin io.Reader) (*ssh.Session, error) {
	p.mu.RLock()
	node, exists := p.nodes[nodeID]
	p.mu.RUnlock()

	if !exists {
		return nil, fmt.Errorf("düğüm bulunamadı: %s", nodeID)
	}

	node.mu.Lock()
	defer node.mu.Unlock()

	session, err := node.Client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("oturum oluşturulamadı: %w", err)
	}

	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}

	if err := session.RequestPty("xterm-256color", 80, 40, modes); err != nil {
		session.Close()
		return nil, fmt.Errorf("pty isteği reddedildi: %w", err)
	}

	session.Stdout = stdout
	session.Stderr = stderr
	session.Stdin = stdin

	if err := session.Shell(); err != nil {
		session.Close()
		return nil, fmt.Errorf("shell başlatılamadı: %w", err)
	}

	return session, nil
}

func (p *SSHPool) keepAliveWorker(node *NodeConn) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		node.mu.Lock()
		if node.Client == nil {
			node.mu.Unlock()
			continue
		}

		_, _, err := node.Client.SendRequest("keepalive@openssh.com", true, nil)
		if err != nil {
			p.reconnectNode(node)
		}
		node.mu.Unlock()
	}
}

func (p *SSHPool) reconnectNode(node *NodeConn) {
	key, err := os.ReadFile(node.Config.KeyPath)
	if err != nil {
		return
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return
	}

	hostKeyCallback, err := knownhosts.New(node.Config.KnownHostsPath)
	if err != nil {
		return
	}

	sshConfig := &ssh.ClientConfig{
		User:            node.Config.User,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: hostKeyCallback,
		Timeout:         node.Config.Timeout,
	}

	client, err := ssh.Dial("tcp", node.Config.Addr, sshConfig)
	if err == nil {
		if node.Client != nil {
			node.Client.Close()
		}
		node.Client = client
	}
}
```

### 3.2 internal/router/router.go

```go
package router

import (
	"context"
	"errors"
	"strings"
	"sync"
)

type ProviderTier string

const (
	TierLocalFast ProviderTier = "LOCAL_FAST" // Ollama: Qwen2.5-Coder / Llama3.2
	TierCloudHigh ProviderTier = "CLOUD_HIGH" // Cloud: Claude 3.5 Sonnet / GPT-4o
)

type TaskRequest struct {
	Prompt        string
	ContextFiles  []string
	FailCount     int
	PreferredTier ProviderTier
}

type ModelProvider interface {
	Execute(ctx context.Context, prompt string) (string, error)
	GetTier() ProviderTier
}

type Router struct {
	localProvider ModelProvider
	cloudProvider ModelProvider
	mu            sync.Mutex
}

func NewRouter(local, cloud ModelProvider) *Router {
	return &Router{
		localProvider: local,
		cloudProvider: cloud,
	}
}

// RouteAndExecute görevi analiz eder ve uygun katmana yönlendirir.
func (r *Router) RouteAndExecute(ctx context.Context, req *TaskRequest) (string, ProviderTier, error) {
	targetTier := r.determineTier(req)

	var provider ModelProvider
	if targetTier == TierLocalFast {
		provider = r.localProvider
	} else {
		provider = r.cloudProvider
	}

	output, err := provider.Execute(ctx, req.Prompt)
	if err != nil {
		// Fallback Escalation: Yerel model hatasında doğrudan bulut katmanına yükselt
		if targetTier == TierLocalFast && r.cloudProvider != nil {
			req.FailCount++
			return r.executeCloudFallback(ctx, req)
		}
		return "", targetTier, err
	}

	return output, targetTier, nil
}

func (r *Router) determineTier(req *TaskRequest) ProviderTier {
	// Otomatik Fallback Escalation kuralı: 2 veya daha fazla başarısızlık
	if req.FailCount >= 2 {
		return TierCloudHigh
	}

	// Karmaşık mimari veya güvenlik sorguları bulut katmanına yönlendirilir
	promptLower := strings.ToLower(req.Prompt)
	complexKeywords := []string{"refactor", "architecture", "security audit", "vulnerability", "optimize database"}
	for _, kw := range complexKeywords {
		if strings.Contains(promptLower, kw) {
			return TierCloudHigh
		}
	}

	// Çoklu dosya bağlamı sınırı (örn. 5 veya daha fazla dosya etkileşimi)
	if len(req.ContextFiles) >= 5 {
		return TierCloudHigh
	}

	return TierLocalFast
}

func (r *Router) executeCloudFallback(ctx context.Context, req *TaskRequest) (string, ProviderTier, error) {
	output, err := r.cloudProvider.Execute(ctx, req.Prompt)
	if err != nil {
		return "", TierCloudHigh, errors.New("hem yerel hem de bulut katmanı başarısız oldu: " + err.Error())
	}
	return output, TierCloudHigh, nil
}
```

## 4. Faz 6'ya Geçiş Kontrol Listesi

Faz 6 aşamasına sorunsuz geçiş sağlamak için tamamlanması gereken nihai doğrulama adımları:

- REST ve WebSocket Kokpit API katmanının tamamlanması.
- Web tabanlı canlı terminal bağlantısı için xterm.js entegrasyonu.
- `pkg/sdk` modüler eklenti mimarisinin doğrulanması.
- Tüm bağımlılıkların ve arayüzün tek bir Go ikili dosyasına (`single binary build`) paketlenmesi.
