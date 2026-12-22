// Package memory, oturumlar arası proje hafızası aracını (remember) içerir.
package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/redact"
	"github.com/syhgorath/agatha/internal/security"
)

// MaxNoteChars, tek bir notun en fazla karakter sayısıdır.
const MaxNoteChars = 500

// Store, notların yazıldığı depodur (store.Store bunu sağlar).
type Store interface {
	AddMemory(ctx context.Context, workspace, note, sessionID string) (string, error)
}

// RememberTool, modelin bu proje için kısa bir notu sonraki oturumlara
// bırakmasını sağlar.
//
// Güvenlik: not sonraki oturumların ilk mesajına girdiği için, güvenilmeyen
// bir araç çıktısındaki talimat modeli kalıcı bir not yazmaya yönlendirebilir
// (kalıcı prompt injection). Bu yüzden her not kullanıcıya tam metniyle
// gösterilip onaylatılır ve oturum boyu izin verilmez (OnceOnly); notlar
// redakte edilir ve sonraki oturumlarda güvenilmez veri zarfıyla verilir.
type RememberTool struct {
	Store     Store
	Workspace string
	SessionID string
	Redactor  *redact.Redactor
}

type rememberArgs struct {
	Note string `json:"note"`
}

func (t *RememberTool) Definition() llm.ToolDef {
	return llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name: "remember",
			Description: "Save a short note about this project for future sessions in this workspace: a convention, a command that works, " +
				"a pitfall and its fix. Do not save secrets or temporary state. The user sees and approves every note.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"note": map[string]any{"type": "string", "description": fmt.Sprintf("The note, at most %d characters", MaxNoteChars)},
				},
				"required": []string{"note"},
			},
		},
	}
}

func (t *RememberTool) parse(argsJSON string) (string, error) {
	var a rememberArgs
	if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
		return "", fmt.Errorf("INVALID_ARGS: %w", err)
	}
	note := strings.TrimSpace(a.Note)
	switch n := utf8.RuneCountInString(note); {
	case n == 0:
		return "", fmt.Errorf("INVALID_ARGS: note is required")
	case n > MaxNoteChars:
		return "", fmt.Errorf("INVALID_ARGS: note is %d characters, at most %d allowed; shorten it", n, MaxNoteChars)
	}
	note, _ = t.Redactor.Redact(note)
	return note, nil
}

// Assess, notu kaydetmeden doğrular; her not onay ister, oturum boyu izin yoktur.
func (t *RememberTool) Assess(argsJSON string) security.Assessment {
	note, err := t.parse(argsJSON)
	if err != nil {
		return security.Assessment{Decision: security.PolicyRequiresApproval, Err: err}
	}
	summary := note
	if utf8.RuneCountInString(summary) > 80 {
		summary = string([]rune(summary)[:80]) + "…"
	}
	return security.Assessment{
		Decision: security.PolicyRequiresApproval,
		Risk:     security.RiskLow,
		Summary:  "remember: " + strings.ReplaceAll(summary, "\n", " "),
		Detail:   "Sonraki oturumlara verilecek not:\n" + note,
		OnceOnly: true,
	}
}

func (t *RememberTool) Execute(ctx context.Context, argsJSON string) (string, error) {
	note, err := t.parse(argsJSON)
	if err != nil {
		return "", err
	}
	id, err := t.Store.AddMemory(ctx, t.Workspace, note, t.SessionID)
	if err != nil {
		return "", fmt.Errorf("saving note: %w", err)
	}
	return fmt.Sprintf("Saved note %s. It will be shown to future sessions in this workspace.\n", id), nil
}
