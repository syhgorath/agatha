package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	gitpkg "github.com/syhgorath/agatha/internal/git"
)

func TestCheckpointsAndRollbackCommands(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, "f.txt"), []byte("v1\n"), 0o644)
	for _, a := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "i"}} {
		cmd := exec.Command("git", a...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	ctx := context.Background()
	cp, err := gitpkg.New(ctx, repo, "sess")
	if err != nil {
		t.Fatal(err)
	}
	ref, err := cp.Create(ctx, "step 1")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(repo, "f.txt"), []byte("v2\n"), 0o644)

	e, out, _ := env("", false)
	if code := run(ctx, []string{"checkpoints", "--workspace", repo}, e); code != 0 || !strings.Contains(out.String(), ref) || !strings.Contains(out.String(), "step 1") {
		t.Fatalf("checkpoints: code=%d out=%q", code, out)
	}

	// Terminal yokken --yes olmadan geri alma yapılmaz.
	e, _, errOut := env("", false)
	if code := run(ctx, []string{"rollback", "--workspace", repo, ref}, e); code != 2 || !strings.Contains(errOut.String(), "--yes") {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	// Etkileşimli ama "hayır".
	e, _, _ = env("h\n", true)
	if code := run(ctx, []string{"rollback", "--workspace", repo, ref}, e); code != 1 {
		t.Fatalf("declined rollback code=%d", code)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "f.txt")); string(b) != "v2\n" {
		t.Fatal("declined rollback changed files")
	}

	e, out, errOut = env("e\n", true)
	if code := run(ctx, []string{"rollback", "--workspace", repo, ref}, e); code != 0 {
		t.Fatalf("rollback code=%d stderr=%q", code, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "f.txt")); string(b) != "v1\n" {
		t.Fatalf("f.txt = %q", b)
	}
	if !strings.Contains(out.String(), "f.txt") || !strings.Contains(out.String(), "yedeklendi: "+gitpkg.RefPrefix+"manual/") {
		t.Fatalf("out = %q", out)
	}

	// Geri almanın kendisi de geri alınabilir: yedek checkpoint'e dön.
	backup := out.String()[strings.Index(out.String(), gitpkg.RefPrefix+"manual/"):]
	backup = strings.TrimSpace(backup)
	e, _, _ = env("", false)
	if code := run(ctx, []string{"rollback", "--workspace", repo, "--yes", backup}, e); code != 0 {
		t.Fatalf("undo rollback code=%d", code)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "f.txt")); string(b) != "v2\n" {
		t.Fatalf("after undo f.txt = %q", b)
	}
}
