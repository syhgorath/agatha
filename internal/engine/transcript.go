package engine

import (
	"strings"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/memory"
)

// Entry, kayıtlı bir konuşmanın kullanıcıya gösterilen bir parçasıdır.
type Entry struct {
	Kind   string `json:"kind"` // EntryUser | EntryAnswer | EntryTool | EntrySummary
	Text   string `json:"text,omitempty"`
	Tool   string `json:"tool,omitempty"`
	Args   string `json:"args,omitempty"`
	Output string `json:"output,omitempty"` // yalnızca komutlarda; modele giden (kırpılmış) hali
	Failed bool   `json:"failed,omitempty"`
}

const (
	EntryUser    = "user"
	EntryAnswer  = "answer"
	EntryTool    = "tool"
	EntrySummary = "summary" // eski adımlar burada özetlendi
)

const extraPrefix = "\n\nAdditional instruction from the user:\n"

// Transcript, kayıtlı geçmişi kullanıcının gördüğü konuşmaya çevirir. Motorun
// modele kullanıcı ağzından yazdığı hatırlatmalar gösterilmez: kullanıcı
// onları yazmadı.
func Transcript(msgs []llm.Message) []Entry {
	var out []Entry
	calls := map[string]int{} // çağrı → out'taki yeri; kimlikler yinelenebilir, son çağrı geçerlidir
	first := true
	for _, m := range msgs {
		switch m.Role {
		case llm.RoleUser:
			text := ""
			if memory.IsSummary(m) {
				out = append(out, Entry{Kind: EntrySummary})
			} else if follow, ok := strings.CutPrefix(m.Content, memory.FollowUpPrefix); ok {
				text = follow
			} else if first {
				text = FirstRequest(m)
			} else if strings.HasPrefix(m.Content, msgResumed) {
				_, text, _ = strings.Cut(m.Content, extraPrefix)
			} else if n := len(out); n > 0 && out[n-1].Kind == EntryAnswer {
				// Motor bu cevabı geri çevirip modeli işe döndürdü; kullanıcıya
				// hiç gösterilmedi ve doğru olmayabilir ("testler geçti" gibi).
				out = out[:n-1]
			}
			first = false
			if text = strings.TrimSpace(text); text != "" {
				out = append(out, Entry{Kind: EntryUser, Text: text})
			}
		case llm.RoleAssistant:
			if text := strings.TrimSpace(m.Content); text != "" {
				out = append(out, Entry{Kind: EntryAnswer, Text: text})
			}
			for _, c := range m.ToolCalls {
				calls[c.ID] = len(out)
				out = append(out, Entry{Kind: EntryTool, Tool: c.Function.Name, Args: c.Function.Arguments})
			}
		case llm.RoleTool:
			i, ok := calls[m.ToolCallID]
			if !ok {
				continue
			}
			text := unwrap(m.Content)
			out[i].Failed = historyOutcome(text) != "ok"
			if name := out[i].Tool; name == "bash_exec" || name == "remote_exec" || name == "background_job" {
				out[i].Output = text
			}
		}
	}
	return out
}

// FirstRequest, oturumun ilk kullanıcı mesajındaki isteği döner: önüne eklenen
// proje notları ve hafıza, sonuna eklenen dosya listesi olmadan.
func FirstRequest(m llm.Message) string {
	c, _, _ := strings.Cut(m.Content, filesPrefix+untrustedOpen)
	if i := strings.LastIndex(c, untrustedClose); i >= 0 && (strings.HasPrefix(c, notesPrefix) || strings.HasPrefix(c, memoryPrefix)) {
		c = c[i+len(untrustedClose):]
	}
	return strings.TrimSpace(c)
}

const untrustedOpen = "<untrusted_tool_output tool="

const untrustedClose = "</untrusted_tool_output>"

// unwrap, WrapUntrusted'ın zarfını çıkarır.
func unwrap(s string) string {
	if strings.HasPrefix(s, untrustedOpen) {
		if _, body, ok := strings.Cut(s, ">\n"); ok {
			s = strings.TrimSuffix(strings.TrimSpace(body), untrustedClose)
		}
	}
	return strings.Trim(s, "\n")
}
