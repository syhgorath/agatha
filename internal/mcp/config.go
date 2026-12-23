// Package mcp, Model Context Protocol istemcisidir: yapılandırılmış stdio MCP
// sunucularını alt süreç olarak başlatır, araçlarını keşfeder ve ajanın araç
// kayıt defterine `mcp__<sunucu>__<araç>` adıyla ekler. İzin anahtarı ve onay
// kartındaki ad `mcp:<sunucu>:<araç>` biçimindedir.
//
// Kapsam (Faz 3c): yalnızca stdio taşıma katmanı ve tools yeteneği. İstemci
// hiçbir yetenek (sampling, roots, elicitation) bildirmez.
package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// DefaultTimeout, tek bir MCP isteğinin varsayılan zaman aşımıdır
// (docs/specs/configuration-schema.md: mcp.default_timeout_sec).
const DefaultTimeout = 30 * time.Second

// Config, ~/.agentd/mcp.json dosyasının içeriğidir.
//
//	{
//	  "default_timeout_sec": 30,
//	  "servers": {
//	    "proje-a": {
//	      "command": "proje-a-mcp",
//	      "args": ["--stdio"],
//	      "env": ["PROJE_A_TOKEN", "LOG_LEVEL=warn"],
//	      "workspaces": ["~/Developer/proje-a"],
//	      "tools": ["search", "get_issue"],
//	      "allow": ["search"],
//	      "deny": ["drop_table"]
//	    }
//	  }
//	}
type Config struct {
	DefaultTimeoutSec int                     `json:"default_timeout_sec,omitempty"`
	Servers           map[string]ServerConfig `json:"servers"`
}

// Timeout, sunucularda timeout_sec verilmediğinde kullanılan zaman aşımıdır.
func (c *Config) Timeout() time.Duration {
	if c == nil || c.DefaultTimeoutSec <= 0 {
		return DefaultTimeout
	}
	return time.Duration(c.DefaultTimeoutSec) * time.Second
}

// ServerConfig, tek bir MCP sunucusunun ayarıdır.
type ServerConfig struct {
	Name string `json:"-"`
	// Transport yalnızca "stdio" olabilir; boş bırakılırsa stdio'dur.
	Transport string   `json:"transport,omitempty"`
	Command   string   `json:"command"`
	Args      []string `json:"args,omitempty"`
	// Env, sunucuya geçirilen ortam değişkenleridir: "AD" agentd'nin
	// ortamındaki değeri geçirir, "AD=değer" değeri doğrudan atar. Bunların
	// dışında yalnızca PATH, HOME gibi temel değişkenler geçer; model API
	// anahtarları sunucuya sızmaz.
	Env []string `json:"env,omitempty"`
	// Workspaces doluysa sunucu yalnızca bu dizinlerde (ya da altlarında)
	// çalışan oturumlarda açılır; boşsa her oturumda açılır.
	Workspaces []string `json:"workspaces,omitempty"`
	// Tools doluysa yalnızca bu araçlar açılır; sunucu sonradan yeni bir araç
	// eklese de kendiliğinden modele sunulmaz. Boşsa sunucunun tüm araçları.
	Tools []string `json:"tools,omitempty"`
	// Allow'daki araçlar onaysız çalışır ("*": hepsi). Deny'daki araçlar
	// modele hiç gösterilmez. Diğerleri her çağrıda onay ister.
	Allow      []string `json:"allow,omitempty"`
	Deny       []string `json:"deny,omitempty"`
	TimeoutSec int      `json:"timeout_sec,omitempty"`
	Disabled   bool     `json:"disabled,omitempty"`
}

// Timeout, sunucunun istek zaman aşımıdır.
func (s ServerConfig) Timeout(def time.Duration) time.Duration {
	if s.TimeoutSec > 0 {
		return time.Duration(s.TimeoutSec) * time.Second
	}
	if def > 0 {
		return def
	}
	return DefaultTimeout
}

// serverNameRE: araç adı `mcp__<sunucu>__<araç>` olarak kurulduğu için sunucu
// adında alt çizgi yoktur (ayırıcıyla karışmasın) ve kısa tutulur.
var serverNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,31}$`)

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ErrInsecureConfig, yapılandırma dosyasını başkalarının değiştirebildiğinde
// döner: dosya, agentd'nin çalıştıracağı komutları belirler.
var ErrInsecureConfig = errors.New("insecure MCP config")

// Load, yapılandırma dosyasını okur. Dosya yoksa (nil, nil) döner.
//
// Güvenlik: yapılandırma yalnızca kullanıcının kendi dosyasından okunur,
// workspace içindeki bir dosyadan asla: depo içeriği güvenilmezdir ve bir depo
// kendi MCP sunucusunu tanımlayarak onaysız komut çalıştıramamalıdır.
func Load(path string) (*Config, error) {
	if path == "" {
		return nil, nil
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("%w: %s is writable by group or others (mode %v); run: chmod 600 %s",
			ErrInsecureConfig, path, info.Mode().Perm(), path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

// Validate, ayarları denetler ve sunucu adlarını doldurur.
func (c *Config) Validate() error {
	if c.DefaultTimeoutSec < 0 {
		return fmt.Errorf("default_timeout_sec must not be negative")
	}
	for name, s := range c.Servers {
		if !serverNameRE.MatchString(name) {
			return fmt.Errorf("server %q: name must be 1-32 letters, digits or '-' (no '_')", name)
		}
		if s.Transport != "" && s.Transport != "stdio" {
			return fmt.Errorf("server %q: transport %q is not supported; only \"stdio\"", name, s.Transport)
		}
		if strings.TrimSpace(s.Command) == "" {
			return fmt.Errorf("server %q: command is required", name)
		}
		if s.TimeoutSec < 0 {
			return fmt.Errorf("server %q: timeout_sec must not be negative", name)
		}
		for _, e := range s.Env {
			k, _, _ := strings.Cut(e, "=")
			if !envNameRE.MatchString(k) {
				return fmt.Errorf("server %q: invalid env entry %q", name, e)
			}
		}
		for _, n := range s.Tools {
			if strings.TrimSpace(n) == "" || n == "*" {
				return fmt.Errorf("server %q: tools lists tool names to expose; %q is not a tool name", name, n)
			}
		}
		for _, w := range s.Workspaces {
			if strings.TrimSpace(w) == "" {
				return fmt.Errorf("server %q: empty workspace path", name)
			}
		}
		s.Name = name
		c.Servers[name] = s
	}
	return nil
}

// ForWorkspace, root'ta çalışan bir oturumda açılacak sunucuları ada göre
// sıralı döner.
func (c *Config) ForWorkspace(root string) []ServerConfig {
	if c == nil {
		return nil
	}
	var out []ServerConfig
	for _, s := range c.Servers {
		if s.Disabled || !s.matches(root) {
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s ServerConfig) matches(root string) bool {
	if len(s.Workspaces) == 0 {
		return true
	}
	root = canonical(root)
	for _, w := range s.Workspaces {
		w = canonical(expandHome(w))
		if root == w || strings.HasPrefix(root, w+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// canonical, yolu mutlak ve sembolik linkleri çözülmüş hale getirir; çözülemezse
// temizlenmiş mutlak yolu döner.
func canonical(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

// baseEnv, her sunucuya geçen temel ortam değişkenleridir.
var baseEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "LANG", "LC_ALL", "LC_CTYPE", "TZ"}

// environ, sunucunun ortamını kurar; getenv agentd'nin ortamıdır. Eksik
// geçirme değişkenlerinin adlarını da döner.
func (s ServerConfig) environ(getenv func(string) (string, bool)) (env []string, missing []string) {
	for _, k := range baseEnv {
		if v, ok := getenv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	for _, e := range s.Env {
		if strings.Contains(e, "=") {
			env = append(env, e)
			continue
		}
		if v, ok := getenv(e); ok {
			env = append(env, e+"="+v)
		} else {
			missing = append(missing, e)
		}
	}
	return env, missing
}
