# Faz 2 — PTY Daemon, Komut İzin Motoru ve Hedefli Edit Aracı

Sistem mimarisini tekil komut yürütme modelinden kalıcı ve güvenli bir işletim sistemi çalışma zamanına taşıma teknik kılavuzu.

## 1. Amaç ve Kapsam

Faz 2'nin temel hedefi, Faz 1 aşamasındaki basit ve durumsuz ReAct (Reasoning + Acting) döngüsünü gerçek bir işletim sistemi çalışma zamanına dönüştürmektir. Bu aşamada PTY tabanlı çalışma zamanı ve Claude Code benzeri yetenek katmanı entegre edilir.

- **Kalıcı PTY Oturumları:** Kısa ömürlü `exec.Command` çağrıları yerine, kabuk durumunu (çevre değişkenleri, çalışma dizini, arka plan süreçleri) koruyan kalıcı Pseudo-Terminal (PTY) oturumlarına geçiş.
- **Daemon Mimarisi:** Oturumların süreç yaşam döngüsünden bağımsız sürdürülebilmesi için Unix Domain Socket (`/tmp/agentd.sock`) tabanlı arka plan istemci/sunucu yapısı.
- **ANSI Çıkış Filtreleme:** Terminal çıktılarını model tarafından işlenebilir düz metne dönüştüren Regex tabanlı ANSI escape dizisi temizleyici.
- **Komut Risk Sınıflandırma Motoru:** Güvenlik gereksinimlerine göre komutları dynamic olarak değerlendiren `Allowlist`, `Ask` (kullanıcı onayı gerektiren `WAITING_APPROVAL`) ve `Denylist` katmanı.
- **SQLite Kalıcılık Katmanı (`internal/store`):** `modernc.org/sqlite` ile WAL modunda oturum, `tool_calls`, onay ve audit tabloları ve gömülü migration'lar (bkz. [Veri Şeması](../architecture/03-data-schema-concurrency-events.md)). `edit_file` için 2 fazlı tutarlılık kuralı ve audit kaydı bu katmana dayandığı için Faz 2'de kurulur.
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
| `internal/store/sqlite.go` | SQLite WAL Kalıcılık | Migration, `tool_calls` / onay / audit kayıtları, 2 fazlı tutarlılık |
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

> **Uygulama notu (Faz 2a):** İzin motoru ([`internal/security`](../../internal/security)), redaksiyon ([`internal/redact`](../../internal/redact)), JSONL audit ([`internal/audit`](../../internal/audit)), `edit_file` ([`internal/tools/fs/edit.go`](../../internal/tools/fs/edit.go)) ve motordaki onay akışı depoda uygulanmıştır; güncel kaynak oradadır. İskeletten farklar: `edit_file` önce `Assess` ile diske dokunmadan doğrulanır (geçersiz düzenleme kullanıcıya hiç sorulmaz) ve geçici dosya `os.CreateTemp` ile aynı dizinde açılır; araçlar kendi risk sınıflarını `Assess` ile bildirir, bildirmeyenler onay ister. PTY oturumu ve `bash_exec` (3.1) Faz 2b'de [`internal/pty`](../../internal/pty) ve [`internal/tools/shell`](../../internal/tools/shell) olarak uygulandı; iskeletten farkları: komutun stdin'i `/dev/null`'a bağlıdır (girdi okuyan komut işaret satırını yutamasın diye), çalışma dizini her komutta workspace'e sıfırlanır, `exit` kabuğu sonlandırırsa çıkış kodu süreçten alınıp kabuk yeniden başlatılır ve sağlayıcı anahtarı gibi sırlar kabuğun ortamına aktarılmaz. Daemon (3.4) Faz 2c-2'de [`internal/daemon`](../../internal/daemon) olarak uygulandı; iskeletten bilinçli farkları: soketten gelen ham komut **çalıştırılmaz** (iskeletteki `session.Execute(req.Command)` izin motorunu, onayı ve audit'i atlıyordu), her istek motor üzerinden bir ajan oturumu başlatır; soket `/tmp` yerine `~/.agentd/agentd.sock` yolunda 0600 izinle açılır; istemci koparsa oturum sürer ve `agentd attach` ile yeniden bağlanılır.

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

Motor üç kurala dayanır:

1. **Denylist** düzenli ifadelerle (`configs/policy.default.yaml` → `security.denylist_patterns`) tüm komut metnine uygulanır. Kelime sınırı (`\b`) kullanıldığı için `git add` gibi masum komutlar `dd` kalıbına takılmaz.
2. **Kabuk metakarakteri** (`; & | > < $ \` ( ) \ ' "`, satır sonu) içeren hiçbir komut otomatik izin almaz. Zincirleme (`cat a; rm -rf ~`), yönlendirme (`echo x > main.go`) ve alt kabuk bu sayede allowlist önekiyle kaçırılamaz. Bu iskelet tırnak ve alt kabuk ayrıştırması yapmaz, belirsiz durumda **güvenli tarafa (onaya)** düşer. Tam AST analizi (`mvdan.cc/sh/v3/syntax`) eklendiğinde otomatik izin kapsamı genişletilebilir.
3. **Allowlist** ham metin öneki yerine **argv token öneki** ile eşleşir (`/bin/ls` → `ls`). Allowlist'teki bir komut, yan etkili bir bayrakla (`find -delete`, `git branch -D`, `tail -f` gibi) çağrılırsa onaya düşer (`security.allowlist_unsafe_flags`).

```go
package security

import (
	"path/filepath"
	"regexp"
	"strings"
)

type PolicyDecision int

const (
	PolicyAllowed          PolicyDecision = iota // Read-Only: onaysız çalışır
	PolicyRequiresApproval                       // Mutating veya bilinmeyen: WAITING_APPROVAL
	PolicyBlocked                                // Denylist: otomatik reddedilir
)

// shellMetaChars içeren bir komut asla otomatik izin almaz.
const shellMetaChars = ";&|<>$`()\\'\"\n"

type Engine struct {
	allowlist   [][]string          // argv önekleri, örn. {"git", "status"}
	unsafeFlags map[string][]string // allowlist komutunu Mutating'e çeviren bayraklar
	denylist    []*regexp.Regexp
}

func NewEngine() *Engine {
	return &Engine{
		allowlist: splitAll([]string{
			"ls", "cat", "head", "tail", "find", "grep", "rg", "wc", "file", "stat",
			"pwd", "whoami", "uname", "df", "free", "ps",
			"git status", "git log", "git diff", "git branch", "git show",
		}),
		unsafeFlags: map[string][]string{
			"find":       {"-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls"},
			"git branch": {"-d", "-D", "-m", "-M", "-c", "-C", "-f", "-u", "--delete", "--move", "--copy", "--force", "--set-upstream-to", "--unset-upstream", "--edit-description"},
			"git diff":   {"--output", "--ext-diff"},
			"git log":    {"--output"},
			"git show":   {"--output"},
			"tail":       {"-f", "-F", "--follow"},
		},
		denylist: compileAll([]string{
			`\brm\s+(-[a-zA-Z]*\s+)*(/|~|\*)(\s|$)`, // rm -rf /, rm -r -f ~, rm -fr *
			`--no-preserve-root`,
			`\bmkfs(\.\w+)?\b`,
			`\bdd\s+if=`,
			`\b(sudo|su|doas)\b`,
			`\bchown\s+root\b`,
			`>\s*/dev/sd`,
			`\b(shutdown|reboot|halt|poweroff)\b`,
		}),
	}
}

func (e *Engine) Evaluate(command string) PolicyDecision {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return PolicyBlocked
	}

	for _, re := range e.denylist {
		if re.MatchString(cmd) {
			return PolicyBlocked
		}
	}

	if strings.ContainsAny(cmd, shellMetaChars) {
		return PolicyRequiresApproval
	}

	argv := strings.Fields(cmd)
	argv[0] = filepath.Base(argv[0])

	for _, prefix := range e.allowlist {
		if !hasPrefix(argv, prefix) {
			continue
		}
		if e.hasUnsafeFlag(strings.Join(prefix, " "), argv[len(prefix):]) {
			return PolicyRequiresApproval
		}
		return PolicyAllowed
	}

	return PolicyRequiresApproval
}

func (e *Engine) hasUnsafeFlag(cmd string, args []string) bool {
	for _, arg := range args {
		for _, flag := range e.unsafeFlags[cmd] {
			if arg == flag || strings.HasPrefix(arg, flag+"=") {
				return true
			}
			// Birleşik kısa bayraklar: "-vD" içindeki "-D", "-fn" içindeki "-f".
			if len(flag) == 2 && strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") &&
				strings.ContainsRune(arg[1:], rune(flag[1])) {
				return true
			}
		}
	}
	return false
}

func hasPrefix(argv, prefix []string) bool {
	if len(argv) < len(prefix) {
		return false
	}
	for i := range prefix {
		if argv[i] != prefix[i] {
			return false
		}
	}
	return true
}

func splitAll(cmds []string) [][]string {
	out := make([][]string, len(cmds))
	for i, c := range cmds {
		out[i] = strings.Fields(c)
	}
	return out
}

func compileAll(patterns []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(patterns))
	for i, p := range patterns {
		out[i] = regexp.MustCompile(p)
	}
	return out
}
```

Tablo tabanlı birim testi (`internal/security/policy_test.go`) en azından şu regresyonları kilitlemelidir:

```go
func TestEvaluate(t *testing.T) {
	e := NewEngine()
	cases := []struct {
		cmd  string
		want PolicyDecision
	}{
		{"ls -la", PolicyAllowed},
		{"/bin/ls", PolicyAllowed},
		{"git status", PolicyAllowed},
		{"git add main.go", PolicyRequiresApproval}, // "dd" alt dizgisi engellememeli
		{"cat a.txt; rm -rf ~", PolicyBlocked},
		{"cat a.txt; rm b.txt", PolicyRequiresApproval}, // zincirleme allowlist'i atlatamaz
		{"echo x > main.go", PolicyRequiresApproval},
		{"find . -name '*.go'", PolicyRequiresApproval}, // tırnak: güvenli taraf
		{"find . -delete", PolicyRequiresApproval},
		{"git branch -vD old", PolicyRequiresApproval},
		{"tail -fn 20 app.log", PolicyRequiresApproval},
		{"/bin/dd if=/dev/zero of=x", PolicyBlocked},
		{"rm -r -f /", PolicyBlocked},
		{"rm -rf /tmp/build", PolicyRequiresApproval},
		{"sudo ls", PolicyBlocked},
		{"go test ./...", PolicyRequiresApproval},
	}
	for _, c := range cases {
		if got := e.Evaluate(c.cmd); got != c.want {
			t.Errorf("Evaluate(%q) = %v, want %v", c.cmd, got, c.want)
		}
	}
}
```

### 3.3 Atomik Edit Aracı (`internal/tools/fs/edit.go`)

Alan adları [Araç Sözleşmeleri §2](../architecture/02-security-and-tool-contracts.md) ile aynıdır (`path`, `old_text`, `new_text`). Yol, Faz 1'deki `ResolveInRoot` ile workspace root'a hapsedilir. Checkpoint alma ve SQLite `tool_calls` kaydı (2 fazlı tutarlılık kuralı) bu fonksiyonu çağıran araç katmanında yapılır.

```go
package fs

import (
	"fmt"
	"os"
	"strings"
)

type EditRequest struct {
	Path    string `json:"path"`
	OldText string `json:"old_text"`
	NewText string `json:"new_text"`
}

func EditFile(workspaceRoot string, req EditRequest) error {
	path, err := ResolveInRoot(workspaceRoot, req.Path)
	if err != nil {
		return err
	}

	contentBytes, err := os.ReadFile(path)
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

	stat, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("dosya bilgisi alınamadı: %w", err)
	}

	tmpFile := path + ".tmp"
	if err := os.WriteFile(tmpFile, []byte(newContent), stat.Mode()); err != nil {
		return fmt.Errorf("geçici dosyaya yazılamadı: %w", err)
	}

	if err := os.Rename(tmpFile, path); err != nil {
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

	"github.com/syhgorath/agatha/internal/pty"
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

- **Uzun Terminal Log Truncation:** PTY çıktısı 200 satırı veya 8KB'ı aştığında tam çıktının `/tmp/agent-logs/<session_id>/<call_id>.log` dosyasına yazılması ve modele yalnızca ilk 30 ile son 30 satırın verilmesi altyapısı (bkz. `memory.truncator` yapılandırması).
- **Otomatik Bağlam Sıkıştırma (Context Compaction):** Kullanılan LLM bağlam penceresi (Context Window) %75 doluluğa ulaştığında, geçmiş oturum adımlarının otomatik olarak özetlenip bağlamın daraltılması mekanizması.
- **MCP (Model Context Protocol) İstemci Entegrasyonu:** Harici araçların ve veritabanı sürücülerinin sisteme standart MCP protokolü üzerinden dinamik olarak eklenebilmesi için istemci katmanının hazırlanması.
