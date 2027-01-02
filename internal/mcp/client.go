package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/syhgorath/agatha/internal/userconf"
)

// Protokol sürümleri. İstemci önce güncel sürümü (server/discover) dener;
// sunucu tanımazsa eski initialize el sıkışmasına döner.
const (
	ModernVersion = "2026-07-28"
	LegacyVersion = "2025-11-25"
)

// legacyVersions, eski el sıkışmada sunucunun önerebileceği ve istemcinin
// kabul ettiği sürümlerdir. Kullanılan istekler (tools/list, tools/call)
// bu sürümlerde aynıdır.
var legacyVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// ClientName, sunucuya bildirilen istemci adıdır.
const ClientName = "agentd"

// probeTimeout, server/discover'a yanıt beklenen süredir; dolarsa eski el
// sıkışma da gönderilir (ilk yanıt veren kazanır).
var probeTimeout = 5 * time.Second

// stopGrace, kapatmada stdin kapandıktan ve SIGTERM'den sonra beklenen süredir.
var stopGrace = 2 * time.Second

// maxStderrLines, başlatma hatasında gösterilen son stderr satırlarıdır.
const maxStderrLines = 20

// Client, başlatılmış tek bir MCP sunucu sürecine bağlantıdır.
type Client struct {
	server        string
	conn          *conn
	modern        bool   // 2026-07-28: her istekte _meta, el sıkışma yok
	version       string // anlaşılan protokol sürümü
	clientVersion string

	cmd      *exec.Cmd
	stdin    io.WriteCloser
	waitDone chan struct{}

	stderrMu   sync.Mutex
	stderrDone chan struct{}
	stderr     []string

	closeOnce sync.Once
}

// StartOptions, sunucunun başlatılma ayarlarıdır.
type StartOptions struct {
	Dir           string // sunucunun çalışma dizini (workspace kökü)
	Timeout       time.Duration
	ClientVersion string
	Logger        *slog.Logger
	// Redact, sunucunun stderr satırlarını loglanmadan önce temizler.
	Redact func(string) string
	// Getenv, agentd'nin ortamıdır; nil: os.LookupEnv.
	Getenv func(string) (string, bool)
}

// Start, sunucu sürecini başlatır ve protokol el sıkışmasını yapar.
func Start(ctx context.Context, s ServerConfig, o StartOptions) (*Client, error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Redact == nil {
		o.Redact = func(s string) string { return s }
	}
	if o.Getenv == nil {
		o.Getenv = os.LookupEnv
	}
	if o.ClientVersion == "" {
		o.ClientVersion = "dev"
	}
	env, missing := userconf.Environ(s.Env, o.Getenv)
	if len(missing) > 0 {
		o.Logger.Warn("MCP sunucusu için ortam değişkeni tanımlı değil", "server", s.Name, "env", strings.Join(missing, ","))
	}

	cmd := exec.Command(s.Command, s.Args...)
	cmd.Dir = o.Dir
	cmd.Env = env
	// Kendi süreç grubunda: npx gibi sarmalayıcıların alt süreçleri de kapatılabilsin.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// stdout/stderr için kendi borularımız: cmd.Wait bunları kapatmaz, süreç
	// çıkmadan hemen önce yazdığı son yanıt da okunur.
	stdout, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stderr, stderrW, err := os.Pipe()
	if err != nil {
		stdout.Close()
		stdoutW.Close()
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = stdoutW, stderrW
	err = cmd.Start()
	stdoutW.Close()
	stderrW.Close()
	if err != nil {
		stdin.Close()
		stdout.Close()
		stderr.Close()
		return nil, fmt.Errorf("MCP server %q could not start: %w", s.Name, err)
	}
	c := &Client{server: s.Name, cmd: cmd, stdin: stdin, waitDone: make(chan struct{}), stderrDone: make(chan struct{}),
		clientVersion: o.ClientVersion}
	c.conn = newConn(s.Name, stdout, stdin, o.Logger)
	go c.readStderr(stderr, o.Logger, o.Redact)
	go func() {
		_ = cmd.Wait()
		close(c.waitDone)
		// Sarmalayıcı çıktı ama torunları stdout'u açık tutuyorsa okuyucu EOF
		// görmez; bağlantıyı süreç çıkınca kapat.
		select {
		case <-c.conn.done: // okuyucu kalan çıktıyı tüketip EOF gördü
		case <-time.After(500 * time.Millisecond):
		}
		c.conn.fail(ErrServerExited)
		stdout.Close()
		select {
		case <-c.stderrDone:
		case <-time.After(500 * time.Millisecond):
		}
		stderr.Close()
	}()

	hctx, cancel := context.WithTimeout(ctx, s.Timeout(o.Timeout))
	defer cancel()
	if err := c.handshake(hctx); err != nil {
		c.Close()
		select { // hata mesajına sunucunun son stderr satırları girsin
		case <-c.stderrDone:
		case <-time.After(500 * time.Millisecond):
		}
		if tail := c.stderrTail(); tail != "" {
			err = fmt.Errorf("%w\nserver stderr:\n%s", err, o.Redact(tail))
		}
		return nil, fmt.Errorf("MCP server %q: %w", s.Name, err)
	}
	o.Logger.Debug("MCP sunucusu bağlandı", "server", s.Name, "protocol", c.version)
	return c, nil
}

func (c *Client) readStderr(r io.Reader, logger *slog.Logger, redact func(string) string) {
	defer close(c.stderrDone)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 4096), 64*1024)
	for sc.Scan() {
		line := redact(sc.Text())
		if len(line) > 500 {
			line = line[:500] + "…"
		}
		c.stderrMu.Lock()
		c.stderr = append(c.stderr, line)
		if len(c.stderr) > maxStderrLines {
			c.stderr = c.stderr[len(c.stderr)-maxStderrLines:]
		}
		c.stderrMu.Unlock()
		logger.Debug("MCP sunucusu stderr", "server", c.server, "line", line)
	}
}

func (c *Client) stderrTail() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	return strings.Join(c.stderr, "\n")
}

// Version, anlaşılan protokol sürümüdür.
func (c *Client) Version() string { return c.version }

// Alive, sunucu sürecinin ve bağlantının açık olduğunu söyler.
func (c *Client) Alive() bool { return c.conn.alive() }

func (c *Client) clientInfo() map[string]any {
	return map[string]any{"name": ClientName, "version": c.clientVersion}
}

// meta, 2026-07-28'de her isteğe eklenen _meta alanıdır.
func (c *Client) meta() map[string]any {
	return map[string]any{
		"io.modelcontextprotocol/protocolVersion":    ModernVersion,
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		"io.modelcontextprotocol/clientInfo":         c.clientInfo(),
	}
}

// params, isteğin parametrelerini sürüme göre kurar.
func (c *Client) params(p map[string]any) map[string]any {
	if p == nil {
		p = map[string]any{}
	}
	if c.modern {
		p["_meta"] = c.meta()
	}
	return p
}

// handshake: önce server/discover gönderilir (2026-07-28).
//   - DiscoverResult gelirse ve ModernVersion destekleniyorsa sunucu günceldir.
//   - Tanınan güncel bir hata (-32022) gelirse sunucu günceldir ama sürüm
//     uyuşmaz: eski el sıkışmaya dönülmez, hata verilir.
//   - Başka bir hata gelirse sunucu eskidir: initialize ile devam edilir.
//   - probeTimeout içinde yanıt yoksa initialize de gönderilir ve hangisi
//     önce başarılı yanıt verirse o kullanılır (yavaş açılan sunucular için).
func (c *Client) handshake(ctx context.Context) error {
	discID, discCh, err := c.conn.start("server/discover", map[string]any{"_meta": c.meta()})
	if err != nil {
		return err
	}
	probe := time.NewTimer(probeTimeout)
	defer probe.Stop()

	var initCh chan rpcReply
	startLegacy := func() error {
		if initCh != nil {
			return nil
		}
		_, ch, err := c.conn.start("initialize", map[string]any{
			"protocolVersion": LegacyVersion,
			"capabilities":    map[string]any{},
			"clientInfo":      c.clientInfo(),
		})
		initCh = ch
		return err
	}

	for {
		select {
		case r := <-discCh:
			discCh = nil
			if r.err == nil {
				return c.acceptDiscover(r.result)
			}
			var rpcErr *RPCError
			if errors.As(r.err, &rpcErr) && rpcErr.Code == codeUnsupportedProtocolVersion {
				return fmt.Errorf("server does not support protocol %s: %s", ModernVersion, string(rpcErr.Data))
			}
			if errors.Is(r.err, ErrServerExited) {
				return r.err
			}
			if err := startLegacy(); err != nil {
				return err
			}
		case r := <-initCh:
			initCh = nil
			if r.err != nil {
				if discCh != nil {
					continue // güncel sunucu discover'ı hâlâ yanıtlayabilir
				}
				return fmt.Errorf("initialize: %w", r.err)
			}
			if discCh != nil {
				c.conn.forget(discID)
			}
			return c.acceptInitialize(r.result)
		case <-probe.C:
			if err := startLegacy(); err != nil {
				return err
			}
		case <-ctx.Done():
			return fmt.Errorf("handshake timed out: %w", ctx.Err())
		}
		if discCh == nil && initCh == nil {
			return errors.New("handshake failed")
		}
	}
}

func (c *Client) acceptDiscover(raw json.RawMessage) error {
	var res struct {
		SupportedVersions []string `json:"supportedVersions"`
		Capabilities      struct {
			Tools json.RawMessage `json:"tools"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return fmt.Errorf("server/discover result: %w", err)
	}
	if !slices.Contains(res.SupportedVersions, ModernVersion) {
		return fmt.Errorf("server supports protocol versions %v; agentd supports %s and legacy %s",
			res.SupportedVersions, ModernVersion, LegacyVersion)
	}
	if len(res.Capabilities.Tools) == 0 {
		return errors.New("server does not offer tools")
	}
	c.modern, c.version = true, ModernVersion
	return nil
}

func (c *Client) acceptInitialize(raw json.RawMessage) error {
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools json.RawMessage `json:"tools"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return fmt.Errorf("initialize result: %w", err)
	}
	if !slices.Contains(legacyVersions, res.ProtocolVersion) {
		return fmt.Errorf("server chose unsupported protocol version %q", res.ProtocolVersion)
	}
	if len(res.Capabilities.Tools) == 0 {
		return errors.New("server does not offer tools")
	}
	c.version = res.ProtocolVersion
	return c.conn.notify("notifications/initialized", nil)
}

// ToolInfo, sunucunun bildirdiği bir araçtır. Açıklama ve şema sunucudan
// gelir ve güvenilmezdir.
type ToolInfo struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
}

// maxListPages, tools/list sayfalamasında izlenen en fazla sayfadır.
const maxListPages = 20

// ListTools, sunucunun tüm araçlarını (sayfalamayı izleyerek) döner.
func (c *Client) ListTools(ctx context.Context) ([]ToolInfo, error) {
	var all []ToolInfo
	cursor := ""
	for page := 0; page < maxListPages; page++ {
		p := map[string]any{}
		if cursor != "" {
			p["cursor"] = cursor
		}
		raw, err := c.conn.call(ctx, "tools/list", c.params(p))
		if err != nil {
			return nil, fmt.Errorf("tools/list: %w", err)
		}
		var res struct {
			ResultType string     `json:"resultType"`
			Tools      []ToolInfo `json:"tools"`
			NextCursor string     `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, fmt.Errorf("tools/list result: %w", err)
		}
		if res.ResultType != "" && res.ResultType != "complete" {
			return nil, fmt.Errorf("tools/list: unexpected resultType %q", res.ResultType)
		}
		all = append(all, res.Tools...)
		if res.NextCursor == "" {
			return all, nil
		}
		cursor = res.NextCursor
	}
	return all, fmt.Errorf("tools/list: more than %d pages", maxListPages)
}

// CallResult, tools/call sonucudur.
type CallResult struct {
	Content           []Content       `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError"`
}

// Content, sonuçtaki tek bir içerik parçasıdır.
type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"`
	URI      string `json:"uri,omitempty"`
	Name     string `json:"name,omitempty"`
	Resource *struct {
		URI      string `json:"uri"`
		MimeType string `json:"mimeType,omitempty"`
		Text     string `json:"text,omitempty"`
		Blob     string `json:"blob,omitempty"`
	} `json:"resource,omitempty"`
}

// maxInputRetries, "input_required" sonucunda requestState ile yeniden
// denemenin en fazla sayısıdır.
const maxInputRetries = 3

// ErrInputRequired, sunucu istemcinin desteklemediği bir girdi (elicitation,
// sampling) istediğinde döner.
var ErrInputRequired = errors.New("MCP server requested input the client does not support")

// CallTool, bir aracı çağırır. args nil ise boş nesne gönderilir.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (*CallResult, error) {
	if args == nil {
		args = map[string]any{}
	}
	var state json.RawMessage
	for attempt := 0; ; attempt++ {
		p := map[string]any{"name": name, "arguments": args}
		if state != nil {
			p["requestState"] = state
		}
		raw, err := c.conn.call(ctx, "tools/call", c.params(p))
		if err != nil {
			return nil, err
		}
		var res struct {
			CallResult
			ResultType    string          `json:"resultType"`
			InputRequests json.RawMessage `json:"inputRequests"`
			RequestState  json.RawMessage `json:"requestState"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, fmt.Errorf("tools/call result: %w", err)
		}
		switch res.ResultType {
		case "", "complete":
			return &res.CallResult, nil
		case "input_required":
			// İstemci yetenek bildirmediği için sunucu girdi istememeli; yalnızca
			// requestState ile yeniden deneme yapılabilir.
			if len(res.InputRequests) > 0 && string(res.InputRequests) != "null" || len(res.RequestState) == 0 {
				return nil, ErrInputRequired
			}
			if attempt+1 >= maxInputRetries {
				return nil, fmt.Errorf("tools/call: still input_required after %d attempts", maxInputRetries)
			}
			state = res.RequestState
		default:
			return nil, fmt.Errorf("tools/call: invalid resultType %q", res.ResultType)
		}
	}
}

// Close, sunucuyu spesifikasyondaki sırayla kapatır: stdin kapatılır, süreç
// beklenir; kapanmazsa süreç grubuna SIGTERM, sonra SIGKILL gönderilir.
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		_ = c.stdin.Close()
		if c.waitFor(stopGrace) {
			return
		}
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGTERM)
		if c.waitFor(stopGrace) {
			return
		}
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
		c.waitFor(stopGrace)
	})
}

func (c *Client) waitFor(d time.Duration) bool {
	select {
	case <-c.waitDone:
		return true
	case <-time.After(d):
		return false
	}
}
