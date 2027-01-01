package fs

import (
	"crypto/sha256"
	"errors"
	"os"
	"sync"
)

// Seen, modelin dosyaları en son hangi haliyle gördüğünü tutar. Model bir
// işlevin eski halini gönderdiğinde edit_file işlevin tamamını değiştirebilir
// (bkz. guessedDecl, wholeDecl); dosya okunduktan sonra kullanıcı onu
// değiştirdiyse bu, kullanıcının satırlarını silerdi.
type Seen struct {
	mu      sync.Mutex
	files   map[string][sha256.Size]byte
	resumed bool
}

// Resumed, oturumun sürdürüldüğünü söyler: model dosyaları önceki çalışmada
// okudu, o zamandan beri değişip değişmedikleri bilinmez.
func (s *Seen) Resumed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resumed = true
}

func (s *Seen) read(path string, sum [sha256.Size]byte) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files == nil {
		s.files = map[string][sha256.Size]byte{}
	}
	s.files[path] = sum
}

// wrote, modelin kendi düzenlemesini işler. Öncesinde modelin görmediği bir
// değişiklik varsa dosya bayat kalır.
func (s *Seen) wrote(path, before, after string) {
	if s == nil || s.stale(path, before) {
		return
	}
	s.mu.Lock()
	_, known := s.files[path]
	s.mu.Unlock()
	if known || before == "" {
		s.read(path, sha256.Sum256([]byte(after)))
	}
}

// stale, dosyanın modelin gördüğünden farklı olabileceğini söyler. Bu
// oturumda hiç okunmamış dosya bayat sayılmaz.
func (s *Seen) stale(path, content string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sum, known := s.files[path]
	if !known {
		return s.resumed && content != ""
	}
	return sum != sha256.Sum256([]byte(content))
}

const msgStale = "The file may have changed after you last read it, for example because the user edited it. Keep those changes: call read_file again and copy old_text from its current lines."

// errChanged, dosya düzenleme hazırlandıktan sonra değiştiğinde döner.
var errChanged = errors.New("FILE_CHANGED: nothing was written, because the text this edit replaces changed after the edit was checked and shown to the user. Call read_file again and send the edit for the current text")

// unchanged, dosyanın hâlâ beklenen içerikte olduğunu doğrular.
func unchanged(path, before string) error {
	now, err := os.ReadFile(path)
	if err == nil && string(now) != before {
		err = errChanged
	}
	return err
}
