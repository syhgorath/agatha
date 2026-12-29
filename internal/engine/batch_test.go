package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools"
)

// Tutmayan bir düzenleme başka dosyaların düzenlemelerini iptal etmez; aynı
// dosyanın sonraki düzenlemesini ve komutları iptal eder.
func TestInvalidEditCancelsOnlyWhatDependsOnIt(t *testing.T) {
	edit := func(f, old, new string) [2]string {
		return [2]string{"edit_file", fmt.Sprintf(`{"path":%q,"old_text":%q,"new_text":%q}`, f, old, new)}
	}
	for _, c := range []struct {
		name     string
		approver security.Approver
		calls    [][2]string
		want     [3]string // a, b, c dosyaları
		ran      int
	}{
		{"other files go on", approveAll{}, [][2]string{edit("a", "yok", "1"), edit("b", "eski", "2"), edit("./a", "eski", "3"), edit("c", "eski", "4"), {"cmd", "go test ./..."}},
			[3]string{"eski", "2", "4"}, 0},
		{"all valid", approveAll{}, [][2]string{edit("a", "eski", "1"), edit("b", "eski", "2"), {"cmd", "go test ./..."}}, [3]string{"1", "2", "eski"}, 1},
		{"unreadable arguments", approveAll{}, [][2]string{{"edit_file", `{bozuk`}, edit("b", "eski", "2")}, [3]string{"eski", "eski", "eski"}, 0},
		{"a denied edit still stops the rest", &scriptedApprover{answers: [][]security.Verdict{{security.VerdictApprove, security.VerdictDeny, security.VerdictApprove}}},
			[][2]string{edit("a", "eski", "1"), edit("b", "eski", "2"), edit("c", "eski", "3")}, [3]string{"1", "eski", "eski"}, 0},
	} {
		dir := t.TempDir()
		for _, f := range []string{"a", "b", "c"} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte("eski"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		x := &editAndCheck{Executor: tools.NewWorkspaceRegistry(dir), checks: checkTools{results: []error{nil}}}
		p := &scriptedProvider{replies: []llm.Message{calls(c.calls...), final("bitti"), final("bitti"), final("bitti")}}
		if _, err := New(p, x, nil, Config{Approver: c.approver}).Run(context.Background(), "düzelt"); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got [3]string
		for i, f := range []string{"a", "b", "c"} {
			b, _ := os.ReadFile(filepath.Join(dir, f))
			got[i] = string(b)
		}
		if got != c.want || len(x.ran) != c.ran {
			t.Errorf("%s: files=%q commands=%q", c.name, got, x.ran)
		}
	}
}

// Dosyalar değişmeye devam ettikçe varsayılan adım sınırı uzar.
func TestStepLimitGrowsWithProgress(t *testing.T) {
	run := func(maxSteps int, editAt func(step int) bool) int {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a"), []byte("x0"), 0o644); err != nil {
			t.Fatal(err)
		}
		var replies []llm.Message
		n := 0
		for step := 1; step <= 60; step++ {
			if editAt(step) {
				replies = append(replies, toolCall(fmt.Sprint(step), "edit_file", fmt.Sprintf(`{"path":"a","old_text":"x%d","new_text":"x%d"}`, n, n+1)))
				n++
			} else {
				replies = append(replies, toolCall(fmt.Sprint(step), "read_file", `{"path":"a"}`))
			}
		}
		res, err := New(&scriptedProvider{replies: replies}, tools.NewWorkspaceRegistry(dir), nil, Config{Approver: approveAll{}, MaxSteps: maxSteps}).Run(context.Background(), "x")
		if !errors.Is(err, ErrMaxSteps) || !strings.Contains(err.Error(), fmt.Sprintf("(%d)", res.Steps)) {
			t.Fatalf("err = %v after %d steps", err, res.Steps)
		}
		return res.Steps
	}
	at := func(steps ...int) func(int) bool { return func(s int) bool { return slices.Contains(steps, s) } }
	always := func(int) bool { return true }
	for _, c := range []struct {
		name string
		max  int
		edit func(int) bool
		want int
	}{
		{"no change", 0, at(), 15},
		{"last change too old", 0, at(10), 15},
		{"recent change", 0, at(11), 20},
		{"change in the extension", 0, at(11, 16), 25},
		{"never beyond the cap", 0, always, MaxAutoSteps},
		{"the user's limit is kept", 7, always, 7},
	} {
		if got := run(c.max, c.edit); got != c.want {
			t.Errorf("%s: stopped after %d steps, want %d", c.name, got, c.want)
		}
	}
}
