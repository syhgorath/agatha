package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/mcp"
	"github.com/syhgorath/agatha/internal/node"
	"github.com/syhgorath/agatha/internal/plugin"
	"github.com/syhgorath/agatha/internal/store"
)

// report, doctor'ın çıktısıdır: her satır bir denetim, altında yapılacak iş.
type report struct {
	w                io.Writer
	errors, warnings int
}

func (r *report) line(mark, text, fix string) {
	fmt.Fprintf(r.w, "%s %s\n", mark, text)
	if fix != "" {
		fmt.Fprintf(r.w, "    → %s\n", fix)
	}
}

func (r *report) ok(format string, a ...any)   { r.line("✓", fmt.Sprintf(format, a...), "") }
func (r *report) info(format string, a ...any) { r.line("·", fmt.Sprintf(format, a...), "") }
func (r *report) warn(text, fix string)        { r.warnings++; r.line("!", text, fix) }
func (r *report) fail(text, fix string)        { r.errors++; r.line("✗", text, fix) }

// runDoctor, kurulumu denetler ve sorunların çözümünü yazar. Hiçbir şeyi
// değiştirmez, modele istek göndermez (token harcamaz) ve MCP sunucularını
// başlatmaz. Çalışmayı engelleyen bir sorun varsa 1 döner.
func runDoctor(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd doctor", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	workspace := fl.String("workspace", ".", "denetlenecek proje dizini")
	socket := fl.String("socket", defaultSocket(), "Unix domain socket yolu (env AGENTD_SOCKET_PATH)")
	c := addCommonFlags(fl)
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	r := &report{w: env.stdout}
	r.info("agentd %s, %s/%s", Version, runtime.GOOS, runtime.GOARCH)

	c.checkModel(ctx, r)
	c.checkStrong(ctx, r)
	c.checkFiles(ctx, r)
	checkTools(ctx, r, *workspace)
	if m, err := daemon.Request(*socket, daemon.Message{Type: daemon.TypeList}); err == nil && m.Type == daemon.TypeSessions {
		live := 0
		for _, s := range m.Sessions {
			if s.Live {
				live++
			}
		}
		r.ok("daemon çalışıyor (%d canlı oturum)", live)
	} else {
		r.info("daemon çalışmıyor (yalnızca --daemon ve web kokpiti için gerekir: agentd serve)")
	}

	switch {
	case r.errors > 0:
		fmt.Fprintf(r.w, "\n%d sorun çözülmeli, %d uyarı.\n", r.errors, r.warnings)
		return 1
	case r.warnings > 0:
		fmt.Fprintf(r.w, "\nÇalışmaya hazır, %d uyarı var.\n", r.warnings)
	default:
		fmt.Fprintln(r.w, "\nHer şey hazır.")
	}
	return 0
}

func (c *commonFlags) checkModel(ctx context.Context, r *report) {
	key := ""
	if *c.apiKeyEnv != "" {
		key = os.Getenv(*c.apiKeyEnv)
	}
	client := llm.NewClient(*c.baseURL, key, *c.model, 0)
	if !checkServer(ctx, r, client, cmp.Or(*c.apiKeyEnv, "--api-key-env")) {
		return
	}
	if ok, known := client.SupportsTools(ctx); known && !ok {
		r.fail(fmt.Sprintf("%s araç çağıramıyor; ajan dosya okuyamaz ve komut çalıştıramaz", *c.model), "araç destekleyen bir model seç, ör. --model "+defaultModel)
	}
	switch n, ok := client.ServerContextWindow(ctx); {
	case ok && *c.contextTokens > n:
		r.warn(fmt.Sprintf("sunucu modeli %d token'lık bağlamla çalıştırıyor, agentd %d varsayıyor; uzun konuşmaların başı sessizce kesilir", n, *c.contextTokens),
			fmt.Sprintf("Ollama'yı OLLAMA_CONTEXT_LENGTH=%d ile başlat ya da --context-tokens %d ver", *c.contextTokens, n))
	case ok:
		r.ok("bağlam penceresi: %d token", n)
	case llm.IsLocal(*c.baseURL):
		r.info("bağlam penceresi bilinmiyor: model şu an yüklü değil (ilk istekte yüklenir)")
	}
}

// checkServer, sunucunun yanıt verdiğini ve modeli sunduğunu denetler.
func checkServer(ctx context.Context, r *report, c *llm.Client, keyEnv string) bool {
	names, err := c.Models(ctx)
	var api *llm.APIError
	var down *llm.TransportError
	switch {
	case errors.As(err, &down):
		fix := "adresi ve internet bağlantısını denetle"
		if llm.IsLocal(c.BaseURL) {
			fix = "Ollama'yı başlat (uygulamayı aç ya da: ollama serve); kurulu değilse: https://ollama.com"
		}
		r.fail("model sunucusu yanıt vermiyor: "+c.BaseURL, fix)
		return false
	case errors.As(err, &api) && (api.StatusCode == http.StatusUnauthorized || api.StatusCode == http.StatusForbidden):
		r.fail(fmt.Sprintf("model sunucusu kimliği reddetti (%d): %s", api.StatusCode, c.BaseURL), keyEnv+" ortam değişkenindeki API anahtarını denetle")
		return false
	case errors.As(err, &api) && api.StatusCode >= 500:
		r.fail(fmt.Sprintf("model sunucusu hata veriyor (%d): %s", api.StatusCode, c.BaseURL), "biraz sonra yeniden dene ya da sunucunun loguna bak")
		return false
	case err != nil:
		r.warn("model sunucusu çalışıyor ama modellerini listelemiyor: "+c.BaseURL, "model adını doğrulayamadım: "+c.Model)
		return true
	case !c.HasModel(names):
		fix := "sunucudaki modeller: " + strings.Join(names[:min(len(names), 10)], ", ")
		if len(names) == 0 {
			fix = "sunucuda hiç model yok"
		}
		if llm.IsLocal(c.BaseURL) {
			fix += "\n    → indirmek için: ollama pull " + c.Model
		}
		r.fail(fmt.Sprintf("model bulunamadı: %s (%s)", c.Model, c.BaseURL), fix)
		return false
	}
	r.ok("model hazır: %s (%s)", c.Model, c.BaseURL)
	return true
}

func (c *commonFlags) checkStrong(ctx context.Context, r *report) {
	if err := llm.ValidateReasoningEffort(*c.reasoning); err != nil {
		r.fail(err.Error(), "")
	}
	m, err := c.strong()
	switch {
	case err != nil:
		r.fail("güçlü model ayarı geçersiz", err.Error())
	case m == nil:
	case m.Anthropic:
		// Gerçek bir istek para harcar; oturum açılmış mı bilgisi de SDK'dadır.
		if m.APIKey != "" {
			r.info("güçlü model: %s; API anahtarı tanımlı, denenmedi", m.Model)
		} else {
			r.info("güçlü model: %s; ortamda API anahtarı yok, \"ant auth login\" oturumu kullanılacak (denenmedi)", m.Model)
		}
	default:
		if m.Limit == nil { // aynı sunucu
			m.APIKey = os.Getenv(*c.apiKeyEnv)
		}
		checkServer(ctx, r, llm.NewClient(m.BaseURL, m.APIKey, m.Model, 0), cmp.Or(*c.strongKeyEnv, "--strong-api-key-env"))
	}
}

func (c *commonFlags) checkFiles(ctx context.Context, r *report) {
	dir := filepath.Dir(dataPath("x"))
	switch info, err := os.Stat(dir); {
	case errors.Is(err, fs.ErrNotExist):
		r.info("%s henüz yok; ilk çalıştırmada oluşturulur", dir)
	case err != nil:
		r.fail("veri dizini okunamıyor: "+err.Error(), "")
	case info.Mode().Perm()&0o022 != 0:
		r.fail(fmt.Sprintf("%s dizinine başkaları yazabiliyor (%v)", dir, info.Mode().Perm()), "chmod 700 "+dir)
	case info.Mode().Perm()&0o055 != 0:
		r.warn(fmt.Sprintf("%s dizinini bu bilgisayarın öbür kullanıcıları görebiliyor (%v)", dir, info.Mode().Perm()), "chmod 700 "+dir)
	default:
		r.ok("veri dizini: %s", dir)
	}

	if *c.dbPath == "" {
		r.warn("veritabanı kapalı (--db boş)", "oturumlar sürdürülemez, proje hafızası çalışmaz")
	} else if err := store.Check(ctx, *c.dbPath); errors.Is(err, fs.ErrNotExist) {
		r.info("veritabanı henüz yok; ilk çalıştırmada oluşturulur")
	} else if err != nil {
		r.fail("veritabanı açılamıyor: "+err.Error(), "dosyayı silme; önce kopyasını al: "+*c.dbPath)
	} else {
		r.ok("veritabanı sağlam: %s", *c.dbPath)
	}

	if m, err := mcp.Load(*c.mcpConfig); err != nil {
		r.fail("MCP yapılandırması okunamıyor", err.Error())
	} else if m != nil {
		missing := 0
		for name, s := range m.Servers {
			if _, err := exec.LookPath(s.Command); err != nil {
				missing++
				r.warn(fmt.Sprintf("MCP sunucusu %q başlatılamaz: %s bulunamadı", name, s.Command), *c.mcpConfig)
			}
		}
		if missing == 0 {
			r.ok("MCP yapılandırması: %d sunucu (denemek için: agentd mcp list)", len(m.Servers))
		}
	}

	if list, err := plugin.Load(*c.pluginsDir); err != nil {
		r.fail("eklentiler okunamıyor", err.Error())
	} else {
		on, broken := 0, 0
		for _, p := range list {
			if !p.Enabled {
				continue
			}
			on++
			if p.Problem != nil {
				broken++
				r.warn(fmt.Sprintf("eklenti %q kullanılamaz", p.Name), p.Problem.Error())
			}
		}
		if on > 0 && broken == 0 {
			r.ok("eklentiler: %d açık (ayrıntı: agentd plugin list)", on)
		}
	}

	if n, err := node.Load(*c.nodesConfig); err != nil {
		r.fail("uzak makine yapılandırması okunamıyor", err.Error())
	} else if n != nil {
		if _, err := exec.LookPath("ssh"); err != nil {
			r.fail("uzak makineler tanımlı ama ssh programı bulunamadı", "OpenSSH istemcisini kur")
		} else {
			r.ok("uzak makineler: %d tanımlı (bağlantı denenmedi)", len(n.Nodes))
		}
	}
}

func checkTools(ctx context.Context, r *report, workspace string) {
	if _, err := os.Stat("/bin/bash"); err != nil {
		r.fail("/bin/bash bulunamadı; ajan komut çalıştıramaz", "bash'i kur")
	}
	if _, err := exec.LookPath("git"); err != nil {
		r.warn("git bulunamadı; değişikliklerden önce geri dönüş noktası alınamaz", "git'i kur")
		return
	}
	root, err := filepath.Abs(workspace)
	if info, serr := os.Stat(root); err != nil || serr != nil || !info.IsDir() {
		r.fail("proje dizini bulunamadı: "+workspace, "")
		return
	}
	if err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--is-inside-work-tree").Run(); err != nil {
		r.warn("proje bir git deposu değil: "+root, "geri dönüş noktası ve yazan alt ajanlar için: git init")
		return
	}
	r.ok("proje bir git deposu: %s", root)
}
