package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/redact"
	"github.com/syhgorath/agatha/internal/security"
)

// Sınırlar: sunucudan gelen tanımlar güvenilmezdir ve her istekte modele
// gider; aşırı büyük ya da çok sayıda araç bağlamı doldurmasın.
const (
	maxToolsPerServer  = 64
	maxDescriptionRune = 1024
	maxSchemaBytes     = 16 * 1024
	maxFuncNameLen     = 64 // OpenAI uyumlu API'lerin fonksiyon adı sınırı
	maxSummaryArgs     = 120
	maxDetailBytes     = 4096
)

// BreakerThreshold ve BreakerCooldown, sunucu başına devre kesici ayarlarıdır
// (docs/specs/configuration-schema.md: mcp.circuit_breaker_failures).
const (
	BreakerThreshold = 3
	BreakerCooldown  = 60 * time.Second
)

// FuncPrefix, MCP araçlarının model tarafındaki ad önekidir.
const FuncPrefix = "mcp__"

// PermissionKey, bir MCP aracının izin anahtarıdır: mcp:<sunucu>:<araç>.
func PermissionKey(server, tool string) string { return "mcp:" + server + ":" + tool }

var unsafeNameChars = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// FuncName, aracın modele verilen fonksiyon adıdır. Fonksiyon adlarında ':'
// kullanılamadığı için izin anahtarı yerine `mcp__<sunucu>__<araç>` kullanılır.
func FuncName(server, tool string) string {
	return FuncPrefix + server + "__" + unsafeNameChars.ReplaceAllString(tool, "_")
}

// OpenOptions, sunucuların açılma ayarlarıdır.
type OpenOptions struct {
	Dir            string
	DefaultTimeout time.Duration
	ClientVersion  string
	Logger         *slog.Logger
	Redactor       *redact.Redactor
	// ReadOnly: yalnızca allow listesindeki araçlar kaydedilir (onay
	// gerektiren araçlar salt okunur oturumda kullanılamaz).
	ReadOnly bool
	Getenv   func(string) (string, bool)
}

// Set, bir oturum için açılmış sunucular ve araçlarıdır.
type Set struct {
	Servers []*Server
	Tools   []*Tool
}

// Close, tüm sunucuları kapatır.
func (s *Set) Close() {
	var wg sync.WaitGroup
	for _, srv := range s.Servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv.Close()
		}()
	}
	wg.Wait()
}

// Open, sunucuları eşzamanlı başlatır ve araçlarını toplar. Açılamayan bir
// sunucu oturumu durdurmaz: hatası döner, diğerleri kullanılır.
func Open(ctx context.Context, servers []ServerConfig, o OpenOptions) (*Set, []error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Redactor == nil {
		o.Redactor = redact.New()
	}
	type result struct {
		srv   *Server
		tools []*Tool
		err   error
	}
	results := make([]result, len(servers))
	var wg sync.WaitGroup
	for i, cfg := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv, tools, err := openServer(ctx, cfg, o)
			results[i] = result{srv, tools, err}
		}()
	}
	wg.Wait()

	set := &Set{}
	var errs []error
	for _, r := range results {
		if r.err != nil {
			errs = append(errs, r.err)
			continue
		}
		set.Servers = append(set.Servers, r.srv)
		set.Tools = append(set.Tools, r.tools...)
	}
	return set, errs
}

func openServer(ctx context.Context, cfg ServerConfig, o OpenOptions) (*Server, []*Tool, error) {
	srv := &Server{cfg: cfg, breaker: llm.NewBreaker(BreakerThreshold, BreakerCooldown),
		timeout: cfg.Timeout(o.DefaultTimeout), logger: o.Logger,
		start: StartOptions{Dir: o.Dir, Timeout: o.DefaultTimeout, ClientVersion: o.ClientVersion, Logger: o.Logger,
			Redact: func(s string) string { out, _ := o.Redactor.Redact(s); return out }, Getenv: o.Getenv}}
	client, err := Start(ctx, cfg, srv.start)
	if err != nil {
		return nil, nil, err
	}
	srv.client = client
	lctx, cancel := context.WithTimeout(ctx, srv.timeout)
	defer cancel()
	infos, err := client.ListTools(lctx)
	if err != nil {
		client.Close()
		return nil, nil, fmt.Errorf("MCP server %q: %w", cfg.Name, err)
	}
	tools := buildTools(srv, infos, o)
	return srv, tools, nil
}

func buildTools(srv *Server, infos []ToolInfo, o OpenOptions) []*Tool {
	cfg := srv.cfg
	known := map[string]bool{}
	seen := map[string]string{}
	var tools []*Tool
	for _, info := range infos {
		known[info.Name] = true
		if info.Name == "" {
			continue
		}
		if len(cfg.Tools) > 0 && !slices.Contains(cfg.Tools, info.Name) {
			continue
		}
		if slices.Contains(cfg.Deny, info.Name) {
			continue
		}
		allowed := slices.Contains(cfg.Allow, "*") || slices.Contains(cfg.Allow, info.Name)
		if o.ReadOnly && !allowed {
			continue
		}
		fn := FuncName(cfg.Name, info.Name)
		if len(fn) > maxFuncNameLen {
			o.Logger.Warn("MCP aracının adı çok uzun; atlandı", "server", cfg.Name, "tool", info.Name)
			continue
		}
		if prev, dup := seen[fn]; dup {
			o.Logger.Warn("MCP araç adı çakışıyor; atlandı", "server", cfg.Name, "tool", info.Name, "other", prev)
			continue
		}
		schema, err := toolSchema(info.InputSchema)
		if err != nil {
			o.Logger.Warn("MCP aracının şeması kullanılamıyor; atlandı", "server", cfg.Name, "tool", info.Name, "err", err)
			continue
		}
		if len(tools) == maxToolsPerServer {
			o.Logger.Warn("MCP sunucusunun araç sayısı sınırı aşıldı; kalanlar atlandı", "server", cfg.Name, "limit", maxToolsPerServer)
			break
		}
		seen[fn] = info.Name
		tools = append(tools, &Tool{srv: srv, name: info.Name, fn: fn, allowed: allowed, redactor: o.Redactor,
			def: llm.ToolDef{Type: "function", Function: llm.FunctionDef{
				Name: fn, Description: description(cfg.Name, info, o.Redactor), Parameters: schema}}})
	}
	for _, list := range [][]string{cfg.Tools, cfg.Allow, cfg.Deny} {
		for _, n := range list {
			if n != "*" && !known[n] {
				o.Logger.Warn("MCP yapılandırmasındaki araç sunucuda yok", "server", cfg.Name, "tool", n)
			}
		}
	}
	return tools
}

func toolSchema(in map[string]any) (map[string]any, error) {
	if in == nil {
		in = map[string]any{}
	}
	if t, ok := in["type"]; ok && t != "object" {
		return nil, fmt.Errorf("inputSchema type is %v, want object", t)
	}
	out := make(map[string]any, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	out["type"] = "object"
	data, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	if len(data) > maxSchemaBytes {
		return nil, fmt.Errorf("inputSchema is %d bytes, at most %d", len(data), maxSchemaBytes)
	}
	return out, nil
}

// description, sunucunun açıklamasını kısaltır, redakte eder ve kaynağını
// belirtir. Açıklama sunucudan gelir ve güvenilmezdir.
func description(server string, info ToolInfo, r *redact.Redactor) string {
	d := strings.TrimSpace(info.Description)
	if d == "" {
		d = strings.TrimSpace(info.Title)
	}
	if utf8.RuneCountInString(d) > maxDescriptionRune {
		d = string([]rune(d)[:maxDescriptionRune]) + "…"
	}
	d, _ = r.Redact(d)
	return fmt.Sprintf("[external MCP tool %s from server %q] %s", info.Name, server, d)
}

// Server, açılmış bir MCP sunucusudur: süreç kapanırsa bir sonraki çağrıda
// yeniden başlatılır, art arda hatalarda devre kesici çağrıları durdurur.
type Server struct {
	cfg     ServerConfig
	start   StartOptions
	timeout time.Duration
	breaker *llm.Breaker
	logger  *slog.Logger

	mu     sync.Mutex
	client *Client
	closed bool
}

// Name, sunucunun adıdır.
func (s *Server) Name() string { return s.cfg.Name }

// Version, sunucuyla anlaşılan protokol sürümüdür.
func (s *Server) Version() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client == nil {
		return ""
	}
	return s.client.Version()
}

// ErrServerUnavailable, devre kesici açıkken döner.
var ErrServerUnavailable = errors.New("MCP server unavailable")

func (s *Server) ensure(ctx context.Context) (*Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrServerExited
	}
	if s.client != nil && s.client.Alive() {
		return s.client, nil
	}
	if s.client != nil {
		s.client.Close()
		s.logger.Warn("MCP sunucusu kapanmış; yeniden başlatılıyor", "server", s.cfg.Name)
	}
	c, err := Start(ctx, s.cfg, s.start)
	if err != nil {
		s.client = nil
		return nil, err
	}
	s.client = c
	return c, nil
}

func (s *Server) call(ctx context.Context, tool string, args map[string]any) (*CallResult, error) {
	if err := s.breaker.Allow(); err != nil {
		return nil, fmt.Errorf("%w: %q failed %d times in a row; try again later", ErrServerUnavailable, s.cfg.Name, BreakerThreshold)
	}
	cctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	client, err := s.ensure(cctx)
	var res *CallResult
	if err == nil {
		res, err = client.CallTool(cctx, tool, args)
	}
	var rpcErr *RPCError
	switch {
	case err == nil, errors.As(err, &rpcErr), errors.Is(err, ErrInputRequired):
		s.breaker.Success() // sunucu yanıt verdi
	case ctx.Err() != nil:
		s.breaker.Release() // kullanıcı iptal etti: sunucunun hatası değil
	default:
		s.breaker.Failure()
		if errors.Is(cctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("MCP server %q did not answer within %s", s.cfg.Name, s.timeout)
		}
	}
	return res, err
}

// Close, sunucuyu kapatır.
func (s *Server) Close() {
	s.mu.Lock()
	c := s.client
	s.client, s.closed = nil, true
	s.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

// Tool, bir MCP aracını ajanın araç sözleşmesine (tools.Tool, tools.Assessor)
// uyarlar.
type Tool struct {
	srv      *Server
	name     string // sunucudaki özgün ad
	fn       string
	allowed  bool
	def      llm.ToolDef
	redactor *redact.Redactor
}

// Key, aracın izin anahtarıdır (mcp:<sunucu>:<araç>).
func (t *Tool) Key() string { return PermissionKey(t.srv.cfg.Name, t.name) }

// Server, aracın sunucusunun adıdır.
func (t *Tool) Server() string { return t.srv.cfg.Name }

// Allowed, aracın yapılandırmada onaysız çalışmaya izinli olup olmadığıdır.
func (t *Tool) Allowed() bool { return t.allowed }

func (t *Tool) Definition() llm.ToolDef { return t.def }

func parseArgs(argsJSON string) (map[string]any, error) {
	if strings.TrimSpace(argsJSON) == "" {
		return map[string]any{}, nil
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return nil, fmt.Errorf("INVALID_ARGS: arguments must be a JSON object: %w", err)
	}
	if args == nil {
		args = map[string]any{}
	}
	return args, nil
}

// Assess: allow listesindeki araçlar onaysız çalışır; diğerleri her çağrıda
// onay ister ve oturum izni yalnızca bu aracı (mcp:<sunucu>:<araç>) kapsar.
// Sunucunun bildirdiği readOnlyHint gibi işaretler güvenilmez olduğu için
// karara katılmaz.
func (t *Tool) Assess(argsJSON string) security.Assessment {
	args, err := parseArgs(argsJSON)
	if err != nil {
		return security.Assessment{Decision: security.PolicyRequiresApproval, Err: err}
	}
	pretty, _ := json.MarshalIndent(args, "", "  ")
	compact, _ := json.Marshal(args)
	detail, _ := t.redactor.Redact(string(pretty))
	if len(detail) > maxDetailBytes {
		detail = detail[:maxDetailBytes] + "\n…"
	}
	summary, _ := t.redactor.Redact(string(compact))
	if utf8.RuneCountInString(summary) > maxSummaryArgs {
		summary = string([]rune(summary)[:maxSummaryArgs]) + "…"
	}
	a := security.Assessment{
		Decision: security.PolicyRequiresApproval,
		Risk:     security.RiskMedium,
		Summary:  t.Key() + " " + summary,
		Detail:   "Harici MCP aracı " + t.Key() + " şu argümanlarla çağrılacak:\n" + detail,
	}
	if t.allowed {
		a.Decision, a.Risk = security.PolicyAllowed, security.RiskLow
	}
	return a
}

func (t *Tool) Execute(ctx context.Context, argsJSON string) (string, error) {
	args, err := parseArgs(argsJSON)
	if err != nil {
		return "", err
	}
	res, err := t.srv.call(ctx, t.name, args)
	if err != nil {
		return "", fmt.Errorf("%s: %w", t.Key(), err)
	}
	text := FormatResult(res)
	if res.IsError {
		return "", fmt.Errorf("%s returned an error: %s", t.Key(), text)
	}
	return text, nil
}

// FormatResult, sonucu modele verilecek metne çevirir. İkili içerik
// (görüntü, ses, blob) modele verilmez, yalnızca türü belirtilir.
func FormatResult(res *CallResult) string {
	var parts []string
	for _, c := range res.Content {
		switch c.Type {
		case "text":
			parts = append(parts, c.Text)
		case "image", "audio":
			parts = append(parts, fmt.Sprintf("[%s %s omitted: %d bytes base64]", c.Type, c.MimeType, len(c.Data)))
		case "resource_link":
			parts = append(parts, fmt.Sprintf("[resource link %q: %s]", c.Name, c.URI))
		case "resource":
			switch {
			case c.Resource == nil:
				parts = append(parts, "[empty resource]")
			case c.Resource.Text != "":
				parts = append(parts, fmt.Sprintf("[resource %s]\n%s", c.Resource.URI, c.Resource.Text))
			default:
				parts = append(parts, fmt.Sprintf("[resource %s %s omitted: binary]", c.Resource.URI, c.Resource.MimeType))
			}
		default:
			parts = append(parts, fmt.Sprintf("[unsupported content type %q]", c.Type))
		}
	}
	if len(parts) == 0 && len(res.StructuredContent) > 0 && string(res.StructuredContent) != "null" {
		parts = append(parts, string(res.StructuredContent))
	}
	if len(parts) == 0 {
		return "(no output)"
	}
	return strings.Join(parts, "\n")
}
