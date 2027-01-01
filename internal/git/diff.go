package git

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrNoCheckpoint, referans silinmişse (ör. saklama süresi dolunca) döner.
var ErrNoCheckpoint = errors.New("checkpoint not found")

// FileDiff, tek bir dosyanın değişikliğidir.
type FileDiff struct {
	Path    string `json:"path"`
	Status  string `json:"status"` // FileAdded | FileDeleted | FileModified
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
	Binary  bool   `json:"binary,omitempty"`
	Patch   string `json:"patch,omitempty"` // ilk "@@" satırından başlar
	Cut     bool   `json:"cut,omitempty"`   // Patch'in sonu çıkarıldı
}

const (
	FileAdded    = "added"
	FileDeleted  = "deleted"
	FileModified = "modified"
)

// Changes, iki checkpoint arasında değişen dosyaları döner. to boşsa
// workspace'in şu anki hali alınır.
func (c *Checkpointer) Changes(ctx context.Context, from, to string) ([]FileDiff, error) {
	refs := []string{from}
	if to != "" {
		refs = append(refs, to)
	}
	for _, ref := range refs {
		if !strings.HasPrefix(ref, RefPrefix) {
			return nil, fmt.Errorf("not an agentd checkpoint ref: %s", ref)
		}
		if _, err := c.git(ctx, nil, nil, "rev-parse", "--verify", "-q", ref+"^{commit}"); err != nil {
			return nil, fmt.Errorf("%w: %s", ErrNoCheckpoint, ref)
		}
	}
	if to == "" {
		tree, err := c.snapshot(ctx)
		if err != nil {
			return nil, err
		}
		to = tree
	}
	text, err := c.diffText(ctx, from, to)
	if err != nil {
		return nil, err
	}
	return SplitDiff(text), nil
}

// SplitDiff, diffText'in ürettiği farkı dosyalara ayırır. İçerik satırları her
// zaman ' ', '+', '-' ya da '\' ile başladığı için bir dosyanın içinde geçen
// "diff --git" yeni dosya sayılmaz.
func SplitDiff(text string) []FileDiff {
	var out []FileDiff
	var patch []string
	flush := func() {
		if len(out) > 0 {
			out[len(out)-1].Patch = strings.Join(patch, "\n")
		}
		patch = nil
	}
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if names, ok := strings.CutPrefix(line, "diff --git "); ok {
			flush()
			out = append(out, FileDiff{Path: diffPath(names), Status: FileModified})
			continue
		}
		if len(out) == 0 {
			continue
		}
		f := &out[len(out)-1]
		if patch == nil && !strings.HasPrefix(line, "@@") { // dosya başlığı
			switch {
			case strings.HasPrefix(line, "new file mode"):
				f.Status = FileAdded
			case strings.HasPrefix(line, "deleted file mode"):
				f.Status = FileDeleted
			case strings.HasPrefix(line, "Binary files "):
				f.Binary = true
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "+"):
			f.Added++
		case strings.HasPrefix(line, "-"):
			f.Deleted++
		}
		patch = append(patch, line)
	}
	flush()
	return out
}

// diffPath, "a/yol b/yol" başlığından yolu okur. Yeniden adlandırma kapalı
// olduğu için iki taraf aynıdır; yol boşluk içerebilir, özel karakter
// içeriyorsa git ikisini de tırnaklar.
func diffPath(names string) string {
	half := names[:len(names)/2]
	if q, err := strconv.Unquote(half); err == nil {
		half = q
	}
	return strings.TrimPrefix(half, "a/")
}
