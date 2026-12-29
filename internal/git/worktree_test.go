package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const wtID = "00000000000000aa"

func open(t *testing.T, workspace string) (*Checkpointer, *Worktree) {
	t.Helper()
	c, err := New(context.Background(), workspace, "sess1")
	if err != nil {
		t.Fatal(err)
	}
	w, err := c.OpenWorktree(context.Background(), wtID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close(context.Background()) })
	return c, w
}

// save, worktree'nin sonucunu kaydeder, worktree'yi kapatır ve sonucu döner.
func save(t *testing.T, c *Checkpointer, w *Worktree) Change {
	t.Helper()
	ctx := context.Background()
	if _, err := w.Save(ctx, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	ch, err := c.Change(ctx, wtID)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func TestWorktreeStartsFromCurrentStateAndLeavesUserStateAlone(t *testing.T) {
	repo, ctx := newRepo(t), context.Background()
	write(t, filepath.Join(repo, "a.txt"), "a2 (uncommitted)\n")
	write(t, filepath.Join(repo, "new.txt"), "untracked\n")
	write(t, filepath.Join(repo, "staged.txt"), "staged\n")
	sh(t, repo, "add", "staged.txt")
	// Depo hook'ları alt ajan için çalışmamalı.
	hook := filepath.Join(repo, ".git", "hooks", "post-checkout")
	write(t, hook, "#!/bin/sh\ntouch '"+filepath.Join(repo, "HOOK")+"'\n")
	os.Chmod(hook, 0o755)
	state := func() string {
		return sh(t, repo, "status", "--porcelain") + sh(t, repo, "branch", "-a") + sh(t, repo, "rev-parse", "HEAD") + sh(t, repo, "stash", "list")
	}
	before := state()

	c, w := open(t, repo)
	if read(t, filepath.Join(w.Root, "a.txt")) != "a2 (uncommitted)\n" || read(t, filepath.Join(w.Root, "new.txt")) != "untracked\n" {
		t.Fatal("worktree does not contain the uncommitted state")
	}
	if got := state(); got != before {
		t.Fatalf("user state changed:\n%s\nwant:\n%s", got, before)
	}
	// Açık bir worktree ana ajanın checkpoint'ine girmez.
	tree, err := c.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if files := sh(t, repo, "ls-tree", "-r", "--name-only", tree); strings.Contains(files, WorktreeDir) {
		t.Fatalf("worktree leaked into the checkpoint:\n%s", files)
	}

	if _, err := w.Checkpointer.Create(ctx, "step 1"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ := c.List(ctx, ""); len(list) != 0 {
		t.Fatalf("sub-agent checkpoints left behind: %+v", list)
	}
	if _, err := os.Stat(filepath.Join(repo, WorktreeDir)); !os.IsNotExist(err) {
		t.Fatal("worktree directory left behind")
	}
	if n := strings.Count(sh(t, repo, "worktree", "list"), "\n"); n != 0 || state() != before {
		t.Fatalf("not cleaned up: %s", state())
	}
}

func TestApplyChange(t *testing.T) {
	repo, ctx := newRepo(t), context.Background()
	c, w := open(t, repo)
	write(t, filepath.Join(w.Root, "a.txt"), "a1\nalt ajan\n")
	write(t, filepath.Join(w.Root, "dir/yeni.txt"), "yeni\n")
	os.Remove(filepath.Join(w.Root, "gone.txt"))
	ch := save(t, c, w)
	if !slices.Equal(ch.Files, []string{"a.txt", "dir/yeni.txt", "gone.txt"}) || ch.Added != 2 || ch.Removed != 1 || !ch.Complete ||
		!strings.Contains(ch.Diff, "+alt ajan") {
		t.Fatalf("change = %+v", ch)
	}
	if read(t, filepath.Join(repo, "a.txt")) != "a1\n" {
		t.Fatal("the user's file changed before the change was applied")
	}

	write(t, filepath.Join(repo, "user.txt"), "kullanıcı\n") // ilgisiz değişiklik kalmalı
	ref, _ := c.Create(ctx, "step")
	if err := c.CheckChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	files, err := c.ApplyChange(ctx, ch)
	if err != nil || !slices.Equal(files, ch.Files) {
		t.Fatalf("files=%v err=%v", files, err)
	}
	for path, want := range map[string]string{"a.txt": "a1\nalt ajan\n", "dir/yeni.txt": "yeni\n", "gone.txt": "<missing>", "user.txt": "kullanıcı\n"} {
		if got := read(t, filepath.Join(repo, path)); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if _, err := c.ApplyChange(ctx, ch); !errors.Is(err, ErrAlreadyApplied) {
		t.Fatalf("second apply: %v", err)
	}
	if _, err := c.Rollback(ctx, ref); err != nil || read(t, filepath.Join(repo, "a.txt")) != "a1\n" || read(t, filepath.Join(repo, "gone.txt")) != "keep me\n" {
		t.Fatalf("applied change cannot be rolled back: %v", err)
	}
}

// Kullanıcının dosyaları asla ezilmez: çakışmada hiçbir şey yazılmaz.
func TestApplyChangeConflicts(t *testing.T) {
	for name, c := range map[string]struct {
		child, user map[string]string
		conflict    string
	}{
		"same file":           {map[string]string{"a.txt": "alt\n", "b.txt": "b\n"}, map[string]string{"a.txt": "kullanıcı\n"}, "a.txt"},
		"file became a dir":   {map[string]string{"x/y.txt": "alt\n"}, map[string]string{"x": "kullanıcı\n"}, "x/y.txt"},
		"dir became a file":   {map[string]string{"x": "alt\n"}, map[string]string{"x/y.txt": "kullanıcı\n"}, "x"},
		"ignored by the user": {map[string]string{".gitignore": "", "build/o": "alt\n"}, map[string]string{"build/o": "kullanıcı\n"}, "build/o"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := newRepo(t)
			g, w := open(t, repo)
			for p, s := range c.child {
				write(t, filepath.Join(w.Root, p), s)
			}
			ch := save(t, g, w)
			for p, s := range c.user {
				write(t, filepath.Join(repo, p), s)
			}
			before := sh(t, repo, "status", "--porcelain", "--ignored")
			_, err := g.ApplyChange(context.Background(), ch)
			if err == nil || !strings.HasPrefix(err.Error(), "CONFLICT: ") || !strings.HasSuffix(err.Error(), ": "+c.conflict) {
				t.Fatalf("err = %v, want a conflict on %s only", err, c.conflict)
			}
			for p, s := range c.user {
				if got := read(t, filepath.Join(repo, p)); got != s {
					t.Errorf("%s = %q, want %q", p, got, s)
				}
			}
			if after := sh(t, repo, "status", "--porcelain", "--ignored"); after != before {
				t.Errorf("something was written:\n%s\nbefore:\n%s", after, before)
			}
		})
	}
}

// "*" adlı bir dosya git'e kalıp olarak gitmez; yoksa kullanıcının diğer
// değişiklikleri de alt ajanın başladığı hale dönerdi.
func TestApplyChangeTreatsNamesLiterally(t *testing.T) {
	repo := newRepo(t)
	c, w := open(t, repo)
	write(t, filepath.Join(w.Root, "*"), "yıldız\n")
	ch := save(t, c, w)
	write(t, filepath.Join(repo, "a.txt"), "kullanıcı\n")
	if _, err := c.ApplyChange(context.Background(), ch); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(repo, "a.txt")) != "kullanıcı\n" || read(t, filepath.Join(repo, "*")) != "yıldız\n" {
		t.Fatal("a file named * was treated as a pattern")
	}
}

func TestWorktreeInSubdirectoryWorkspace(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "sub/s.txt"), "s1\n")
	c, w := open(t, filepath.Join(repo, "sub"))
	if _, err := os.Stat(filepath.Join(repo, "sub", WorktreeDir)); err != nil {
		t.Fatal("worktree is outside the workspace")
	}
	write(t, filepath.Join(w.Root, "s.txt"), "s2\n")
	write(t, filepath.Join(w.Root, "../a.txt"), "dışarı\n") // workspace dışı: sonuca girmez
	ch := save(t, c, w)
	if !slices.Equal(ch.Files, []string{"s.txt"}) || !strings.Contains(ch.Diff, "+++ b/s.txt") {
		t.Fatalf("change = %+v", ch)
	}
	if _, err := c.ApplyChange(context.Background(), ch); err != nil || read(t, filepath.Join(repo, "sub/s.txt")) != "s2\n" || read(t, filepath.Join(repo, "a.txt")) != "a1\n" {
		t.Fatalf("err = %v", err)
	}
}

func TestWorktreeDirMustNotBeASymlink(t *testing.T) {
	repo, outside := newRepo(t), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(repo, WorktreeDir)); err != nil {
		t.Fatal(err)
	}
	c, _ := New(context.Background(), repo, "s")
	if _, err := c.OpenWorktree(context.Background(), wtID); err == nil {
		t.Fatal("worktree opened through a symlink")
	}
	if e, _ := os.ReadDir(outside); len(e) != 0 {
		t.Fatalf("wrote outside the workspace: %v", e)
	}
}

func TestSaveWithoutChangesAndIncomplete(t *testing.T) {
	repo, ctx := newRepo(t), context.Background()
	c, w := open(t, repo)
	if files, err := w.Save(ctx, true, ""); err != nil || files != nil {
		t.Fatalf("files=%v err=%v", files, err)
	}
	if _, err := c.Change(ctx, wtID); !errors.Is(err, ErrNoChange) {
		t.Fatalf("err = %v", err)
	}
	write(t, filepath.Join(w.Root, "a.txt"), "yarım\n")
	sh(t, w.Root, "commit", "-qam", "alt ajan commit'i") // commit'lese de sonuç kaybolmaz
	if _, err := w.Save(ctx, false, "test düştü"); err != nil {
		t.Fatal(err)
	}
	if ch, err := c.Change(ctx, wtID); err != nil || ch.Complete || ch.Note != "test düştü" || !slices.Equal(ch.Files, []string{"a.txt"}) {
		t.Fatalf("change=%+v err=%v", ch, err)
	}
	// Sonuçlar oturuma aittir ve kimlik bir referans adına kaçamaz.
	other, _ := New(ctx, repo, "sess2")
	if _, err := other.Change(ctx, wtID); !errors.Is(err, ErrNoChange) {
		t.Fatalf("another session sees the change: %v", err)
	}
	for _, id := range []string{"", "*", "../sess1/" + wtID} {
		if _, err := c.Change(ctx, id); !errors.Is(err, ErrNoChange) {
			t.Fatalf("id %q: err = %v", id, err)
		}
	}
	// Eski sonuçlar checkpoint'lerle birlikte silinir.
	if n, err := c.Prune(ctx, time.Hour); n != 0 || err != nil {
		t.Fatalf("fresh change pruned: %d %v", n, err)
	}
	c.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if n, err := c.Prune(ctx, time.Hour); n != 1 || err != nil {
		t.Fatalf("old change kept: %d %v", n, err)
	}
}

func TestPruneWorktrees(t *testing.T) {
	repo, ctx := newRepo(t), context.Background()
	c, w := open(t, repo) // sahibi (bu süreç) yaşıyor
	base := filepath.Join(repo, WorktreeDir)
	old := time.Now().Add(-48 * time.Hour)
	add := func(name, owner string, at time.Time) {
		write(t, filepath.Join(base, name, "tree/x"), "x")
		if owner != "" {
			write(t, filepath.Join(base, name, "owner"), owner)
			os.Chtimes(filepath.Join(base, name, "owner"), at, at)
		}
	}
	dead := fmt.Sprintf("%d\nMon Jan 1 00:00:00 1990\n", os.Getpid())
	add("00000000000000bb", dead, old)
	add("00000000000000cc", dead, time.Now())
	add("00000000000000dd", "", old)
	add("kullanici", dead, old)
	os.Chtimes(filepath.Join(w.dir, "owner"), old, old)

	n, err := c.PruneWorktrees(ctx, WorktreeRetention)
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	var left []string
	entries, _ := os.ReadDir(base)
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if !slices.Equal(left, []string{wtID, "00000000000000cc", "00000000000000dd", "kullanici"}) {
		t.Fatalf("left = %v", left)
	}
}
