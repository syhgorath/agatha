// Package external, agentd dışındaki araçların (MCP sunucuları, eklentiler)
// ortak argüman ve onay kurallarını içerir.
package external

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/syhgorath/agatha/internal/redact"
	"github.com/syhgorath/agatha/internal/security"
)

const (
	maxSummaryArgs = 120
	maxDetailBytes = 4096
)

// ParseArgs, modelin verdiği argümanları çözer; boş metin boş nesnedir.
func ParseArgs(argsJSON string) (map[string]any, error) {
	if strings.TrimSpace(argsJSON) == "" {
		return map[string]any{}, nil
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return nil, fmt.Errorf("INVALID_ARGS: arguments must be a JSON object: %w", err)
	}
	if args == nil {
		args = map[string]any{}
	}
	return args, nil
}

// Assess, key izin anahtarlı aracın onay kartını kurar. allowed ise araç
// onaysız çalışır; değilse her çağrıda sorulur ve oturum izni yalnızca bu
// aracı kapsar. detail, argümanların üstüne yazılan açıklamadır.
func Assess(key, detail string, args map[string]any, allowed bool, r *redact.Redactor) security.Assessment {
	pretty, _ := json.MarshalIndent(args, "", "  ")
	compact, _ := json.Marshal(args)
	body, _ := r.Redact(string(pretty))
	if len(body) > maxDetailBytes {
		body = strings.ToValidUTF8(body[:maxDetailBytes], "") + "\n…"
	}
	summary, _ := r.Redact(string(compact))
	if utf8.RuneCountInString(summary) > maxSummaryArgs {
		summary = string([]rune(summary)[:maxSummaryArgs]) + "…"
	}
	a := security.Assessment{
		Decision: security.PolicyRequiresApproval,
		Risk:     security.RiskMedium,
		Summary:  key + " " + summary,
		Detail:   detail + "\n" + body,
	}
	if allowed {
		a.Decision, a.Risk = security.PolicyAllowed, security.RiskLow
	}
	return a
}
