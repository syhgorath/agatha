# Faz 1 — Go Başlangıç İskeleti ve Minimal ReAct Döngüsü

Bu doküman, harici kütüphane bağımlılığı olmadan yalnızca Go standart kütüphanesi kullanarak yerel veya bulut LLM'ler ile çalışan minimal bir ReAct (Reasoning + Acting) ajanı mimarisini tanımlar.

## 1. Amaç ve Kapsam

Bu fazın temel amacı, dış bağımlılıklara ihtiyaç duymadan, sürdürülebilir ve yüksek performanslı bir otonom ajan altyapısı kurmaktır.

- **Sıfır Harici Bağımlılık:** Sadece Go standart kütüphanesi (`net/http`, `encoding/json`, `os`, `os/exec`, `context`) kullanılarak geliştirilir.
- **OpenAI API Uyumluluğu:** Hem yerel Ollama (`http://localhost:11434/v1/chat/completions`) hem de OpenAI uyumlu bulut servisleri destekler.
- **ReAct Döngüsü:** Modeli gözlem, düşünme ve eylem adımları üzerinden yöneten döngüsel mantık içerir.
## 2. Proje Başlatma ve Klasör Yapısı

Proje modülü başlatmak ve standart klasör hiyerarşisini oluşturmak için aşağıdaki komutları çalıştırın:

```bash
mkdir -p agatha && cd agatha
go mod init agatha

mkdir -p cmd/agentd
mkdir -p internal/llm
mkdir -p internal/tools/fs
mkdir -p internal/engine
```

### Proje Mimari Şeması

| Dizin / Dosya | Sorumluluk ve Açıklama |
| --- | --- |
| `cmd/agentd/main.go` | Giriş noktası. Çevre değişkenlerini okur, istemci ve araçları yapılandırıp döngüyü başlatır. |
| `internal/llm/client.go` | OpenAI uyumlu Chat Completions REST API istemcisi ve JSON veri yapıları. |
| `internal/tools/registry.go` | Ajanın kullanabileceği sistem araçlarının tanımı (`Tool` arayüzü) ve kayıt defteri. |
| `internal/tools/fs/` | `read_file` ve `list_dir` araçları ile Workspace Root Jail (`ResolveInRoot`). |
| `internal/engine/react.go` | ReAct döngüsünün durum makinesi (`IDLE`, `THINKING`, `EXECUTING`) ve yürütme motoru. |

## 3. Tam Çalışan Go Kod İskeleti

### 3.1. `internal/llm/client.go`

```go
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ChatRequest struct {
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Tools    []ToolDef `json:"tools,omitempty"`
}

type ToolDef struct {
	Type     string      `json:"type"`
	Function FunctionDef `json:"function"`
}

type FunctionDef struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Parameters  interface{} `json:"parameters"`
}

type ChatResponse struct {
	Choices []struct {
		Message Message `json:"message"`
	} `json:"choices"`
}

type Client struct {
	BaseURL    string
	ApiKey     string
	Model      string
	HTTPClient *http.Client
}

func NewClient(baseURL, apiKey, model string) *Client {
	return &Client{
		BaseURL: baseURL,
		ApiKey:  apiKey,
		Model:   model,
		HTTPClient: &http.Client{
			Timeout: 60 * time.Second,
		},
	}
}

func (c *Client) Complete(ctx context.Context, messages []Message, tools []ToolDef) (*Message, error) {
	reqBody := ChatRequest{
		Model:    c.Model,
		Messages: messages,
		Tools:    tools,
	}

	data, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("marshal error: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", c.BaseURL+"/chat/completions", bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("request creation error: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	if c.ApiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.ApiKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("http request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("api error [%d]: %s", resp.StatusCode, string(bodyBytes))
	}

	var chatResp ChatResponse
	if err := json.NewDecoder(resp.Body).Decode(&chatResp); err != nil {
		return nil, fmt.Errorf("decode response error: %w", err)
	}

	if len(chatResp.Choices) == 0 {
		return nil, fmt.Errorf("empty choices in response")
	}

	return &chatResp.Choices[0].Message, nil
}
```

### 3.2. `internal/tools/registry.go`

Kayıt defteri yalnızca `Tool` arayüzünü ve araç kaydını tutar. Dosya araçları mimari paket ağacına uygun olarak `internal/tools/fs` altında yer alır (bkz. [Sistem Mimarisi §2](../architecture/01-system-architecture.md)).

```go
package tools

import (
	"fmt"

	"agatha/internal/llm"
	"agatha/internal/tools/fs"
)

type Tool interface {
	Definition() llm.ToolDef
	Execute(argsJSON string) (string, error)
}

type Registry struct {
	tools map[string]Tool
}

// NewRegistry, dosya araçlarını verilen workspace root'a hapsedilmiş olarak kaydeder.
func NewRegistry(workspaceRoot string) *Registry {
	r := &Registry{tools: make(map[string]Tool)}
	r.Register(&fs.ReadFileTool{Root: workspaceRoot})
	r.Register(&fs.ListDirTool{Root: workspaceRoot})
	return r
}

func (r *Registry) Register(t Tool) {
	r.tools[t.Definition().Function.Name] = t
}

func (r *Registry) GetDefinitions() []llm.ToolDef {
	defs := make([]llm.ToolDef, 0, len(r.tools))
	for _, t := range r.tools {
		defs = append(defs, t.Definition())
	}
	return defs
}

func (r *Registry) Execute(name, argsJSON string) (string, error) {
	t, ok := r.tools[name]
	if !ok {
		return "", fmt.Errorf("tool not found: %s", name)
	}
	return t.Execute(argsJSON)
}
```

### 3.2.1. `internal/tools/fs/jail.go` — Workspace Root Jail

Faz 1 çıkış kapısının parçası olan path traversal koruması. Göreli yollar workspace root'a göre çözülür; sembolik linkler `filepath.EvalSymlinks` ile açılır ve sonuç `filepath.Rel` ile root dışına çıkıyorsa istek reddedilir. Mutlak yollar yalnızca çözümlendikten sonra root içinde kalıyorsa kabul edilir.

```go
package fs

import (
	"fmt"
	"path/filepath"
	"strings"
)

// ResolveInRoot, p yolunu workspaceRoot içine hapseder ve gerçek (symlink'i açılmış) yolu döner.
func ResolveInRoot(workspaceRoot, p string) (string, error) {
	realRoot, err := filepath.EvalSymlinks(workspaceRoot)
	if err != nil {
		return "", fmt.Errorf("workspace root çözümlenemedi: %w", err)
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(realRoot, p)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(realRoot, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("PERMISSION_DENIED: yol workspace root dışına çıkıyor: %s", p)
	}
	return real, nil
}
```

### 3.2.2. `internal/tools/fs/fs.go` — `read_file` ve `list_dir`

`read_file` sözleşmesi [Araç Sözleşmeleri §2](../architecture/02-security-and-tool-contracts.md) ile uyumludur: `path` zorunlu, `start_line` / `end_line` opsiyonel (1-tabanlı); çıktı satır numaralı içerik ve toplam satır sayısıdır.

```go
package fs

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"agatha/internal/llm"
)

// ReadFile Tool Implementation
type ReadFileTool struct {
	Root string
}

func (t *ReadFileTool) Definition() llm.ToolDef {
	return llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name:        "read_file",
			Description: "Reads a file inside the workspace with line numbers.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path": map[string]interface{}{
						"type":        "string",
						"description": "File path relative to the workspace root",
					},
					"start_line": map[string]interface{}{
						"type":        "integer",
						"description": "First line to return (1-based, optional)",
					},
					"end_line": map[string]interface{}{
						"type":        "integer",
						"description": "Last line to return (inclusive, optional)",
					},
				},
				"required": []string{"path"},
			},
		},
	}
}

func (t *ReadFileTool) Execute(argsJSON string) (string, error) {
	var args struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("INVALID_ARGS: %w", err)
	}

	path, err := ResolveInRoot(t.Root, args.Path)
	if err != nil {
		return "", err
	}

	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	var b strings.Builder
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		if args.StartLine > 0 && lineNum < args.StartLine {
			continue
		}
		if args.EndLine > 0 && lineNum > args.EndLine {
			continue // toplam satır sayısı için saymaya devam et
		}
		fmt.Fprintf(&b, "%4d | %s\n", lineNum, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}

	fmt.Fprintf(&b, "(toplam %d satır)\n", lineNum)
	return b.String(), nil
}

// ListDir Tool Implementation
type ListDirTool struct {
	Root string
}

func (t *ListDirTool) Definition() llm.ToolDef {
	return llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name:        "list_dir",
			Description: "Lists files and directories inside the workspace.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"path": map[string]interface{}{
						"type":        "string",
						"description": "Directory path relative to the workspace root",
					},
				},
				"required": []string{"path"},
			},
		},
	}
}

func (t *ListDirTool) Execute(argsJSON string) (string, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("INVALID_ARGS: %w", err)
	}

	path, err := ResolveInRoot(t.Root, args.Path)
	if err != nil {
		return "", err
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	for _, entry := range entries {
		kind := "[FILE]"
		if entry.IsDir() {
			kind = "[DIR] "
		}
		fmt.Fprintf(&b, "%s %s\n", kind, entry.Name())
	}
	return b.String(), nil
}
```

### 3.3. internal/engine/react.go

```go
package engine

import (
	"context"
	"fmt"
	"log"

	"agatha/internal/llm"
	"agatha/internal/tools"
)

type State string

const (
	StateIdle      State = "IDLE"
	StateThinking  State = "THINKING"
	StateExecuting State = "EXECUTING"
)

type Engine struct {
	client        *llm.Client
	registry      *tools.Registry
	maxIterations int
	currentState  State
}

func NewEngine(client *llm.Client, registry *tools.Registry, maxIterations int) *Engine {
	return &Engine{
		client:        client,
		registry:      registry,
		maxIterations: maxIterations,
		currentState:  StateIdle,
	}
}

func (e *Engine) Run(ctx context.Context, userPrompt string) (string, error) {
	messages := []llm.Message{
		{Role: "user", Content: userPrompt},
	}

	for i := 0; i < e.maxIterations; i++ {
		e.currentState = StateThinking
		log.Printf("[State: %s] Step %d/%d - Waiting for model response...", e.currentState, i+1, e.maxIterations)

		respMsg, err := e.client.Complete(ctx, messages, e.registry.GetDefinitions())
		if err != nil {
			e.currentState = StateIdle
			return "", fmt.Errorf("llm completion failed: %w", err)
		}

		messages = append(messages, *respMsg)

		if len(respMsg.ToolCalls) == 0 {
			e.currentState = StateIdle
			return respMsg.Content, nil
		}

		e.currentState = StateExecuting
		for _, call := range respMsg.ToolCalls {
			log.Printf("[State: %s] Executing tool: %s", e.currentState, call.Function.Name)
			
			output, err := e.registry.Execute(call.Function.Name, call.Function.Arguments)
			if err != nil {
				output = fmt.Sprintf("Error executing tool: %v", err)
			}

			messages = append(messages, llm.Message{
				Role:       "tool",
				Content:    output,
				ToolCallID: call.ID,
			})
		}
	}

	e.currentState = StateIdle
	return "", fmt.Errorf("max iterations reached (%d) without final answer", e.maxIterations)
}
```

### 3.4. cmd/agentd/main.go

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"agatha/internal/engine"
	"agatha/internal/llm"
	"agatha/internal/tools"
)

func main() {
	baseURL := os.Getenv("OLLAMA_BASE_URL")
	if baseURL == "" {
		baseURL = "http://localhost:11434/v1"
	}

	modelName := os.Getenv("MODEL_NAME")
	if modelName == "" {
		modelName = "llama3.2"
	}

	apiKey := os.Getenv("OPENAI_API_KEY")

	log.Printf("Starting agent using base URL: %s, model: %s", baseURL, modelName)

	workspaceRoot, err := os.Getwd()
	if err != nil {
		log.Fatalf("workspace root belirlenemedi: %v", err)
	}

	client := llm.NewClient(baseURL, apiKey, modelName)
	registry := tools.NewRegistry(workspaceRoot)
	eng := engine.NewEngine(client, registry, 10)

	prompt := "Mevcut dizindeki dosyaları listele ve ardından 'go.mod' dosyasının içeriğini satır numaralarıyla oku."
	if len(os.Args) > 1 {
		prompt = os.Args[1]
	}

	log.Printf("Prompt: %s", prompt)
	
	result, err := eng.Run(context.Background(), prompt)
	if err != nil {
		log.Fatalf("Fatal error running engine: %v", err)
	}

	fmt.Println("\n--- FINAL ANSWER ---")
	fmt.Println(result)
}
```

### Çıktı ve Test Çalıştırma

Ajanı test etmek için aşağıdaki komutları kullanabilirsiniz:

```
# Yerel Ollama varsayılan ayarları ile çalıştırma
go run cmd/agentd/main.go

# Özel model veya uzak sunucu yapılandırması ile çalıştırma
OLLAMA_BASE_URL="http://localhost:11434/v1" MODEL_NAME="qwen2.5" go run cmd/agentd/main.go "internal/engine dizininde hangi dosyalar var?"
```

## 4. Faz 2'ye Geçiş Kontrol Listesi

Bir sonraki aşamaya geçmeden önce tamamlanması gereken güvenlik ve mimari geliştirmeler:

- **PTY Entegrasyonu:** Komut satırı araçları için standart `exec.Command` kullanımı yerine interaktif konsol işlemlerini ve ANSI renk çıktılarını destekleyen PTY (Pseudo-Terminal) yapısına geçilmesi.
- **Unix Domain Socket Daemon:** Ajanın arka planda bir servis (daemon) olarak çalışması ve istemci iletişiminin TCP yerine lokal Unix Domain Socket (`.sock`) üzerinden güvenli biçimde sağlanması.
- **Güvenlik Katmanı ve Komut İzin Grubu:** Sistem araçları çağrılmadan önce yetkisiz dosya erişimini ve zararlı komut çalıştırmayı engelleyen kullanıcı onaylı (interactive confirmation) izin katmanının eklenmesi.
