// Package git, workspace'in git checkpoint'lerini alır ve geri yükler.
//
// Checkpoint, kullanıcının çalışma ağacına, index'ine ya da stash'ine
// dokunmadan alınır: workspace'in o anki hali geçici bir index ile ağaca
// (tree) yazılır, bir commit nesnesine sarılır ve
// refs/agentd/checkpoints/<session>/<unix-nano> referansında saklanır.
// .gitignore'daki dosyalar checkpoint'e girmez ve geri yüklenmez.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// RefPrefix, checkpoint referanslarının ön ekidir.
const RefPrefix = "refs/agentd/checkpoints/"

// ErrNotRepo, workspace bir git deposunun içinde değilse döner.
var ErrNotRepo = errors.New("workspace is not inside a git repository")

// Checkpoint, tek bir kurtarma noktasıdır.
type Checkpoint struct {
	Ref       string
	Commit    string
	SessionID string
	Created   time.Time
	Reason    string
}

// Checkpointer, bir workspace'in checkpoint'lerini yönetir.
type Checkpointer struct {
	top       string // deponun kök dizini
	pathspec  string // workspace'in depo köküne göre yolu ("." kökün kendisi)
	sessionID string
	now       func() time.Time
	wtMu      sync.Mutex // worktree açma/kapama ve sonuç uygulama; paralel alt ajanlar aynı Checkpointer'ı paylaşır
}

// New, workspace'i içeren depoyu bulur. Depo yoksa ErrNotRepo döner.
func New(ctx context.Context, workspace, sessionID string) (*Checkpointer, error) {
	real, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return nil, err
	}
	out, err := run(ctx, real, nil, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, ErrNotRepo
	}
	top, err := filepath.EvalSymlinks(strings.TrimSpace(out))
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(top, real)
	if err != nil {
		return nil, err
	}
	return &Checkpointer{top: top, pathspec: filepath.ToSlash(rel), sessionID: sessionID, now: time.Now}, nil
}

// Create, workspace'in şu anki halinin checkpoint'ini alır ve referansını döner.
func (c *Checkpointer) Create(ctx context.Context, reason string) (string, error) {
	commit, err := c.commitSnapshot(ctx, "agentd checkpoint: "+reason)
	if err != nil {
		return "", err
	}
	ref := fmt.Sprintf("%s%s/%d", RefPrefix, c.sessionID, c.now().UnixNano())
	if _, err := c.git(ctx, nil, nil, "update-ref", ref, commit); err != nil {
		return "", err
	}
	return ref, nil
}

// commitSnapshot, workspace'in şu anki halini referanssız bir commit'e yazar.
func (c *Checkpointer) commitSnapshot(ctx context.Context, message string) (string, error) {
	tree, err := c.snapshot(ctx)
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree", tree, "-m", message}
	if head, err := c.git(ctx, nil, nil, "rev-parse", "--verify", "-q", "HEAD"); err == nil {
		args = append(args, "-p", strings.TrimSpace(head))
	}
	commit, err := c.git(ctx, identityEnv(c.now()), nil, args...)
	return strings.TrimSpace(commit), err
}

// Rollback, workspace'i ref'teki hale döndürür: değişen ve silinen dosyalar
// geri yüklenir, checkpoint'ten sonra eklenen dosyalar silinir. Geri alınan
// yolları (workspace'e göre) döner.
func (c *Checkpointer) Rollback(ctx context.Context, ref string) ([]string, error) {
	if !strings.HasPrefix(ref, RefPrefix) {
		return nil, fmt.Errorf("not an agentd checkpoint ref: %s", ref)
	}
	if _, err := c.git(ctx, nil, nil, "rev-parse", "--verify", "-q", ref+"^{commit}"); err != nil {
		return nil, fmt.Errorf("checkpoint not found: %s", ref)
	}
	current, err := c.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	diff, err := c.nameStatus(ctx, ref+"^{tree}", current)
	if err != nil {
		return nil, err
	}
	return c.restore(ctx, ref, diff)
}

// fileStatus, iki ağaç arasında farklı olan bir yoldur (depo köküne göre).
type fileStatus struct{ status, path string }

func (c *Checkpointer) nameStatus(ctx context.Context, from, to string) ([]fileStatus, error) {
	out, err := c.git(ctx, nil, nil, "diff", "--name-status", "--no-renames", "-z", from, to, "--", c.pathspec)
	if err != nil {
		return nil, err
	}
	var list []fileStatus
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		list = append(list, fileStatus{fields[i], fields[i+1]})
	}
	return list, nil
}

// restore, source'tan şu anki hale olan farkın (diff) yollarını source'taki
// hale getirir ve bu yolları workspace'e göre döner.
func (c *Checkpointer) restore(ctx context.Context, source string, diff []fileStatus) ([]string, error) {
	var restore bytes.Buffer
	var changed []string
	for _, d := range diff {
		changed = append(changed, c.relToWorkspace(d.path))
		if strings.HasPrefix(d.status, "A") { // source'ta yok
			if err := os.Remove(filepath.Join(c.top, filepath.FromSlash(d.path))); err != nil && !os.IsNotExist(err) {
				return changed, err
			}
			continue
		}
		restore.WriteString(d.path)
		restore.WriteByte(0)
	}
	if restore.Len() > 0 {
		if _, err := c.git(ctx, nil, &restore, "restore", "--source="+source, "--worktree",
			"--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

// List, checkpoint'leri en yeniden eskiye döner. sessionID boşsa hepsini.
func (c *Checkpointer) List(ctx context.Context, sessionID string) ([]Checkpoint, error) {
	prefix := RefPrefix
	if sessionID != "" {
		prefix += sessionID + "/"
	}
	out, err := c.git(ctx, nil, nil, "for-each-ref", "--sort=-refname",
		"--format=%(refname)%00%(objectname)%00%(contents:subject)", prefix)
	if err != nil {
		return nil, err
	}
	var list []Checkpoint
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		parts := strings.Split(line, "\x00")
		if len(parts) != 3 {
			continue
		}
		rest := strings.TrimPrefix(parts[0], RefPrefix)
		sess, stamp, ok := strings.Cut(rest, "/")
		if !ok {
			continue
		}
		nanos, _ := strconv.ParseInt(stamp, 10, 64)
		list = append(list, Checkpoint{Ref: parts[0], Commit: parts[1], SessionID: sess,
			Created: time.Unix(0, nanos), Reason: strings.TrimPrefix(parts[2], "agentd checkpoint: ")})
	}
	// Oturumlar arasında da en yeniden eskiye.
	sort.Slice(list, func(i, j int) bool { return list[i].Created.After(list[j].Created) })
	return list, nil
}

// Prune, olderThan'dan eski checkpoint'leri ve alt ajan sonuçlarını siler,
// silinen referans sayısını döner.
func (c *Checkpointer) Prune(ctx context.Context, olderThan time.Duration) (int, error) {
	list, err := c.List(ctx, "")
	if err != nil {
		return 0, err
	}
	cutoff := c.now().Add(-olderThan)
	n := 0
	for _, cp := range list {
		if cp.Created.Before(cutoff) {
			if _, err := c.git(ctx, nil, nil, "update-ref", "-d", cp.Ref); err != nil {
				return n, err
			}
			n++
		}
	}
	m, err := c.pruneChanges(ctx, cutoff)
	return n + m, err
}

// snapshot, workspace'in şu anki halini geçici bir index üzerinden ağaca yazar.
// Workspace dışındaki yollar HEAD'deki haliyle kalır.
func (c *Checkpointer) snapshot(ctx context.Context) (string, error) {
	dir, err := os.MkdirTemp("", "agentd-index-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
	if _, err := c.git(ctx, nil, nil, "rev-parse", "--verify", "-q", "HEAD"); err == nil {
		if _, err := c.git(ctx, env, nil, "read-tree", "HEAD"); err != nil {
			return "", err
		}
	}
	if _, err := c.git(ctx, env, nil, "add", "-A", "--", c.pathspec); err != nil {
		return "", err
	}
	tree, err := c.git(ctx, env, nil, "write-tree")
	return strings.TrimSpace(tree), err
}

func (c *Checkpointer) relToWorkspace(repoPath string) string {
	if c.pathspec == "." {
		return repoPath
	}
	return strings.TrimPrefix(repoPath, c.pathspec+"/")
}

func (c *Checkpointer) git(ctx context.Context, env []string, stdin *bytes.Buffer, args ...string) (string, error) {
	return run(ctx, c.top, env, stdin, args...)
}

func run(ctx context.Context, dir string, env []string, stdin *bytes.Buffer, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0",
		"GIT_LITERAL_PATHSPECS=1") // adı "*" olan bir dosya kalıp sayılmasın
	cmd.Env = append(cmd.Env, env...)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

func identityEnv(t time.Time) []string {
	date := t.UTC().Format(time.RFC3339)
	return []string{
		"GIT_AUTHOR_NAME=agentd", "GIT_AUTHOR_EMAIL=agentd@localhost", "GIT_AUTHOR_DATE=" + date,
		"GIT_COMMITTER_NAME=agentd", "GIT_COMMITTER_EMAIL=agentd@localhost", "GIT_COMMITTER_DATE=" + date,
	}
}
