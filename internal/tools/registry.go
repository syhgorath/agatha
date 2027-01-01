// Package tools, ajanın kullanabileceği araçların sözleşmesini ve kayıt defterini içerir.
package tools

import (
	"context"
	"fmt"
	"sort"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools/fs"
)

// Tool, modelin çağırabildiği bir araçtır.
type Tool interface {
	Definition() llm.ToolDef
	Execute(ctx context.Context, argsJSON string) (string, error)
}

// Registry, araçları adlarına göre tutar.
type Registry struct {
	tools map[string]Tool
	seen  *fs.Seen
}

// NewRegistry, boş bir kayıt defteri döner.
func NewRegistry() *Registry {
	return &Registry{tools: make(map[string]Tool), seen: &fs.Seen{}}
}

// NewReadOnlyRegistry, Faz 1'in salt okunur dosya araçlarını workspaceRoot'a
// hapsedilmiş olarak kaydeder.
func NewReadOnlyRegistry(workspaceRoot string) *Registry {
	r := NewRegistry()
	r.Register(&fs.ReadFileTool{Root: workspaceRoot, Seen: r.seen})
	r.Register(&fs.ListDirTool{Root: workspaceRoot})
	return r
}

// Assessor, çalıştırılmadan önce kendi riskini değerlendirebilen araçtır.
// Assessor olmayan araçlar her çağrıda kullanıcı onayı gerektirir.
type Assessor interface {
	Assess(argsJSON string) security.Assessment
}

// NewWorkspaceRegistry, salt okunur araçlara ek olarak onaylı dosya
// düzenleme aracını (edit_file) da kaydeder.
func NewWorkspaceRegistry(workspaceRoot string) *Registry {
	r := NewReadOnlyRegistry(workspaceRoot)
	r.Register(&fs.EditFileTool{Root: workspaceRoot, Seen: r.seen})
	return r
}

// Resumed, oturumun eski bir konuşmadan sürdürüldüğünü araçlara bildirir.
func (r *Registry) Resumed() { r.seen.Resumed() }

func (r *Registry) Register(t Tool) {
	r.tools[t.Definition().Function.Name] = t
}

// Definitions, araç tanımlarını ada göre sıralı döner (istek gövdesi deterministik olsun diye).
func (r *Registry) Definitions() []llm.ToolDef {
	names := make([]string, 0, len(r.tools))
	for n := range r.tools {
		names = append(names, n)
	}
	sort.Strings(names)
	defs := make([]llm.ToolDef, 0, len(names))
	for _, n := range names {
		defs = append(defs, r.tools[n].Definition())
	}
	return defs
}

// Execute, adı verilen aracı çalıştırır.
func (r *Registry) Execute(ctx context.Context, name, argsJSON string) (string, error) {
	t, ok := r.tools[name]
	if !ok {
		return "", fmt.Errorf("INVALID_ARGS: unknown tool %q", name)
	}
	return t.Execute(ctx, argsJSON)
}

// Assess, araç çağrısını çalıştırmadan değerlendirir. Bilinmeyen araçlar
// Execute'ta hata vereceği için onaysız geçer; Assessor uygulamayan araçlar
// güvenli taraf olarak onay gerektirir.
func (r *Registry) Assess(name, argsJSON string) security.Assessment {
	t, ok := r.tools[name]
	if !ok {
		return security.Assessment{Decision: security.PolicyAllowed, Err: fmt.Errorf("INVALID_ARGS: unknown tool %q", name)}
	}
	if a, ok := t.(Assessor); ok {
		return a.Assess(argsJSON)
	}
	return security.Assessment{Decision: security.PolicyRequiresApproval, Risk: security.RiskHigh, Summary: name + " " + argsJSON}
}
