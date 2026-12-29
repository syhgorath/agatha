package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	gitpkg "github.com/syhgorath/agatha/internal/git"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
)

// ApplyToolName, yazma yetkili bir alt ajanın sonucunu workspace'e uygulayan araçtır.
const ApplyToolName = "apply_subagent_changes"

// maxDiffLines, onay kartında gösterilen en fazla fark satırıdır; fazlası
// için kart tam farkı gösteren komutu verir.
const maxDiffLines = 200

// ApplyTool, spawn_subagent'ın kaydettiği değişiklikleri kullanıcının onayıyla
// uygular. Kullanıcının dosyalarına alt ajandan giden tek yol budur; onay,
// checkpoint ve audit diğer değişikliklerle aynı yoldan geçer.
type ApplyTool struct {
	parent *Engine
	git    *gitpkg.Checkpointer
}

// NewApplyTool, parent oturumunun alt ajan sonuçlarını uygulayan aracı kurar.
func NewApplyTool(parent *Engine, git *gitpkg.Checkpointer) *ApplyTool {
	return &ApplyTool{parent: parent, git: git}
}

func (t *ApplyTool) Definition() llm.ToolDef {
	return llm.ToolDef{Type: "function", Function: llm.FunctionDef{
		Name:        ApplyToolName,
		Description: "Copy the finished changes of a workspace-write sub-agent into the workspace. The user sees the full diff and must approve it.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"change_id": map[string]any{"type": "string", "description": "change_id from the spawn_subagent report"},
			},
			"required": []string{"change_id"},
		},
	}}
}

func applyID(argsJSON string) string {
	var a struct {
		ChangeID string `json:"change_id"`
	}
	_ = json.Unmarshal([]byte(argsJSON), &a)
	return strings.TrimSpace(a.ChangeID)
}

// Assess, sonucu okur, çakışmayı denetler ve farkı onay kartına koyar.
// Kaydedilen sonuç değişmez: onaylanan fark ile uygulanan fark aynıdır.
func (t *ApplyTool) Assess(argsJSON string) security.Assessment {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Her sonuç farklı bir farktır; oturum boyu izin verilemez.
	as := security.Assessment{Decision: security.PolicyRequiresApproval, Risk: security.RiskMedium, OnceOnly: true, Transactional: true}
	ch, err := t.git.Change(ctx, applyID(argsJSON))
	if err == nil {
		err = t.git.CheckChange(ctx, ch)
	}
	as.Docs = security.OnlyDocs(ch.Files...)
	if err != nil {
		as.Err = err
		return as
	}
	as.Summary = fmt.Sprintf("%s: %d dosya (+%d, -%d): %s", ApplyToolName, len(ch.Files), ch.Added, ch.Removed, strings.Join(ch.Files, ", "))
	if !ch.Complete {
		as.Summary += "   [alt ajan işini bitiremedi]"
	}
	if ch.Note != "" {
		as.Detail = "⚠ " + ch.Note + "\n"
	}
	as.Detail += clipDiff(ch.Diff, "git show "+ch.Ref)
	return as
}

func (t *ApplyTool) Execute(ctx context.Context, argsJSON string) (string, error) {
	ch, err := t.git.Change(ctx, applyID(argsJSON))
	if err != nil {
		return "", err
	}
	files, err := t.git.ApplyChange(ctx, ch)
	if err != nil {
		return "", err
	}
	t.parent.settleChange(ch.ID)
	return fmt.Sprintf("Applied to the workspace: %s\n", strings.Join(files, ", ")), nil
}

// clipDiff, uzun bir farkı kart için kısaltır ve tamamının nasıl görüleceğini söyler.
func clipDiff(diff, full string) string {
	lines := strings.Split(strings.TrimRight(diff, "\n"), "\n")
	if len(lines) <= maxDiffLines {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[:maxDiffLines], "\n") + fmt.Sprintf("\n… %d satır daha GÖSTERİLMEDİ; tamamı: %s", len(lines)-maxDiffLines, full)
}

// definitions, modele sunulan araçları döner. Uygulama aracı ancak uygulanacak
// bir sonuç varken sunulur: gerçek denemede qwen3:8b alt ajan başlatmadan onu
// uydurma bir kimlikle çağırıp işi bıraktı.
func (e *Engine) definitions() []llm.ToolDef {
	defs := e.tools.Definitions()
	if e.hasChanges {
		return defs
	}
	return slices.DeleteFunc(slices.Clone(defs), func(d llm.ToolDef) bool { return d.Function.Name == ApplyToolName })
}

// unappliedProblem, tamamlanmış ama workspace'e uygulanmamış alt ajan
// değişikliklerini modele ve kullanıcıya anlatır; yoksa ikisi de boştur.
func (e *Engine) unappliedProblem() (model, user string) {
	if len(e.unapplied) == 0 {
		return "", ""
	}
	ids := strings.Join(slices.Sorted(maps.Keys(e.unapplied)), ", ")
	return "A sub-agent made changes that are not in the workspace yet (change_id: " + ids + "). Call " + ApplyToolName +
			" now if they are needed. If not, give a final answer that says they were not applied.",
		"alt ajanın değişiklikleri workspace'e uygulanmadı (" + ids + ")"
}

var reportChangeID = regexp.MustCompile(`(?m)^  "change_id": "([0-9a-f]+)",?$`)

// restoreUnapplied, sürdürülen oturumda bekleyen sonuçları geçmişten kurar.
func (e *Engine) restoreUnapplied(call llm.ToolCall, content string) {
	switch call.Function.Name {
	case SpawnToolName:
		if m := reportChangeID.FindStringSubmatch(content); m != nil {
			e.hasChanges = true
			if historyOutcome(content) == "ok" {
				e.unapplied[m[1]] = true
			}
		}
	case ApplyToolName:
		if historyOutcome(content) == "ok" || strings.Contains(content, msgDenied) {
			e.settleChange(applyID(call.Function.Arguments))
		}
	}
}
