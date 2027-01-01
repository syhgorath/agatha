# Faz 3 — Bağlam Yönetimi, Otomatik Sıkıştırma ve MCP Entegrasyonu

Bu teknik doküman, otonom kodlama ajanının üçüncü geliştirme fazına ait mimari bileşenleri, veri akışını ve üretime hazır Go kod kodlama iskeletlerini içermektedir.

## 1. Amaç ve Kapsam

Uzun süreli (long-running) otonom ajan oturumlarında karşılaşılan en kritik zorluk, büyük dil modellerinin (LLM) sınırlandırılmış bağlam penceresi (context window) kapasitesinin dolması ve taşmasıdır. Bu fazın temel amaçları:

- **Bağlam Taşmasını Önleme:** Terminal çıktıları ve araç yanıtları gibi yüksek hacimli verileri akıllı şekilde kırparak ham log dosyalarına yönlendirmek.
- **Dinamik Bağlam Sıkıştırma:** Belirlenen token eşiklerinde geçmiş mesajları LLM tabanlı özetleme ile küçülterek bağlamı efektif kullanmak.
- **Kalıcı Hafıza Yapılandırması:** Oturumlar arası deneyim ve proje kurallarının `AGENT.md` ve SQLite veritabanı üzerinde taşınmasını sağlamak.
- **Harici Araç Ekosistemi (MCP):** Model Context Protocol (MCP) standardı üzerinden dış araçları stdio JSON-RPC 2.0 ile ajanın yetenek kümesine dinamik olarak dahil etmek.
## 2. Mimari Bileşenler

### Bileşen Özeti

| Bileşen Adı | Dosya Yolu | Temel İşlev |
| --- | --- | --- |
| **Akıllı Çıktı Kırpma** | `internal/memory/truncator.go` | 200 satır / 8KB aşan çıktıları disk loguna yazıp ilk 30 ve son 30 satırı dönme. |
| **Otomatik Sıkıştırma** | `internal/memory/compactor.go` | %75 token limitinde mesajları `Sistem + Özet + Son 4 Mesaj` formatına getirme. |
| **Kalıcı Proje Hafızası** | `AGENT.md` + SQLite | Proje kuralları ve dinamik bilgi birikimini oturumlar arasında koruma. |
| **MCP İstemci Yöneticisi** | `internal/mcp/client.go` | Stdio JSON-RPC 2.0 protokolü ile harici araçları kaydetme ve çalıştırma. |

### Akıllı Çıktı Kırpma (`internal/memory/truncator.go`)

Terminal komut çıktıları veya dosya okuma işlemleri 200 satırı ya da 8KB boyutu aştığında, ham içerik `/tmp/agent-logs/<session_id>/<call_id>.log` dizinine yazılır. LLM'e sadece bağlamı korumak adına ilk 30 ve son 30 satır gönderilir; orta kısım kırpılır ve diskteki tam log dosyasının yolu referans olarak eklenir.

### Otomatik Bağlam Sıkıştırma (`internal/memory/compactor.go`)

Token tüketim tahmini (karakter sayısı / 4) + güvenlik marjı formülü ile anlık izlenir. Toplam token miktarı, kullanılan modelin maksimum bağlam penceresinin %75'ine ulaştığında otomatik özetleme döngüsü tetiklenir. Eski konuşma geçmişi LLM kullanılarak tek bir özet metnine dönüştürülür. Yeni bağlam: **Sistem Mesajı + Geçmiş Özet + Son 4 Mesaj** yapısına indirgenir.

### Kalıcı Proje Hafızası (`AGENT.md` + SQLite)

- `AGENT.md`**:** Projeye özel stil rehberleri, mimari kararlar ve direktiflerin saklandığı statik/dinamik Markdown dosyası.
- **SQLite Deposu:** Faz 2'de kurulan `internal/store` katmanı üzerinde; oturumlar boyunca ajanın öğrendiği hata çözümleri, bağımlılık haritaları ve dinamik çalışma zamanı notlarının saklandığı ilişkisel veritabanı.
### MCP İstemci Yöneticisi (`internal/mcp/client.go`)

Model Context Protocol (MCP) standartlarına uygun olarak harici MCP sunucu süreçleri `stdio` üzerinden başlatılır. `initialize`, `tools/list` ve `tools/call` JSON-RPC 2.0 çağrıları ile harici araçlar çalışma zamanında keşfedilir ve ajanın merkezi tools.Registry yapısına kaydolur.

## 3. Tam Çalışan Go Kod İskeletleri

> **Uygulama notu (Faz 3a):** Çıktı kırpma ve bağlam sıkıştırma [`internal/memory`](../../internal/memory) olarak uygulandı; güncel kaynak oradadır. İskeletten bilinçli farklar ve düzeltilen hatalar:
> - **Log yeri ve izinleri:** `/tmp/agent-logs` (0755/0644) herkesçe okunabilir olduğu için loglar `~/.agentd/logs/<oturum>/` altına 0700/0600 izinle yazılır. Çıktı diske yazılmadan **önce** redakte edilir.
> - **Kuyruk sınırı:** "Son 4 mesaj" bir araç yanıtında başlarsa çağrısından ayrılır ve OpenAI uyumlu API isteği reddeder; kesme noktası çağrının başına geri çekilir.
> - **Özetin rolü:** Özet güvenilmeyen araç çıktılarından üretildiği için `system` rolüyle değil, veri olduğu belirtilmiş `<conversation_summary>` zarflı bir `user` mesajı olarak eklenir.
> - **Asıl istek korunur:** Sistem mesajıyla birlikte kullanıcının ilk isteği de hiçbir zaman özetlenmez.
> - **Token tahmini:** Sağlayıcı `usage.prompt_tokens` döndürdüyse o değer esas alınır, yalnızca sonradan eklenen mesajlar `chars/4 × 1.2` ile tahmin edilir.
> - **Fallback:** Özetleme başarısız olursa en eski adımlar (çağrı + yanıtları birlikte) eşiğin altına inene kadar atılır ve audit'e yazılır.
> - Kabuk aracının 16 KB'lık kendi kesmesi kaldırıldı (tam log eksik kalıyordu); `read_file` aralıksız okumada 200 satır döner (kırpma eşiğiyle aynı).
> - Bağlam penceresi `--context-tokens` (varsayılan 8192) ile verilir. Ollama'nın OpenAI uyumlu uç noktası pencereyi istek başına ayarlamaz; sunucuda `OLLAMA_CONTEXT_LENGTH` aynı değere ayarlanmalıdır.

> **Uygulama notu (Faz 3b — kalıcı geçmiş ve sürdürme):** [`internal/store/migrations/003_messages.sql`](../../internal/store/migrations/003_messages.sql) `messages` tablosunu ve `sessions.read_only` sütununu ekler.
> - Motor konuşmayı her adımdan sonra, araç çağrısını ise **onay sorulmadan önce** kaydeder; içerik ve araç argümanları redakte edilir. Sıkıştırma geçmişi kısalttığı için kayıt eklenmez, değiştirilir.
> - `Engine.Resume`: güncel sistem talimatı geçerlidir; yanıtı kaydedilmemiş araç çağrılarına `INTERRUPTED` sonucu eklenir (yeniden **çalıştırılmaz**) ve modele kesinti notu ile kullanıcının isteğe bağlı ek talimatı verilir. Oturum `ClaimSession` ile atomik sahiplenilir (`paused`/`failed` → `active`); iki süreç aynı oturumu sürdüremez, sahiplenme başarısızsa oturumun durumuna dokunulmaz.
> - Çökme kurtarma: geçmişi kayıtlı, sahibi ölmüş `active` oturum `failed` yerine `paused` olur; `paused` oturum 24 saat (`store.ResumeWindow`) içinde sürdürülmezse `abandoned`. Geçmişsiz (Faz 3b öncesi) oturumlar eskisi gibi kapatılır.
> - Arayüz: `agentd --resume <oturum> ["ek talimat"]`, daemon'da `{"type":"resume"}` (`agentd --daemon --resume`). Daemon'da hâlâ çalışan oturum için `resume` reddedilir.
> - Veritabanının WAL ve paylaşımlı bellek dosyaları da 0600 yapılır (konuşma geçmişi orada da bulunur).

> **Uygulama notu (Faz 3b — proje hafızası):** [`004_project_memory.sql`](../../internal/store/migrations/004_project_memory.sql) ve [`internal/tools/memory`](../../internal/tools/memory). İskeletteki "ajanın öğrendiği hata çözümleri ve notlar" için model `remember` aracını kullanır.
> - **Kalıcı prompt injection'a karşı:** not sonraki oturumların ilk mesajına girdiği için güvenilmeyen bir araç çıktısı modeli kalıcı not yazmaya yönlendirebilir. Bu yüzden her not tam metniyle onaya gelir ve oturum boyu izin verilmez (`OnceOnly`); not redakte edilir (en fazla 500 karakter) ve sonraki oturumlarda `<untrusted_tool_output tool="project_memory">` zarfıyla, onaylı ama eskimiş olabilecek veri olarak verilir.
> - Notlar workspace'e göre ayrılır; yeni oturuma en yeni 20 not verilir. Salt okunur oturumda araç yoktur. Yönetim: `agentd memory list | forget <id> | clear --yes`.

> **Uygulama notu (Faz 3d — dayanıklılık):** [`internal/llm/resilience.go`](../../internal/llm/resilience.go) ve motorda token bütçesi; değerler `configuration-schema.md` `router.retry`, `router.circuit_breaker`, `router.token_budget` ile aynıdır.
> - **Retry:** 3 deneme, 1 sn / 3 sn bekleme; yalnızca 429, 5xx ve taşıma hataları (`TransportError`: bağlantı, zaman aşımı, yarım yanıt). `Retry-After` (saniye ya da HTTP tarihi) en fazla 60 sn'ye kadar uygulanır, daha uzunsa beklenmeden hata dönülür. İptal edilmiş bağlam yeniden denenmez. Her yeniden deneme kullanıcıya uyarılır ve audit'e `llm_retry` yazılır.
> - **Devre kesici:** art arda 3 geçici hata → 60 sn açık (sağlayıcıya gidilmez) → tek deneme (yarı açık). Kalıcı hata (ör. 400) sunucunun ayakta olduğunu gösterdiği için başarı sayılır; iptal edilen deneme hakkı bırakılır (aksi halde kesici açık kalıyordu). Daemon tüm oturumlara tek kesici verir.
> - **Token bütçesi:** `--token-budget` (varsayılan: yalnızca yerel modelle 200000, uzak model varsa 100000). Güvenli taraf: çağrıdan önce hem yerel tahmin hem sağlayıcının son prompt boyutu üzerinden kontrol edilir (yalnızca yerel tahmine bakınca bir çağrı bütçeyi aşabiliyordu), sayımda `max(sağlayıcı, tahmin)` kullanılır. Sıkıştırma özeti de bütçeden harcar; yetmezse özetsiz yönteme düşülür. Sapma %5'i aşarsa oturumda bir kez `token_usage_drift`. Alt ajan bütçe rezervasyonu Faz 4'tedir.

### 3.1. Akıllı Çıktı Kırpma (`internal/memory/truncator.go`)

```go
package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	MaxLines = 200
	MaxBytes = 8192 // 8 KB
	HeadKeep = 30
	TailKeep = 30
)

type OutputTruncator struct {
	LogDir string
}

func NewOutputTruncator(sessionID string) (*OutputTruncator, error) {
	dir := filepath.Join("/tmp/agent-logs", sessionID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create log dir: %w", err)
	}
	return &OutputTruncator{LogDir: dir}, nil
}

func (t *OutputTruncator) ProcessOutput(callID string, input string) (string, error) {
	lines := strings.Split(input, "\n")
	byteLen := len([]byte(input))

	if len(lines) <= MaxLines && byteLen <= MaxBytes {
		return input, nil
	}

	logPath := filepath.Join(t.LogDir, fmt.Sprintf("%s.log", callID))
	if err := os.WriteFile(logPath, []byte(input), 0644); err != nil {
		return "", fmt.Errorf("failed to write full log: %w", err)
	}

	if len(lines) > MaxLines {
		head := strings.Join(lines[:HeadKeep], "\n")
		tail := strings.Join(lines[len(lines)-TailKeep:], "\n")
		truncatedLines := len(lines) - (HeadKeep + TailKeep)

		return fmt.Sprintf(
			"%s\n\n... [%d lines truncated. Full output saved to: %s] ...\n\n%s",
			head, truncatedLines, logPath, tail,
		), nil
	}

	// Byte limit exceeded but lines within limit
	headLines := lines[:len(lines)/2]
	tailLines := lines[len(lines)/2:]
	return fmt.Sprintf(
		"%s\n\n... [Output truncated due to size limits. Full output saved to: %s] ...\n\n%s",
		strings.Join(headLines, "\n"), logPath, strings.Join(tailLines, "\n"),
	), nil
}
```

### 3.2. Otomatik Bağlam Sıkıştırma (internal/memory/compactor.go)

```go
package memory

import (
	"context"
	"fmt"
)

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type LLMSummarizer interface {
	Summarize(ctx context.Context, messages []Message) (string, error)
}

type ContextCompactor struct {
	ContextWindowSize int
	ThresholdRatio    float64
	Summarizer        LLMSummarizer
}

func NewContextCompactor(windowSize int, summarizer LLMSummarizer) *ContextCompactor {
	return &ContextCompactor{
		ContextWindowSize: windowSize,
		ThresholdRatio:    0.75,
		Summarizer:        summarizer,
	}
}

func (c *ContextCompactor) EstimateTokens(messages []Message) int {
	totalChars := 0
	for _, msg := range messages {
		totalChars += len(msg.Content) + len(msg.Role)
	}
	// Heuristic: 1 token approx 4 characters + 20% safety margin
	estimated := int(float64(totalChars/4) * 1.20)
	return estimated
}

func (c *ContextCompactor) ShouldCompact(messages []Message) bool {
	threshold := int(float64(c.ContextWindowSize) * c.ThresholdRatio)
	return c.EstimateTokens(messages) >= threshold
}

func (c *ContextCompactor) Compact(ctx context.Context, messages []Message) ([]Message, error) {
	if !c.ShouldCompact(messages) || len(messages) <= 5 {
		return messages, nil
	}

	var systemMsg Message
	var startIndex int

	if messages[0].Role == "system" {
		systemMsg = messages[0]
		startIndex = 1
	} else {
		systemMsg = Message{Role: "system", Content: "You are a helpful coding assistant."}
		startIndex = 0
	}

	// Keep last 4 messages intact
	tailStartIndex := len(messages) - 4
	if tailStartIndex <= startIndex {
		return messages, nil
	}

	toSummarize := messages[startIndex:tailStartIndex]
	summaryText, err := c.Summarizer.Summarize(ctx, toSummarize)
	if err != nil {
		return nil, fmt.Errorf("compact summarization failed: %w", err)
	}

	compacted := make([]Message, 0, 6)
	compacted = append(compacted, systemMsg)
	compacted = append(compacted, Message{
		Role:    "system",
		Content: fmt.Sprintf("[CONVERSATION SUMMARY]: %s", summaryText),
	})
	compacted = append(compacted, messages[tailStartIndex:]...)

	return compacted, nil
}
```

### 3.3. MCP İstemci Yöneticisi (internal/mcp/client.go)

```go
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
)

type JSONRPCRequest struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      uint64      `json:"id"`
	Method  string      `json:"method"`
	Params  interface{} `json:"params,omitempty"`
}

type JSONRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      uint64          `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   interface{}     `json:"error,omitempty"`
}

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type ListToolsResult struct {
	Tools []Tool `json:"tools"`
}

type Client struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	seq    uint64
	mu     sync.Mutex
}

func NewClient(command string, args ...string) (*Client, error) {
	cmd := exec.Command(command, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	return &Client{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
	}, nil
}

func (c *Client) sendRequest(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	id := atomic.AddUint64(&c.seq, 1)
	req := JSONRPCRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}

	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')

	if _, err := c.stdin.Write(data); err != nil {
		return nil, err
	}

	reader := bufio.NewReader(c.stdout)
	respLine, err := reader.ReadBytes('\n')
	if err != nil {
		return nil, err
	}

	var resp JSONRPCResponse
	if err := json.Unmarshal(respLine, &resp); err != nil {
		return nil, err
	}

	if resp.Error != nil {
		return nil, fmt.Errorf("MCP error response: %v", resp.Error)
	}

	return resp.Result, nil
}

func (c *Client) Initialize(ctx context.Context) error {
	params := map[string]interface{}{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]interface{}{},
		"clientInfo": map[string]string{
			"name":    "Go-Autonomous-Agent",
			"version": "1.0.0",
		},
	}
	_, err := c.sendRequest(ctx, "initialize", params)
	return err
}

func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	raw, err := c.sendRequest(ctx, "tools/list", nil)
	if err != nil {
		return nil, err
	}
	var res ListToolsResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return res.Tools, nil
}

func (c *Client) CallTool(ctx context.Context, name string, arguments map[string]interface{}) (string, error) {
	params := map[string]interface{}{
		"name":      name,
		"arguments": arguments,
	}
	raw, err := c.sendRequest(ctx, "tools/call", params)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (c *Client) Close() error {
	_ = c.stdin.Close()
	_ = c.stdout.Close()
	return c.cmd.Process.Kill()
}
```

> **Uygulama notu (Faz 3c — MCP istemcisi):** [`internal/mcp`](../../internal/mcp); aşağıdaki iskelet (3.3) yerine güncel kaynak oradadır. Kapsam: stdio taşıma ve tools yeteneği; istemci hiçbir yetenek (sampling, roots, elicitation) bildirmez.
> - **Protokol:** önce `server/discover` (MCP `2026-07-28`, her istekte `_meta`) denenir; sunucu başka bir hatayla yanıtlarsa ya da 5 sn içinde yanıtlamazsa eski `initialize` + `notifications/initialized` (`2025-11-25` … `2024-11-05`) gönderilir, ilk başarılı yanıt kazanır. `-32022` (desteklenmeyen sürüm) gelirse eskiye dönülmez. `tools/list` sayfalaması izlenir; `input_required` yalnızca `requestState` ile en fazla 3 kez yeniden denenir, girdi istenirse hata döner. Sunucunun `ping` isteği yanıtlanır, diğer istekleri `-32601` alır. Zaman aşımında `notifications/cancelled` gönderilir.
> - **Yapılandırma:** iskeletteki YAML yerine `~/.agentd/mcp.json` (JSON, bilinmeyen alan hata). Workspace içindeki bir dosyadan **okunmaz**: depo içeriği güvenilmezdir ve bir depo onaysız komut çalıştıran bir sunucu tanımlayamamalı. Dosya grup ya da başkalarınca yazılabiliyorsa reddedilir. Sunucular `workspaces` ile projeye bağlanır (dağıtık: her proje kendi sunucusu).
> - **Adlandırma ve izin:** fonksiyon adlarında `:` kullanılamadığı için model tarafında `mcp__<sunucu>__<araç>` (en fazla 64 karakter, geçersiz karakterler `_`), onay kartında ve izin anahtarında `mcp:<sunucu>:<araç>`. Varsayılan `ask` (her çağrıda onay, oturum izni yalnızca o araç); `allow` onaysız, `deny` modele gösterilmez; `tools` doluysa yalnızca listelenen araçlar açılır (gerçek denemede `server-everything`'in 23 aracından 4'ünü bırakmak için 19 `deny` girdisi gerekiyordu ve sunucunun sonradan eklediği araçlar kendiliğinden açılıyordu). Sunucunun `readOnlyHint` gibi işaretleri güvenilmez olduğu için karara katılmaz. Salt okunur oturumda yalnızca `allow` araçları.
> - **Güvenilmez veri:** araç açıklaması kısaltılır (1024 karakter), redakte edilir ve `[external MCP tool …]` ile işaretlenir; şema 16 KB, sunucu başına 64 araç sınırı. Çıktı motorun ortak yolundan geçer: redaksiyon, kırpma, `<untrusted_tool_output>` zarfı. İkili içerik (görüntü, ses, blob) modele verilmez.
> - **Süreç güvenliği:** sunucu kendi süreç grubunda, workspace kökünde ve en az ortamla (`PATH`, `HOME`, … + `env`'de adı verilenler) başlar; model API anahtarları geçmez. stderr redakte edilip debug loga yazılır, başlatma hatasında son satırları gösterilir. Kapatma: stdin kapatılır → 2 sn → `SIGTERM` (grup) → 2 sn → `SIGKILL`.
> - **Dayanıklılık:** istek zaman aşımı 30 sn (`default_timeout_sec`, sunucu başına `timeout_sec`); çöken sunucu bir sonraki çağrıda yeniden başlatılır; art arda 3 zaman aşımı/taşıma hatasında sunucunun devre kesicisi 60 sn açılır. Sunucunun yanıt verdiği hatalar (`isError`, JSON-RPC hatası) ve kullanıcının iptali sayılmaz. Açılamayan sunucu oturumu durdurmaz, uyarı verilir.
> - **Arayüz:** `--mcp-config` (tek seferlik ve `serve`), `agentd mcp list`. Daemon'da her oturum kendi sunucu süreçlerini açar. `notifications/tools/list_changed` loglanır; araç listesi oturum boyunca sabittir (onaylanan araç kümesi değişmesin).
> - **E08:** [`tests/eval/mcp_test.go`](../../tests/eval/mcp_test.go) ve [`cmd/agentd/mcp_test.go`](../../cmd/agentd/mcp_test.go): test ikilisi sahte stdio MCP sunucusu olarak başlatılır ([`internal/mcp/mcptest`](../../internal/mcp/mcptest)).

## 4. Faz 4'e Geçiş Kontrol Listesi

Faz 3 tamamlandıktan sonra, gelişmiş mimari aşama olan **Faz 4**'e geçmeden önce doğrulanması gereken gereksinimler aşağıda listelenmiştir:

- **Çoklu Alt Ajan (Sub-Agent) Delegasyonu:** Ana ajanın karmakarışık görevleri alt görevlere bölüp paralel alt ajanlara devretme yeteneğinin doğrulanması.
- **Git Worktree İzolasyonu:** Her bir alt ajanın ana çalışma dizinini bozmadan bağımsız Git worktree alanlarında güvenli kod geliştirebilmesi.
- **Bubble Tea Kokpit Arayüzü:** Terminal UI (TUI) mimarisinin Bubble Tea ile bölünmüş ekranda (split-screen) ajan durumlarını, canlı logları ve alt ajan hareketlerini gösterecek şekilde yapılandırılması.
