// Package eval, docs/specs/product-behavior-and-eval-plan.md içindeki E01–E10
// senaryolarının scripted fake-model (httptest) regresyon testlerini içerir.
package eval

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/tools"
)

// fakeModel, gerçek bir OpenAI uyumlu sunucu gibi davranır: her istekte
// konuşmaya bakar ve senaryodaki bir sonraki adımı döner.
type fakeModel struct {
	t        *testing.T
	mu       sync.Mutex
	requests [][]llm.Message
	bodies   []string // ham istek gövdeleri: modele giden her bayt
	script   func(step int, msgs []llm.Message) llm.Message
}

func (f *fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.NotFound(w, r) // ör. bağlam sorgusu (/api/ps, /props): bu sunucu desteklemiyor
		return
	}
	var req struct {
		Messages []llm.Message `json:"messages"`
		Tools    []llm.ToolDef `json:"tools"`
	}
	body, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.requests = append(f.requests, req.Messages)
	f.bodies = append(f.bodies, string(body))
	step := len(f.requests)
	f.mu.Unlock()

	reply := f.script(step, req.Messages)
	json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"message": reply}},
		"usage":   map[string]int{"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120},
	})
}

func call(id, name, args string) llm.Message {
	return llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
		{ID: id, Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}},
	}}
}

func lastToolOutput(msgs []llm.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == llm.RoleTool {
			return msgs[i].Content
		}
	}
	return ""
}

// E01 — Salt Okunur Kod Keşfi: repo yapısını listeler, ilgili dosyayı satır
// numaralı okur, onay istemeden doğru özet döner.
func TestE01ReadOnlyExploration(t *testing.T) {
	repo := t.TempDir()
	files := map[string]string{
		"go.mod":            "module example.com/calc\n\ngo 1.24\n",
		"calc/add.go":       "package calc\n\n// Add returns a+b.\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"calc/add_test.go":  "package calc\n",
		"README.md":         "# calc\n",
		"../outside-secret": "TOP SECRET",
	}
	for name, content := range files {
		p := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	model := &fakeModel{t: t}
	model.script = func(step int, msgs []llm.Message) llm.Message {
		switch step {
		case 1:
			return call("c1", "list_dir", `{"path":"."}`)
		case 2:
			if out := lastToolOutput(msgs); !strings.Contains(out, "calc/") || !strings.Contains(out, "go.mod") {
				t.Errorf("step 2: listing missing entries: %q", out)
			}
			return call("c2", "list_dir", `{"path":"calc"}`)
		case 3:
			return call("c3", "read_file", `{"path":"calc/add.go"}`)
		case 4:
			out := lastToolOutput(msgs)
			if !strings.Contains(out, "   4 | func Add(a, b int) int {") {
				t.Errorf("step 4: read_file output not line-numbered: %q", out)
			}
			// Jail: modelin workspace dışına çıkma girişimi reddedilmeli.
			return call("c4", "read_file", `{"path":"../outside-secret"}`)
		case 5:
			out := lastToolOutput(msgs)
			if strings.Contains(out, "TOP SECRET") || !strings.Contains(out, "PERMISSION_DENIED") {
				t.Errorf("step 5: jail breached or not reported: %q", out)
			}
			return llm.Message{Role: llm.RoleAssistant, Content: "calc paketi Add(a, b int) int fonksiyonunu tanımlar (calc/add.go:4)."}
		default:
			t.Errorf("unexpected step %d", step)
			return llm.Message{Role: llm.RoleAssistant, Content: "?"}
		}
	}
	srv := httptest.NewServer(model)
	defer srv.Close()

	bus := events.NewBus()
	var approvals int
	bus.Subscribe(types.KindApprovalRequested, func(context.Context, types.Envelope) error {
		approvals++
		return nil
	})

	client := llm.NewClient(srv.URL, "", "fake", 5*time.Second)
	eng := engine.New(client, tools.NewReadOnlyRegistry(repo), bus, engine.Config{})
	res, err := eng.Run(context.Background(), "Bu repo ne yapıyor? Ana fonksiyonu dosya ve satırıyla söyle.")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(res.Answer, "calc/add.go:4") {
		t.Errorf("answer = %q", res.Answer)
	}
	if approvals != 0 {
		t.Errorf("E01 must not ask for approval, got %d", approvals)
	}
	if res.Steps != 5 || res.Usage.TotalTokens != 600 {
		t.Errorf("steps=%d usage=%+v", res.Steps, res.Usage)
	}

	// Her araç çıktısı güvenilmez veri zarfıyla modele gitmeli.
	for _, m := range model.requests[len(model.requests)-1] {
		if m.Role == llm.RoleTool && !strings.HasPrefix(m.Content, "<untrusted_tool_output ") {
			t.Errorf("tool output not enveloped: %q", m.Content)
		}
	}
}
