package main

import (
	"flag"
	"io"
	"strings"
	"testing"
)

// Verilmeyen bütçe modele göre seçilir: uzak bir modele gidebilen oturum küçük
// bütçeyle başlar, kullanıcının verdiği değer ise aynen geçerlidir.
func TestDefaultTokenBudget(t *testing.T) {
	const remote = " --strong-model b --strong-url https://x.example/v1"
	for _, tc := range []struct {
		name, env, args string
		want            int
	}{
		{"local", "", "", 200000},
		{"private network", "", "--ollama-url http://192.168.1.5:11434/v1", 200000},
		{"two local models", "", "--strong-model b", 200000},
		{"remote", "", "--ollama-url https://x.example/v1", 100000},
		{"remote strong", "", remote, 100000},
		{"claude", "", "--strong-provider anthropic --strong-model claude-opus-5-6", 100000},
		{"remote strong locked out", "", "--model-tier local" + remote, 200000},
		{"flag", "", "--token-budget 5000", 5000},
		{"flag, remote", "", "--token-budget 300000" + remote, 300000},
		{"unlimited", "", "--token-budget 0", 0},
		{"env", "7000", "", 7000},
		{"automatic over env", "7000", "--token-budget -1", 200000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"AGENTD_OLLAMA_URL", "AGENTD_STRONG_MODEL", "AGENTD_STRONG_URL", "AGENTD_STRONG_PROVIDER", "AGENTD_MODEL_TIER"} {
				t.Setenv(k, "")
			}
			t.Setenv("ANTHROPIC_API_KEY", "deneme")
			t.Setenv("AGENTD_TOKEN_BUDGET", tc.env)
			fl := flag.NewFlagSet("t", flag.ContinueOnError)
			fl.SetOutput(io.Discard)
			c := addCommonFlags(fl)
			if err := fl.Parse(strings.Fields(tc.args)); err != nil {
				t.Fatal(err)
			}
			strong, err := c.strong()
			if err != nil {
				t.Fatal(err)
			}
			if got := c.options(&services{strong: strong}).TokenBudget; got != tc.want {
				t.Errorf("budget = %d, want %d", got, tc.want)
			}
		})
	}
}
