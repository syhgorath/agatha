# Faz 2 — PTY Daemon, Komut İzin Motoru ve Hedefli Edit Aracı

Sistem mimarisini tekil komut yürütme modelinden kalıcı ve güvenli bir işletim sistemi çalışma zamanına taşıma teknik kılavuzu.

## 1. Amaç ve Kapsam

Faz 2'nin temel hedefi, Faz 1 aşamasındaki basit ve durumsuz ReAct (Reasoning + Acting) döngüsünü gerçek bir işletim sistemi çalışma zamanına dönüştürmektir. Bu aşamada PTY tabanlı çalışma zamanı ve Claude Code benzeri yetenek katmanı entegre edilir.

- **Kalıcı PTY Oturumları:** Kısa ömürlü `exec.Command` çağrıları yerine, kabuk durumunu (çevre değişkenleri, çalışma dizini, arka plan süreçleri) koruyan kalıcı Pseudo-Terminal (PTY) oturumlarına geçiş.
- **Daemon Mimarisi:** Oturumların süreç yaşam döngüsünden bağımsız sürdürülebilmesi için Unix Domain Socket (`/tmp/agentd.sock`) tabanlı arka plan istemci/sunucu yapısı.
- **ANSI Çıkış Filtreleme:** Terminal çıktılarını model tarafından işlenebilir düz metne dönüştüren Regex tabanlı ANSI escape dizisi temizleyici.
- **Komut Risk Sınıflandırma Motoru:** Güvenlik gereksinimlerine göre komutları dynamic olarak değerlendiren `Allowlist`, `Ask` (kullanıcı onayı gerektiren `WAITING_APPROVAL`) ve `Denylist` katmanı.
- **Atomik** `edit_file` **Aracı:** Dosya içeriklerini tam üstüne yazma riski olmaksızın, yalnızca tekil `old_text` doğrulaması sağlayarak güvenle değiştiren hedefli düzenleme modülü.
## 2. Mimari Akış ve Yeni Bileşenler

Sistem mimarisi, istemci isteklerinin güvenli bir şekilde doğrulanmasını ve kalıcı PTY oturumlarında çalıştırılmasını garanti altına alan bileşenlerden oluşmaktadır.

### Bileşen Dağılımı ve Görevleri

| Bileşen Path | Sorumluluk | Kritik İşlevler |
| --- | --- | --- |
| `internal/pty/session.go` | PTY Oturum Yönetimi | `creack/pty` entegrasyonu, Sentinel tabanlı exit code tespiti, Zaman aşımı kontrolü, ANSI temizleme |
| `internal/daemon/server.go` | IPC Daemon Sunucusu | Unix Socket dinleme, JSON-RPC / Satır tabanlı protokol, Oturum yaşam döngüsü |
| `internal/security/policy.go` | İzin ve Güvenlik Motoru | Komut ayrıştırma, Risk analizi (`ReadOnly`, `Mutating`, `Blocked`) |
| `internal/tools/fs/edit.go` | Atomik Dosya Düzenleyici | `old_text` eşleşme kontrolü, Atomik dosya yazma |
| `internal/tools/shell/bash.go` | Kabuk Araç Entegrasyonu | Güvenlik motoru denetimi, PTY çağrısı, Çıktı kırpma (truncation) |

### Güvenlik ve Çalışma Zamanı Akışı

1. **Girdi Analizi:** `bash_exec` aracı üzerinden gelen komut metni `internal/security/policy.go` modülüne aktarılır.
2. **Sınıflandırma:**
  - **ReadOnly:** Doğrudan PTY oturumuna aktarılır.
  - **Mutating:** İstemciye `WAITING_APPROVAL` durumu döndürülür ve kullanıcı onayı beklenir.
  - **Blocked:** Komut engellenir ve ajana hata raporlanır.
3. **İcrada Sentinel Yöntemi:** Onaylanan komut PTY'ye gönderilir. Komutun sonuna özel bir ayrıştırıcı (`echo __EXIT_CODE__:$?`) eklenerek komutun bitişi ve çıkış kodu hassas şekilde tespit edilir.
4. **Temizlik:** PTY'den okunan ham çıktı ANSI filtreleme işleminden geçirilerek model bağlamına iletilir.
## 3. Tam Çalışan Go Kod İskeletleri

### 3.1 PTY Oturum Yönetimi (`internal/pty/session.go`)

```go
package pty

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/creack/pty"
)

var ansiRegexp = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

type Session struct {
	mu      sync.Mutex
	ptyFile *os.File
	cmd     *exec.Cmd
}

func NewSession(shell string) (*Session, error) {
	if shell == "" {
		shell = "/bin/bash"
	}
	cmd := exec.Command(shell)
	ptyFile, err := pty.Start(cmd)
	if err != nil {
		return nil, fmt.Errorf("PTY başlatılamadı: %w", err)
	}

	return &Session{
		ptyFile: ptyFile,
		cmd:     cmd,
	}, nil
}

func (s *Session) Execute(command string, timeout time.Duration) (string, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sentinel := fmt.Sprintf("COMMAND_DONE_%d", time.Now().UnixNano())
	fullCmd := fmt.Sprintf("%s; echo \"%s:$?\"\n", strings.TrimSpace(command), sentinel)

	if _, err := s.ptyFile.WriteString(fullCmd); err != nil {
		return "", -1, fmt.Errorf("komut PTY'ye yazılamadı: %w", err)
	}

	outputChan := make(chan string)
	errChan := make(chan error)

	go func() {
		var buf bytes.Buffer
		tempBuf := make([]byte, 1024)
		for {
			n, err := s.ptyFile.Read(tempBuf)
			if n > 0 {
				buf.Write(tempBuf[:n])
				outStr := buf.String()
				if strings.Contains(outStr, sentinel) {
					outputChan <- outStr
					return
				}
			}
			if err != nil {
				if err == io.EOF {
					outputChan <- buf.String()
					return
				}
				errChan <- err
				return
			}
		}
	}()

	select {
	case <-time.After(timeout):
		return "", -1, fmt.Errorf("komut çalıştırma zaman aşımına uğradı (%v)", timeout)
	case err := <-errChan:
		return "", -1, fmt.Errorf("PTY okuma hatası: %w", err)
	case rawOutput := <-outputChan:
		return parseSentinelOutput(rawOutput, sentinel)
	}
}

func parseSentinelOutput(rawOutput, sentinel string) (string, int, error) {
	clean := StripANSI(rawOutput)
	lines := strings.Split(clean, "\n")
	
	var finalLines []string
	exitCode := -1
	foundSentinel := false

	for _, line := range lines {
		if strings.Contains(line, sentinel) {
			parts := strings.Split(line, ":")
			if len(parts) >= 2 {
				codeStr := strings.TrimSpace(parts[1])
				if code, err := strconv.Atoi(codeStr); err == nil {
					exitCode = code
					foundSentinel = true
				}
			}
			continue
		}
		finalLines = append(finalLines, line)
	}

	if !foundSentinel {
		return strings.Join(finalLines, "\n"), -1, fmt.Errorf("sentinel bulunamadı")
	}

	return strings.Join(finalLines, "\n"), exitCode, nil
}

func StripANSI(input string) string {
	return ansiRegexp.ReplaceAllString(input, "")
}

func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.ptyFile.Close()
	if s.cmd.Process != nil {
		return s.cmd.Process.Kill()
	}
	return nil
}
```

### 3.2 İzin ve Güvenlik Motoru (internal/security/policy.go)

```go
package security

import (
	"strings"
)

type PolicyDecision int

const (
	PolicyAllowed PolicyDecision = iota
	PolicyRequiresApproval
	PolicyBlocked
)

type Engine struct {
	allowlist []string
	denylist  []string
}

func NewEngine() *Engine {
	return &Engine{
		allowlist: []string{"ls", "cat", "grep", "find", "pwd", "whoami", "echo", "git status", "git log"},
		denylist:  []string{"rm -rf /", "mkfs", "dd", "> /dev/sd", "shutdown", "reboot"},
	}
}

func (e *Engine) Evaluate(command string) PolicyDecision {
	trimmed := strings.TrimSpace(command)

	for _, blocked := range e.denylist {
		if strings.Contains(trimmed, blocked) {
			return PolicyBlocked
		}
	}

	for _, allowed := range e.allowlist {
		if trimmed == allowed || strings.HasPrefix(trimmed, allowed+" ") {
			return PolicyAllowed
		}
	}

	return PolicyRequiresApproval
}
```

### 3.3 Atomik Edit Aracı (`internal/tools/fs/edit.go`)

```go
package tools

import (
	"fmt"
	"os"
	"strings"
)

type EditRequest struct {
	FilePath string `json:"file_path"`
	OldText  string `json:"old_text"`
	NewText  string `json:"new_text"`
}

func EditFile(req EditRequest) error {
	contentBytes, err := os.ReadFile(req.FilePath)
	if err != nil {
		return fmt.Errorf("dosya okunamadı: %w", err)
	}

	content := string(contentBytes)
	count := strings.Count(content, req.OldText)

	if count == 0 {
		return fmt.Errorf("target text ('old_text') dosyada bulunamadı")
	}
	if count > 1 {
		return fmt.Errorf("target text ('old_text') dosyada birden fazla kez bulundu (%d kez), düzenleme belirsiz", count)
	}

	newContent := strings.Replace(content, req.OldText, req.NewText, 1)

	stat, err := os.Stat(req.FilePath)
	if err != nil {
		return fmt.Errorf("dosya bilgisi alınamadı: %w", err)
	}

	tmpFile := req.FilePath + ".tmp"
	if err := os.WriteFile(tmpFile, []byte(newContent), stat.Mode()); err != nil {
		return fmt.Errorf("geçici dosyaya yazılamadı: %w", err)
	}

	if err := os.Rename(tmpFile, req.FilePath); err != nil {
		_ = os.Remove(tmpFile)
		return fmt.Errorf("atomik değiştirme başarısız: %w", err)
	}

	return nil
}
```

### 3.4 Unix Domain Socket Daemon (internal/daemon/server.go)

```go
package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"agatha/internal/pty"
)

type Request struct {
	Command string `json:"command"`
}

type Response struct {
	Output   string `json:"output"`
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"`
}

type Server struct {
	socketPath string
	listener   net.Listener
	session    *pty.Session
	mu         sync.Mutex
}

func NewServer(socketPath string) (*Server, error) {
	session, err := pty.NewSession("")
	if err != nil {
		return nil, err
	}

	_ = os.Remove(socketPath)
	l, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("socket dinlenemedi: %w", err)
	}

	return &Server{
		socketPath: socketPath,
		listener:   l,
		session:    session,
	}, nil
}

func (s *Server) Start() error {
	defer s.listener.Close()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return err
		}
		go s.handleConn(conn)
	}
}

func (s *Server) handleConn(conn net.Conn) {
	defer conn.Close()
	scanner := bufio.NewScanner(conn)
	if scanner.Scan() {
		var req Request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			sendErr(conn, "Geçersiz istek formatı")
			return
		}

		out, code, err := s.session.Execute(req.Command, 30*time.Second)
		resp := Response{Output: out, ExitCode: code}
		if err != nil {
			resp.Error = err.Error()
		}

		respBytes, _ := json.Marshal(resp)
		_, _ = conn.Write(append(respBytes, '\n'))
	}
}

func sendErr(conn net.Conn, msg string) {
	respBytes, _ := json.Marshal(Response{Error: msg, ExitCode: -1})
	_, _ = conn.Write(append(respBytes, '\n'))
}
```

## 4. Faz 3'e Geçiş Kontrol Listesi

Faz 3 entegrasyonuna başlanmadan önce tamamlanması gereken teknik kriterler ve doğrulama adımları aşağıda sıralanmıştır:

- **Uzun Terminal Log Truncation:** PTY çıktısı belirlenen eşik değeri (örn. 10KB veya 2000 satır) aştığında, çıktının orta kısmının kırpılarak `/tmp/agent_output_<id>.log` geçici dosyasına aktarılması altyapısı.
- **Otomatik Bağlam Sıkıştırma (Context Compaction):** Kullanılan LLM bağlam penceresi (Context Window) %75 doluluğa ulaştığında, geçmiş oturum adımlarının otomatik olarak özetlenip bağlamın daraltılması mekanizması.
- **MCP (Model Context Protocol) İstemci Entegrasyonu:** Harici araçların ve veritabanı sürücülerinin sisteme standart MCP protokolü üzerinden dinamik olarak eklenebilmesi için istemci katmanının hazırlanması.
