package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/syhgorath/agatha/internal/proc"
)

const (
	// ChangePrefix, alt ajanların henüz uygulanmamış sonuçlarının referans ön
	// ekidir: refs/agentd/subagents/<ana oturum>/<alt ajan>. Commit'in tek
	// ebeveyni alt ajanın başladığı haldir; "git show <ref>" farkı gösterir.
	ChangePrefix = "refs/agentd/subagents/"
	// WorktreeDir, workspace içinde geçici worktree'lerin açıldığı dizindir.
	WorktreeDir = ".agent-worktrees"
	// WorktreeRetention, çökmüş bir oturumdan kalan worktree'nin saklanma
	// süresidir (docs/specs/configuration-schema.md: worktree_orphan_prune_hours).
	WorktreeRetention = 24 * time.Hour

	changeComplete   = "agentd sub-agent change"
	changeIncomplete = "agentd sub-agent change (incomplete)"
)

var (
	// ErrNoChange, kimliği verilen alt ajan sonucu yoksa döner.
	ErrNoChange = errors.New("NOT_FOUND: no sub-agent change has this change_id. Use the change_id from a spawn_subagent report; if there is none, start the sub-agent first or make the change yourself")
	// ErrAlreadyApplied, sonuç zaten workspace'te olduğunda döner.
	ErrAlreadyApplied = errors.New("ALREADY_APPLIED: the workspace already contains these changes")

	changeID = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
)

// Worktree, bir alt ajanın kullanıcının dosyalarından yalıtılmış çalışma alanıdır.
type Worktree struct {
	Root         string        // alt ajanın workspace kökü
	Checkpointer *Checkpointer // alt ajanın kendi adımları için

	parent *Checkpointer
	id     string
	dir    string // <workspace>/.agent-worktrees/<id>
	base   string // başlangıç hali (commit)
}

// Change, bir alt ajanın kaydedilmiş sonucudur.
type Change struct {
	ID             string
	Ref            string
	Files          []string // workspace'e göre
	Added, Removed int
	Diff           string
	Complete       bool   // alt ajan işini bitirdi
	Note           string // kullanıcıya uyarı (ör. testler düştü)
}

func (c *Checkpointer) workspace() string {
	return filepath.Join(c.top, filepath.FromSlash(c.pathspec))
}

// OpenWorktree, workspace'in şu anki halinden (commit'lenmemiş değişiklikler
// dahil) yeni bir worktree açar. Kullanıcının dallarına, index'ine ve
// .gitignore'una dokunmaz; depo hook'ları çalıştırılmaz.
func (c *Checkpointer) OpenWorktree(ctx context.Context, id string) (_ *Worktree, err error) {
	if !changeID.MatchString(id) {
		return nil, fmt.Errorf("invalid worktree id %q", id)
	}
	c.wtMu.Lock()
	defer c.wtMu.Unlock()
	base, err := c.commitSnapshot(ctx, "agentd sub-agent base")
	if err != nil {
		return nil, err
	}
	parent, err := worktreeBase(c.workspace())
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, err
	}
	w := &Worktree{parent: c, id: id, dir: filepath.Join(parent, id), base: base}
	if err := os.Mkdir(w.dir, 0o755); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			w.close(ctx)
		}
	}()
	// Dizin kendini yok sayar: ana ajanın checkpoint'lerine ve kullanıcının
	// "git status" çıktısına girmez.
	if err := os.WriteFile(filepath.Join(w.dir, ".gitignore"), []byte("*\n"), 0o644); err != nil {
		return nil, err
	}
	started, _ := proc.StartTime(os.Getpid())
	if err := os.WriteFile(filepath.Join(w.dir, "owner"), []byte(fmt.Sprintf("%d\n%s\n", os.Getpid(), started)), 0o644); err != nil {
		return nil, err
	}
	tree := filepath.Join(w.dir, "tree")
	if _, err := c.git(ctx, nil, nil, "-c", "core.hooksPath=/dev/null", "worktree", "add", "--quiet", "--detach", tree, base); err != nil {
		return nil, err
	}
	w.Checkpointer = &Checkpointer{top: tree, pathspec: c.pathspec, sessionID: id, now: c.now}
	w.Root = w.Checkpointer.workspace()
	return w, os.MkdirAll(w.Root, 0o755) // boş (izlenmeyen) bir workspace ağaçta yoktur
}

// worktreeBase, worktree dizininin yolunu döner. Depodaki bir sembolik link
// worktree'leri workspace dışına yönlendiremez.
func worktreeBase(workspace string) (string, error) {
	base := filepath.Join(workspace, WorktreeDir)
	info, err := os.Lstat(base)
	switch {
	case os.IsNotExist(err):
		return base, nil
	case err != nil:
		return "", err
	case !info.IsDir():
		return "", fmt.Errorf("%s is not a directory", WorktreeDir)
	}
	return base, nil
}

// Diff, alt ajanın şu ana kadarki değişikliklerinin farkını döner.
func (w *Worktree) Diff(ctx context.Context) (string, error) {
	tree, err := w.Checkpointer.snapshot(ctx)
	if err != nil {
		return "", err
	}
	return w.parent.diffText(ctx, w.base, tree)
}

// Files, alt ajanın değiştirdiği dosyaları (workspace'e göre) döner.
func (w *Worktree) Files(ctx context.Context) ([]string, error) {
	tree, err := w.Checkpointer.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return w.files(ctx, tree)
}

func (w *Worktree) files(ctx context.Context, tree string) ([]string, error) {
	diff, err := w.parent.nameStatus(ctx, w.base, tree)
	if err != nil {
		return nil, err
	}
	files := make([]string, len(diff))
	for i, d := range diff {
		files[i] = w.parent.relToWorkspace(d.path)
	}
	return files, nil
}

// Save, alt ajanın değişikliklerini ana oturumun altında bir referansa yazar
// ve değişen dosyaları döner. Değişiklik yoksa hiçbir şey yazmaz.
func (w *Worktree) Save(ctx context.Context, complete bool, note string) ([]string, error) {
	tree, err := w.Checkpointer.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	files, err := w.files(ctx, tree)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	subject := changeComplete
	if !complete {
		subject = changeIncomplete
	}
	commit, err := w.parent.git(ctx, identityEnv(w.parent.now()), nil, "commit-tree", tree, "-p", w.base, "-m", subject+"\n\n"+note)
	if err != nil {
		return nil, err
	}
	_, err = w.parent.git(ctx, nil, nil, "update-ref", ChangePrefix+w.parent.sessionID+"/"+w.id, strings.TrimSpace(commit))
	return files, err
}

// Close, worktree'yi ve alt ajanın kendi checkpoint'lerini siler. Save ile
// kaydedilen sonuç kalır.
func (w *Worktree) Close(ctx context.Context) error {
	w.parent.wtMu.Lock()
	defer w.parent.wtMu.Unlock()
	return w.close(ctx)
}

func (w *Worktree) close(ctx context.Context) error {
	if refs, err := w.parent.List(ctx, w.id); err == nil {
		for _, r := range refs {
			_, _ = w.parent.git(ctx, nil, nil, "update-ref", "-d", r.Ref)
		}
	}
	return w.parent.removeWorktree(ctx, w.dir)
}

func (c *Checkpointer) removeWorktree(ctx context.Context, dir string) error {
	// Hata önemsiz: kayıt yoksa ya da dizin eksikse aşağıda yine silinir.
	_, _ = c.git(ctx, nil, nil, "worktree", "remove", "--force", filepath.Join(dir, "tree"))
	err := os.RemoveAll(dir)
	_ = os.Remove(filepath.Dir(dir)) // yalnızca boşsa silinir
	return err
}

// PruneWorktrees, sahibi olan süreç ölmüş ve olderThan'dan eski worktree'leri
// siler. Yalnızca OpenWorktree'nin açtığı dizinlere dokunur; kullanıcının
// kendi worktree'lerini de etkileyeceği için "git worktree prune" çağrılmaz.
func (c *Checkpointer) PruneWorktrees(ctx context.Context, olderThan time.Duration) (int, error) {
	base, err := worktreeBase(c.workspace())
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(base)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range entries {
		dir := filepath.Join(base, e.Name())
		info, err := os.Stat(filepath.Join(dir, "owner"))
		if err != nil || !e.IsDir() || !changeID.MatchString(e.Name()) || c.now().Sub(info.ModTime()) <= olderThan {
			continue
		}
		owner, _ := os.ReadFile(filepath.Join(dir, "owner"))
		pid, started, _ := strings.Cut(strings.TrimSpace(string(owner)), "\n")
		if p, err := strconv.Atoi(pid); err == nil && proc.Alive(p, started) {
			continue
		}
		if err := c.removeWorktree(ctx, dir); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// pruneChanges, cutoff'tan eski alt ajan sonuçlarını siler.
func (c *Checkpointer) pruneChanges(ctx context.Context, cutoff time.Time) (int, error) {
	out, err := c.git(ctx, nil, nil, "for-each-ref", "--format=%(refname) %(committerdate:unix)", ChangePrefix)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		ref, stamp, ok := strings.Cut(l, " ")
		sec, err := strconv.ParseInt(stamp, 10, 64)
		if !ok || err != nil || !time.Unix(sec, 0).Before(cutoff) {
			continue
		}
		if _, err := c.git(ctx, nil, nil, "update-ref", "-d", ref); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Change, bu oturumun bir alt ajan sonucunu döner.
func (c *Checkpointer) Change(ctx context.Context, id string) (Change, error) {
	ch := Change{ID: id, Ref: ChangePrefix + c.sessionID + "/" + id}
	if !changeID.MatchString(id) {
		return ch, ErrNoChange
	}
	msg, err := c.git(ctx, nil, nil, "for-each-ref", "--format=%(contents)", ch.Ref)
	if err != nil {
		return ch, err
	}
	if strings.TrimSpace(msg) == "" {
		return ch, ErrNoChange
	}
	subject, note, _ := strings.Cut(msg, "\n")
	ch.Complete, ch.Note = subject == changeComplete, strings.TrimSpace(note)

	base := ch.Ref + "^1"
	diff, err := c.nameStatus(ctx, base, ch.Ref)
	if err != nil {
		return ch, err
	}
	for _, d := range diff {
		ch.Files = append(ch.Files, c.relToWorkspace(d.path))
	}
	stat, err := c.git(ctx, nil, nil, "diff", "--numstat", "--no-renames", "--no-ext-diff", "--no-textconv", base, ch.Ref, "--", c.pathspec)
	if err != nil {
		return ch, err
	}
	for _, l := range strings.Split(stat, "\n") {
		if f := strings.Fields(l); len(f) >= 3 { // ikili dosyada "-"
			a, _ := strconv.Atoi(f[0])
			r, _ := strconv.Atoi(f[1])
			ch.Added, ch.Removed = ch.Added+a, ch.Removed+r
		}
	}
	ch.Diff, err = c.diffText(ctx, base, ch.Ref)
	return ch, err
}

// CheckChange, sonucun hiçbir kullanıcı değişikliğini ezmeden
// uygulanabileceğini doğrular.
func (c *Checkpointer) CheckChange(ctx context.Context, ch Change) error {
	_, err := c.planChange(ctx, ch)
	return err
}

// ApplyChange, sonucu workspace'e yazar ve yazılan dosyaları döner. Alt ajan
// başladıktan sonra değişmiş bir dosya varsa hiçbir şey yazmaz.
func (c *Checkpointer) ApplyChange(ctx context.Context, ch Change) ([]string, error) {
	// Bir plan çalışırken başka bir alt ajanın worktree'si açılıyor olabilir;
	// yarısı yazılmış bir halden başlamamalı.
	c.wtMu.Lock()
	defer c.wtMu.Unlock()
	plan, err := c.planChange(ctx, ch)
	if err != nil {
		return nil, err
	}
	return c.restore(ctx, ch.Ref, plan)
}

// planChange, sonuçtan şu anki hale farkın alt ajanın dokunduğu kısmını döner.
func (c *Checkpointer) planChange(ctx context.Context, ch Change) ([]fileStatus, error) {
	current, err := c.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	mine, err := c.nameStatus(ctx, ch.Ref+"^1", ch.Ref)
	if err != nil {
		return nil, err
	}
	theirs, err := c.nameStatus(ctx, ch.Ref+"^1", current)
	if err != nil {
		return nil, err
	}
	remaining, err := c.nameStatus(ctx, ch.Ref, current)
	if err != nil {
		return nil, err
	}
	var plan []fileStatus
	var conflicts []string
	for _, d := range remaining {
		if !slices.ContainsFunc(mine, func(m fileStatus) bool { return m.path == d.path }) {
			continue // alt ajan dokunmadı
		}
		plan = append(plan, d)
		conflict := slices.ContainsFunc(theirs, func(t fileStatus) bool { return t.path == d.path })
		if strings.HasPrefix(d.status, "D") {
			// Şu anki halde görünmüyor ama diskte varsa .gitignore'dadır ya da
			// yolun bir kısmı artık dosya/klasör değişmiştir:
			// yazmak, checkpoint'le geri alınamayacak bir dosyayı ezerdi.
			if _, err := os.Lstat(filepath.Join(c.top, filepath.FromSlash(d.path))); !os.IsNotExist(err) {
				conflict = true
			}
		}
		if conflict {
			conflicts = append(conflicts, c.relToWorkspace(d.path))
		}
	}
	switch {
	case len(conflicts) > 0:
		return nil, fmt.Errorf("CONFLICT: nothing was applied, because these files changed in the workspace after the sub-agent started or would overwrite an ignored file: %s", strings.Join(conflicts, ", "))
	case len(plan) == 0:
		return nil, ErrAlreadyApplied
	}
	return plan, nil
}

func (c *Checkpointer) diffText(ctx context.Context, from, to string) (string, error) {
	// Ön ekler ve yol yazımı kullanıcının git ayarına bağlı kalmasın: fark
	// SplitDiff ile ayrıştırılır, Türkçe dosya adları da okunur görünür.
	args := []string{"-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames",
		"--src-prefix=a/", "--dst-prefix=b/"}
	if c.pathspec != "." {
		args = append(args, "--relative="+c.pathspec+"/")
	}
	return c.git(ctx, nil, nil, append(args, from, to, "--", c.pathspec)...)
}
