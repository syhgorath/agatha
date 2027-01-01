package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/syhgorath/agatha/internal/git"
	"github.com/syhgorath/agatha/internal/store"
)

// Değişen dosyaların neden gösterilemediği ya da neyle karşılaştırıldığı.
const (
	DiffNoRepo  = "no_repo" // klasör git deposu değil; checkpoint alınmamış
	DiffExpired = "expired" // checkpoint'lerin saklama süresi doldu
	DiffNow     = "now"     // bitiş hali saklanmamış; şu anki hal ile karşılaştırıldı
)

// maxFilePatch, tek dosyanın gönderilen en uzun farkıdır, bayt.
const maxFilePatch = 64 << 10

// diff, oturumun ilk değişikliğinden önceki hal ile bitişteki hal arasında
// değişen dosyaları döner.
func (s *Server) diff(ctx context.Context, info store.SessionInfo) (Message, error) {
	m := Message{Type: TypeDiff, SessionID: info.ID}
	repo, err := git.New(ctx, info.Workspace, info.ID)
	if errors.Is(err, git.ErrNotRepo) {
		m.Note = DiffNoRepo
		return m, nil
	}
	if err != nil {
		return m, err
	}
	points, err := s.cfg.Store.SessionCheckpoints(ctx, info.ID)
	if err != nil || len(points) == 0 {
		return m, err
	}
	end := ""
	if last := points[len(points)-1]; last.Reason == store.CheckpointEnd {
		end = last.GitRef
	} else {
		m.Note = DiffNow
	}
	files, err := repo.Changes(ctx, points[0].GitRef, end)
	if errors.Is(err, git.ErrNoCheckpoint) {
		m.Note = DiffExpired
		return m, nil
	}
	if err != nil {
		return m, err
	}
	m.Files = fitFiles(files, maxHistoryBytes)
	m.Cut = len(m.Files) < len(files)
	return m, nil
}

// fitFiles, farkları JSON olarak limit bayta sığdırır. Sığmayan farkın yerine
// yalnızca dosyanın adı ve satır sayıları, onlar da sığmazsa ilk dosyalar kalır.
func fitFiles(files []git.FileDiff, limit int) []git.FileDiff {
	size := func(f git.FileDiff) int {
		b, _ := json.Marshal(f)
		return len(b) + 1
	}
	out := make([]git.FileDiff, 0, len(files))
	for _, f := range files { // önce adlar: büyük bir fark sonraki dosyaları gizlemesin
		f.Patch, f.Cut = "", f.Patch != ""
		if limit -= size(f); limit < 0 {
			break
		}
		out = append(out, f)
	}
	for i := range out {
		f := files[i]
		if len(f.Patch) > maxFilePatch {
			cut := f.Patch[:maxFilePatch]
			f.Patch, f.Cut = cut[:max(strings.LastIndexByte(cut, '\n'), 0)], true
		}
		if n := size(f) - size(out[i]); n <= limit {
			limit -= n
			out[i] = f
		}
	}
	return out
}
