package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, content string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

func newRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := t.TempDir()
	sh(t, repo, "init", "-q", "-b", "main")
	write(t, filepath.Join(repo, "a.txt"), "a1\n")
	write(t, filepath.Join(repo, "gone.txt"), "keep me\n")
	write(t, filepath.Join(repo, ".gitignore"), "build/\n")
	sh(t, repo, "add", "-A")
	sh(t, repo, "commit", "-q", "-m", "init")
	return repo
}

func TestCreateAndRollbackLeavesUserStateAlone(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()

	// Kullanıcının kendi durumu: staged bir değişiklik ve bir stash.
	write(t, filepath.Join(repo, "staged.txt"), "staged\n")
	sh(t, repo, "add", "staged.txt")
	write(t, filepath.Join(repo, "a.txt"), "a2 (user, uncommitted)\n")
	headBefore := sh(t, repo, "rev-parse", "HEAD")
	indexBefore := sh(t, repo, "diff", "--cached", "--name-status")

	c, err := New(ctx, repo, "sess1")
	if err != nil {
		t.Fatal(err)
	}
	ref, err := c.Create(ctx, "step 1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ref, RefPrefix+"sess1/") {
		t.Fatalf("ref = %s", ref)
	}

	// Ajanın değişiklikleri: değiştir, sil, ekle, yok sayılan dosya oluştur.
	write(t, filepath.Join(repo, "a.txt"), "a3 (agent)\n")
	os.Remove(filepath.Join(repo, "gone.txt"))
	write(t, filepath.Join(repo, "new/created.txt"), "agent file\n")
	write(t, filepath.Join(repo, "build/out.bin"), "ignored\n")

	changed, err := c.Rollback(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(changed, ","); got != "a.txt,gone.txt,new/created.txt" {
		t.Fatalf("changed = %s", got)
	}
	if read(t, filepath.Join(repo, "a.txt")) != "a2 (user, uncommitted)\n" {
		t.Fatalf("a.txt = %q (checkpoint must hold the uncommitted state)", read(t, filepath.Join(repo, "a.txt")))
	}
	if read(t, filepath.Join(repo, "gone.txt")) != "keep me\n" {
		t.Fatal("deleted file not restored")
	}
	if _, err := os.Stat(filepath.Join(repo, "new/created.txt")); !os.IsNotExist(err) {
		t.Fatal("added file not removed")
	}
	if read(t, filepath.Join(repo, "build/out.bin")) != "ignored\n" {
		t.Fatal("ignored file must not be touched")
	}

	if sh(t, repo, "rev-parse", "HEAD") != headBefore {
		t.Fatal("HEAD moved")
	}
	if sh(t, repo, "diff", "--cached", "--name-status") != indexBefore {
		t.Fatal("user's index changed")
	}
	if sh(t, repo, "stash", "list") != "" {
		t.Fatal("stash used")
	}
}

func TestWorkspaceSubdirOnly(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	ws := filepath.Join(repo, "svc")
	write(t, filepath.Join(ws, "main.go"), "v1\n")
	sh(t, repo, "add", "-A")
	sh(t, repo, "commit", "-q", "-m", "svc")

	c, err := New(ctx, ws, "s")
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := c.Create(ctx, "x")
	write(t, filepath.Join(ws, "main.go"), "v2\n")
	write(t, filepath.Join(repo, "a.txt"), "outside workspace\n")

	changed, err := c.Rollback(ctx, ref)
	if err != nil || strings.Join(changed, ",") != "main.go" {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if read(t, filepath.Join(ws, "main.go")) != "v1\n" || read(t, filepath.Join(repo, "a.txt")) != "outside workspace\n" {
		t.Fatal("rollback must only touch the workspace")
	}
}

func TestUnbornRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip()
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	repo := t.TempDir()
	sh(t, repo, "init", "-q")
	write(t, filepath.Join(repo, "x.txt"), "1\n")
	ctx := context.Background()
	c, err := New(ctx, repo, "s")
	if err != nil {
		t.Fatal(err)
	}
	ref, err := c.Create(ctx, "first")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(repo, "x.txt"), "2\n")
	if _, err := c.Rollback(ctx, ref); err != nil || read(t, filepath.Join(repo, "x.txt")) != "1\n" {
		t.Fatalf("err=%v content=%q", err, read(t, filepath.Join(repo, "x.txt")))
	}
}

func TestListPruneAndValidation(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	c, _ := New(ctx, repo, "s1")
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return base }
	old, _ := c.Create(ctx, "old")
	c.now = func() time.Time { return base.Add(10 * 24 * time.Hour) }
	recent, _ := c.Create(ctx, "recent")

	list, err := c.List(ctx, "s1")
	if err != nil || len(list) != 2 || list[0].Ref != recent || list[1].Ref != old || list[0].Reason != "recent" {
		t.Fatalf("list=%+v err=%v", list, err)
	}
	n, err := c.Prune(ctx, 7*24*time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("pruned %d, err %v", n, err)
	}
	if list, _ := c.List(ctx, ""); len(list) != 1 || list[0].Ref != recent {
		t.Fatalf("after prune: %+v", list)
	}

	if _, err := c.Rollback(ctx, "refs/heads/main"); err == nil {
		t.Fatal("non-checkpoint ref must be rejected")
	}
	if _, err := c.Rollback(ctx, RefPrefix+"s1/123"); err == nil {
		t.Fatal("missing checkpoint must fail")
	}
}

func TestNotRepo(t *testing.T) {
	if _, err := New(context.Background(), t.TempDir(), "s"); !errors.Is(err, ErrNotRepo) {
		t.Fatalf("err = %v", err)
	}
}
