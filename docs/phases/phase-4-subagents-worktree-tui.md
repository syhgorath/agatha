# Faz 4 — Çoklu Ajan Orkestrasyonu, Git Worktree ve TUI Kokpiti

## 1. Amaç ve Kapsam

Bu fazın temel amacı, tekil ajan yürütme döngüsünü birden fazla paralel alt ajana (sub-agents) ölçeklemek, bu ajanların kod tabanı üzerindeki değişikliklerini izole Git worktree dizinlerinde çakışmasız biçimde yürütmelerini sağlamak ve tüm süreci kullanıcıya bölünmüş ekranlı, etkileşimli bir TUI (Terminal User Interface) kokpiti üzerinden sunmaktır.

- **Alt Ajan Ölçekleme:** Ana orkestratörün karmaşık görevleri bağımsız alt görevlere bölerek eşzamanlı olarak yürütmesi.
- **Git Worktree İzolasyonu:** Her alt ajanın ana çalışma dizinini kirletmeden, `.agent-worktrees/<task_id>` altında kendi izole alanında çalışması.
- **TUI Kokpit Arayüzü:** Terminal alanını verimli kullanarak sol panelde ajanların düşünce ve karar akışını, sağ panelde ise canlı PTY terminal çıktılarını izleme olanağı.
> **Uygulama notu (Faz 4a, 4b):** Aşağıdaki iskeletler ilk tasarımdır. Uygulanan `internal/engine/subagent.go` alt ajanları aynı motorla çalıştırır, `internal/git/worktree.go` yazan alt ajanın worktree'sini yönetir (dal açmaz, otomatik birleştirmez); sözleşme [Araç Sözleşmeleri §3](../architecture/02-security-and-tool-contracts.md) içindedir. Dilimler: [yol haritası](../roadmap.md).
>
> **Uygulama notu (Faz 4c):** Görev planı `agentd plan` komutuyla çalışır: [Görsel DAG ve Bağlam Dilimleme](../architecture/05-visual-dag-and-context-slicing.md) belgesindeki Faz 4c notu.
>
> **Uygulama notu (Faz 4d):** Konsey `agentd council` komutuyla çalışır: [Beyin Fırtınası Konseyi](../architecture/06-brainstorm-council-and-intents.md) belgesindeki Faz 4d notu.
>
> **Uygulama notu (Faz 4e):** Kokpit `agentd tui` komutudur (`internal/tui`). §3.3'teki iskelet ilk tasarımdır; farklar:
>
> - `bubbletea` ve `lipgloss` kullanılmaz: `bubbletea` v1 pakete eklendiği anda, TUI açılmasa da her `agentd` komutunda terminale renk sorgusu gönderir (yanıt vermeyen terminalde 5 sn'ye kadar bekler). Yerine `golang.org/x/term` (ham kip), `charmbracelet/x/ansi` (karakter genişliği) ve küçük bir çizim döngüsü vardır.
> - Onay kartı iki panelin altında, tam genişliktedir; metni ve yanıtları satır tabanlı CLI ile aynıdır (`a`, `d`, `s`, `e`, `1,3` ve Enter). Kart belirdiği anda yazılmakta olan tuşlar yanıt sayılmaz (700 ms sessizlik beklenir), sığmayan kart sonuna kadar görülmeden onaylanamaz, 40×12'den küçük pencerede yanıt alınmaz.
> - Sağ panel ajanın kabuğunun çıktısını komut çalışırken gösterir; satırlar tamamlandıkça maskelenir (`redact.Stream`), yarım satır komut bitince görünür. Bu panel yalnızca izlenir, kabuğa yazılamaz. Salt okunur araçların çıktısı gösterilmez.
> - Yazanlar ekranı beklemez: `tui.Hub` son 5000 terminal satırını ve 1000 sohbet kaydını tutar, ekran 80 ms'de bir okur.
> - Aynı konuşmada art arda istek yazılabilir (`Engine.Continue`). Adım sınırı ve token bütçesi her istekte baştan başlar; bağlam sıkıştırma güncel isteği olduğu gibi korur.
> - 90 sütundan dar pencerede paneller Tab ile değişir. Kokpit kendi oturumunu çalıştırır; daemon oturumuna bağlanmaz, plan ve konsey komutları ayrı kalır.

## 2. Mimari Bileşenler

| Bileşen | Dosya Yolu | Temel İşlev ve Sorumluluklar |
| --- | --- | --- |
| **Alt Ajan Delegasyon Motoru** | `internal/engine/subagent.go` | Ana orkestratörün `spawn_subagent` aracı ile temiz bağlamlı (clean-context) alt ajanlar başlatması. `read-only` veya `workspace-write` yetki profillerinin atanması, 15 adım sınırı kontrolü (dosya değiştikçe 45'e kadar uzar) ve görev sonunda yapılandırılmış JSON özet raporunun üretilmesi. |
| **Git Worktree İzolasyon Yöneticisi** | `internal/git/worktree.go` | Paralel görevler için `.agent-worktrees/<task_id>` dizin yapısı altında geçici branch ve çalışma alanlarının oluşturulması. Görev tamamlandığında diff üretimi, birleştirme veya güvenli temizlik operasyonları. |
| **Bölünmüş Ekran TUI Kokpiti** | `internal/tui/cockpit.go` | Etkileşimli arayüz (ilk tasarımda `bubbletea`/`lipgloss`; Faz 4e notuna bakın). Sol panelde ajan düşünce/araç akışı ve onay mekanizması (`WAITING_APPROVAL`), sağ panelde canlı PTY terminal çıktısı. |

## 3. Tam Çalışan Go Kod İskeletleri

### 3.1. Git Worktree İzolasyon Yöneticisi (`internal/git/worktree.go`)

```go
package git

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

type WorktreeManager struct {
	RepoPath string
	BaseDir  string
}

type WorktreeSession struct {
	TaskID   string
	Branch   string
	Path     string
	repoPath string
}

func NewWorktreeManager(repoPath string) (*WorktreeManager, error) {
	absPath, err := filepath.Abs(repoPath)
	if err != nil {
		return nil, fmt.Errorf("repo yolu çözümlenemedi: %w", err)
	}

	baseDir := filepath.Join(absPath, ".agent-worktrees")
	if err := os.MkdirAll(baseDir, 0755); err != nil {
		return nil, fmt.Errorf("worktree kök dizini oluşturulamadı: %w", err)
	}

	return &WorktreeManager{
		RepoPath: absPath,
		BaseDir:  baseDir,
	}, nil
}

func (m *WorktreeManager) Create(taskID string) (*WorktreeSession, error) {
	branch := fmt.Sprintf("agent-task-%s", taskID)
	targetPath := filepath.Join(m.BaseDir, taskID)

	cmd := exec.Command("git", "worktree", "add", "-b", branch, targetPath, "HEAD")
	cmd.Dir = m.RepoPath
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("worktree oluşturulamadı: %s (%w)", stderr.String(), err)
	}

	return &WorktreeSession{
		TaskID:   taskID,
		Branch:   branch,
		Path:     targetPath,
		repoPath: m.RepoPath,
	}, nil

}

func (s *WorktreeSession) GetDiff() (string, error) {
	cmd := exec.Command("git", "diff", "HEAD")
	cmd.Dir = s.Path
	var out bytes.Buffer
	cmd.Stdout = &out

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("diff alınamadı: %w", err)
	}

	return out.String(), nil

}

func (s *WorktreeSession) Cleanup() error {
	// Worktree kaldır
	removeCmd := exec.Command("git", "worktree", "remove", "--force", s.Path)
	removeCmd.Dir = s.repoPath
	if err := removeCmd.Run(); err != nil {
		return fmt.Errorf("worktree silinemedi: %w", err)
	}

	// Geçici branch'i sil
	branchCmd := exec.Command("git", "branch", "-D", s.Branch)
	branchCmd.Dir = s.repoPath
	_ = branchCmd.Run()

	return nil
}
```

### 3.2. Alt Ajan Delegasyon Motoru (`internal/engine/subagent.go`)

```go
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/syhgorath/agatha/internal/git"
)

type PermissionProfile string

const (
	ProfileReadOnly       PermissionProfile = "read-only"
	ProfileWorkspaceWrite PermissionProfile = "workspace-write"
)

type SubAgentArgs struct {
	TaskID      string            `json:"task_id"`
	Prompt      string            `json:"prompt"`
	Profile     PermissionProfile `json:"profile"`
	MaxSteps    int               `json:"max_steps"`
}

type SubAgentResult struct {
	TaskID        string   `json:"task_id"`
	Status        string   `json:"status"`
	StepsExecuted int      `json:"steps_executed"`
	Summary       string   `json:"summary"`
	ModifiedFiles []string `json:"modified_files"`
	Error         string   `json:"error,omitempty"`
}

type SubAgentEngine struct {
	WorktreeMgr *git.WorktreeManager
}

func NewSubAgentEngine(wtMgr *git.WorktreeManager) *SubAgentEngine {
	return &SubAgentEngine{WorktreeMgr: wtMgr}
}

func (e *SubAgentEngine) SpawnSubAgent(ctx context.Context, args SubAgentArgs) (*SubAgentResult, error) {
	if args.MaxSteps <= 0 || args.MaxSteps > 15 {
		args.MaxSteps = 15
	}

	session, err := e.WorktreeMgr.Create(args.TaskID)
	if err != nil {
		return nil, fmt.Errorf("alt ajan izolasyonu sağlanamadı: %w", err)
	}
	defer session.Cleanup()

	result := &SubAgentResult{
		TaskID: args.TaskID,
		Status: "COMPLETED",
	}

	// İzole dizinde yürütme simülasyonu / alt ajan döngüsü
	stepsExecuted := 0
	for i := 1; i <= args.MaxSteps; i++ {
		stepsExecuted++
		select {
		case <-ctx.Done():
			result.Status = "CANCELLED"
			result.Error = "Zaman aşımı veya kullanıcı iptali"
			return result, ctx.Err()
		default:
			time.Sleep(100 * time.Millisecond)
		}
	}

	result.StepsExecuted = stepsExecuted
	diff, _ := session.GetDiff()
	if diff != "" {
		result.Summary = "Alt ajan değişiklikleri tamamladı ve çalışma alanına uyguladı."
		result.ModifiedFiles = []string{"src/generated_code.go"}
	} else {
		result.Summary = "Alt ajan görevi salt-okunur analiz ederek tamamladı."
	}

	return result, nil
}
```

### 3.3. Bölünmüş Ekran TUI Kokpiti (internal/tui/cockpit.go)

```go
package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type UIState int

const (
	StateRunning UIState = iota
	StateWaitingApproval
)

type Model struct {
	width      int
	height     int
	state      UIState
	agentLogs  []string
	ptyOutput  []string
	pendingCmd string
	styleLeft  lipgloss.Style
	styleRight lipgloss.Style
}

func NewCockpitModel() Model {
	return Model{
		state:      StateRunning,
		agentLogs:  []string{"[SYSTEM] Orkestratör başlatıldı.", "[AGENT] Görev bölümleniyor..."},
		ptyOutput:  []string{"$ go test ./...", "ok  	agatha/internal/engine	0.042s"},
		pendingCmd: "rm -rf /tmp/cache_build",
		styleLeft:  lipgloss.NewStyle().Border(lipgloss.NormalBorder()).BorderForeground(lipgloss.Color("63")),
		styleRight: lipgloss.NewStyle().Border(lipgloss.NormalBorder()).BorderForeground(lipgloss.Color("240")),
	}
}

func (m Model) Init() tea.Cmd {
	return nil
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "y":
			if m.state == StateWaitingApproval {
				m.agentLogs = append(m.agentLogs, fmt.Sprintf("[APPROVED] Komut çalıştırıldı: %s", m.pendingCmd))
				m.state = StateRunning
			}
		case "n":
			if m.state == StateWaitingApproval {
				m.agentLogs = append(m.agentLogs, fmt.Sprintf("[REJECTED] Komut reddedildi: %s", m.pendingCmd))
				m.state = StateRunning
			}
		}
	}
	return m, nil
}

func (m Model) View() string {
	if m.width == 0 || m.height == 0 {
		return "Yükleniyor..."
	}

	leftWidth := (m.width / 2) - 2
	rightWidth := m.width - leftWidth - 4
	panelHeight := m.height - 3

	leftContent := strings.Join(m.agentLogs, "\n")
	if m.state == StateWaitingApproval {
		approvalBox := lipgloss.NewStyle().
			Background(lipgloss.Color("236")).
			Foreground(lipgloss.Color("215")).
			Padding(1).
			Render(fmt.Sprintf("ONAY BEKLENİYOR:\nKomut: %s\nOnaylıyor musunuz? (y/n)", m.pendingCmd))
		leftContent += "\n\n" + approvalBox
	}

	leftPanel := m.styleLeft.Width(leftWidth).Height(panelHeight).Render("--- AJAN DÜŞÜNCE / ARAÇ AKIŞI ---\n\n" + leftContent)
	rightPanel := m.styleRight.Width(rightWidth).Height(panelHeight).Render("--- CANLI PTY ÇIKTISI ---\n\n" + strings.Join(m.ptyOutput, "\n"))

	return lipgloss.JoinHorizontal(lipgloss.Top, leftPanel, rightPanel)

}
```
---

## 4. Faz 5'e Geçiş Kontrol Listesi

* [ ] **Çoklu Uzak Sunucu SSH/PTY Bağlantı Havuzu:** Uzak sunucular üzerinde komut çalıştırma, dinamik PTY yönlendirmesi ve oturum yönetimi altyapısının kurulması.
* [ ] **LLM Yönlendirici (Router) Entegrasyonu:** Görev karmaşıklığına göre istekleri dinamik olarak yerel Ollama modellerine veya bulut LLM servislerine (OpenAI, Anthropic vb.) yönlendiren akıllı karar mekanizması.
* [ ] **Worktree Birleştirme Stratejileri:** Başarıyla tamamlanan alt ajan worktree'lerinin ana dala Otomatik/Manual PR mekanizmaları üzerinden çakışmasız aktarılması.
