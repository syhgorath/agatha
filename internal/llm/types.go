// Package llm, LLM sağlayıcı soyutlamasını ve OpenAI uyumlu Chat Completions
// istemcisini (yerel Ollama dahil) içerir.
package llm

import "context"

// Rol sabitleri.
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolDef struct {
	Type     string      `json:"type"`
	Function FunctionDef `json:"function"`
}

type FunctionDef struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

// Usage, sağlayıcının bildirdiği token kullanımıdır.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Add, iki kullanım değerini toplar.
func (u Usage) Add(o Usage) Usage {
	return Usage{
		PromptTokens:     u.PromptTokens + o.PromptTokens,
		CompletionTokens: u.CompletionTokens + o.CompletionTokens,
		TotalTokens:      u.TotalTokens + o.TotalTokens,
	}
}

// Completion, tek bir model yanıtıdır.
type Completion struct {
	Message Message
	Usage   Usage
	// Model ve Route, yönlendirici kullanılıyorsa yanıtlayan model ve seçilme
	// nedenidir; yoksa boştur.
	Model, Route string
}

// Provider, ReAct motorunun konuştuğu soyut model sağlayıcısıdır.
// Model yönlendirici (internal/router) de bu arayüzü uygular.
type Provider interface {
	Complete(ctx context.Context, messages []Message, tools []ToolDef) (*Completion, error)
}
