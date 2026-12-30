package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "a.db")
	if err := Check(ctx, path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(ctx, path); err != nil {
		t.Errorf("open database: %v", err)
	}
	// Henüz ana dosyaya aktarılmamış (WAL'daki) kayıt da görülmeli.
	if _, err := st.db.Exec(`INSERT INTO schema_migrations(version) VALUES (999)`); err != nil {
		t.Fatal(err)
	}
	if err := Check(ctx, path); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("newer schema while open: %v", err)
	}
	st.Close()
	if err := Check(ctx, path); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("newer schema: %v", err)
	}
}
