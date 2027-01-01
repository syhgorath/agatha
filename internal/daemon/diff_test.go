package daemon_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/git"
	"github.com/syhgorath/agatha/internal/store"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestDiffShowsOnlyTheSessionsChanges(t *testing.T) {
	e := startDaemon(t, slow)
	gitIn(t, e.ws, "init", "-q")
	c, id := start(t, e)
	until(t, c, daemon.TypeApprovalRequest)
	if d := ask(t, e, daemon.Message{Type: daemon.TypeDiff, SessionID: id}); d.Type != daemon.TypeDiff || len(d.Files) != 0 || d.Note != "" {
		t.Errorf("before the first change = %+v", d)
	}
	approve(t, c, id)
	until(t, c, daemon.TypeResult)
	// Kullanıcı oturum bittikten sonra çalışmayı sürdürür.
	if err := os.WriteFile(filepath.Join(e.ws, "sonradan.txt"), []byte("benim\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := ask(t, e, daemon.Message{Type: daemon.TypeDiff, SessionID: id})
	if d.Note != "" || d.Cut || len(d.Files) != 1 {
		t.Fatalf("diff = %+v", d)
	}
	if f := d.Files[0]; f.Path != "main.go" || f.Status != git.FileModified || !strings.Contains(f.Patch, "-x := 1\n+x := 2") {
		t.Errorf("file = %+v", f)
	}

	// Bitişi saklanmamış (ör. çökmüş) oturum: şu anki hal, bunu söyleyerek.
	if _, err := e.store.DB().Exec(`DELETE FROM checkpoints WHERE reason = ?`, store.CheckpointEnd); err != nil {
		t.Fatal(err)
	}
	if d := ask(t, e, daemon.Message{Type: daemon.TypeDiff, SessionID: id}); d.Note != daemon.DiffNow || len(d.Files) != 2 {
		t.Errorf("without an end = %+v", d)
	}
	for _, ref := range strings.Fields(gitIn(t, e.ws, "for-each-ref", "--format=%(refname)", git.RefPrefix)) {
		gitIn(t, e.ws, "update-ref", "-d", ref)
	}
	if d := ask(t, e, daemon.Message{Type: daemon.TypeDiff, SessionID: id}); d.Note != daemon.DiffExpired || len(d.Files) != 0 {
		t.Errorf("after the checkpoints expired = %+v", d)
	}
}

func TestDiffOutsideARepo(t *testing.T) {
	e := startDaemon(t, slow)
	c, id := start(t, e)
	until(t, c, daemon.TypeApprovalRequest)
	approve(t, c, id)
	until(t, c, daemon.TypeResult)
	if d := ask(t, e, daemon.Message{Type: daemon.TypeDiff, SessionID: id}); d.Note != daemon.DiffNoRepo {
		t.Errorf("diff = %+v", d)
	}
}
