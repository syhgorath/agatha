package memory

import (
	"context"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/security"
)

type fakeStore struct{ ws, note, session string }

func (f *fakeStore) AddMemory(_ context.Context, ws, note, session string) (string, error) {
	f.ws, f.note, f.session = ws, note, session
	return "abcd1234", nil
}

const secret = "sk-proj-" + "abcdefghijklmnopqrstuvwxyz0123456789ABCD" // parçalı: GitHub push protection gerçek anahtar sanmasın

// Not sonraki oturumlara girdiği için (kalıcı prompt injection riski) her
// not tam metniyle onaya gelir ve oturum boyu izin verilmez.
func TestRememberNeedsApprovalEveryTime(t *testing.T) {
	tool := &RememberTool{Store: &fakeStore{}, Workspace: "/w"}
	a := tool.Assess(`{"note":"testler: go test ./..."}`)
	if a.Err != nil || a.Decision != security.PolicyRequiresApproval || !a.OnceOnly {
		t.Fatalf("assess = %+v", a)
	}
	if !strings.Contains(a.Summary, "go test ./...") || !strings.Contains(a.Detail, "go test ./...") {
		t.Fatalf("note not shown to the user: %+v", a)
	}
}

func TestRememberRedactsAndStores(t *testing.T) {
	st := &fakeStore{}
	tool := &RememberTool{Store: st, Workspace: "/w", SessionID: "s1"}
	args := `{"note":"API anahtarı ` + secret + `"}`
	if a := tool.Assess(args); strings.Contains(a.Summary+a.Detail, secret) {
		t.Fatalf("secret shown on the approval card: %+v", a)
	}
	out, err := tool.Execute(context.Background(), args)
	if err != nil || !strings.Contains(out, "abcd1234") {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if st.ws != "/w" || st.session != "s1" || strings.Contains(st.note, secret) || !strings.Contains(st.note, "[REDACTED") {
		t.Fatalf("stored = %+v", st)
	}
}

func TestRememberRejectsBadNotes(t *testing.T) {
	tool := &RememberTool{Store: &fakeStore{}}
	for args, want := range map[string]string{
		`{"note":"   "}`: "note is required",
		`{"note":"` + strings.Repeat("ç", MaxNoteChars+1) + `"}`: "at most 500",
		`{`: "INVALID_ARGS",
	} {
		if a := tool.Assess(args); a.Err == nil || !strings.Contains(a.Err.Error(), want) {
			t.Errorf("%.30s → %v, want %q", args, a.Err, want)
		}
	}
	// Tam sınırda (çok baytlı karakterlerle) kabul edilir: bayt değil karakter sayılır.
	if a := tool.Assess(`{"note":"` + strings.Repeat("ç", MaxNoteChars) + `"}`); a.Err != nil {
		t.Fatalf("500 characters rejected: %v", a.Err)
	}
}
