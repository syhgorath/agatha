// Package tools, ajanın kullanabileceği araçların sözleşmesini ve kayıt defterini içerir.
package tools

import (
	"context"
	"fmt"
	"sort"

	"github.com/syhgorath/agatha/internal/llm"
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
}

// NewRegistry, boş bir kayıt defteri döner.
func NewRegistry() *Registry {
	return &Registry{tools: make(map[string]Tool)}
}

// NewReadOnlyRegistry, Faz 1'in salt okunur dosya araçlarını workspaceRoot'a
// hapsedilmiş olarak kaydeder.
func NewReadOnlyRegistry(workspaceRoot string) *Registry {
	r := NewRegistry()
	r.Register(&fs.ReadFileTool{Root: workspaceRoot})
	r.Register(&fs.ListDirTool{Root: workspaceRoot})
	return r
}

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
