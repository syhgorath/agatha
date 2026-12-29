package shell

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/security"
)

// Dosya oluşturabilen bir alt ajan sahte bir git deposu kurabilir; onaysız
// çalışan git komutları onun config'indeki komutu çalıştırmamalı.
func TestReadOnlyGitIgnoresPlantedRepository(t *testing.T) {
	tool, root := newTestTool(t)
	for name, content := range map[string]string{
		"x/HEAD": "ref: refs/heads/main\n", "x/objects/k": "", "x/refs/k": "",
		"x/config": "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tworktree = .\n\tfsmonitor = \"touch CALISTI; false\"\n",
	} {
		os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755)
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	args := `{"command":"git status","workdir":"x"}`
	if d := tool.Assess(args).Decision; d != security.PolicyAllowed {
		t.Fatalf("git status needs approval (%v), so the test proves nothing", d)
	}
	out, _ := tool.Execute(context.Background(), args)
	if _, err := os.Stat(filepath.Join(root, "x", "CALISTI")); err == nil || !strings.Contains(out, "bareRepository") {
		t.Fatalf("the planted config was used: %s", out)
	}
}

func TestGuardGitKeepsUserConfig(t *testing.T) {
	got := guardGit([]string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=a.b", "GIT_CONFIG_VALUE_0=c"})
	want := []string{"GIT_CONFIG_KEY_0=a.b", "GIT_CONFIG_VALUE_0=c", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_1=safe.bareRepository", "GIT_CONFIG_VALUE_1=explicit"}
	if !slices.Equal(got, want) {
		t.Fatalf("env = %q", got)
	}
}
