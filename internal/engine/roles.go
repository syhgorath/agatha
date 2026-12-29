package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/planner"
	"github.com/syhgorath/agatha/internal/security"
)

// shellToolName, kabuk komutu çalıştıran aracın adıdır.
const shellToolName = "bash_exec"

// roleSpec, bir rolün alt ajanına verilen talimat ve yetkilerdir. Yetkileri
// talimat değil, scopedTools ve runWriter'daki son denetim sağlar.
type roleSpec struct {
	prompt string
	shell  bool              // bash_exec (komutlar yine kullanıcının onayına gider)
	edit   func(string) bool // değiştirebileceği dosyalar; nil: edit_file yok
	where  string            // edit'in modele anlatımı
	tag    string            // model yönlendiricisinin etiketi
}

func anyFile(string) bool { return true }

// contractFile, mimarın yazabildikleridir: belgeler, arayüz tanımları ve docs/
// altındaki şemalar. package.json gibi davranışı değiştiren dosyalar girmez.
func contractFile(f string) bool {
	ext := strings.ToLower(path.Ext(f))
	return security.OnlyDocs(f) || ext == ".proto" || ext == ".graphql" ||
		strings.HasPrefix(strings.ToLower(f), "docs/") && slices.Contains([]string{".json", ".yaml", ".yml"}, ext)
}

var roles = map[planner.Role]roleSpec{
	// Rolü olmayan alt ajan: sohbetten başlatılan ya da eski bir planın görevi.
	"":                 {shell: true, edit: anyFile},
	planner.Researcher: {},
	planner.Backend: {shell: true, edit: anyFile,
		prompt: "Your role is backend developer: you write server, library and command-line code and its tests. If the task builds on a contract, follow it exactly. " + addTests + testRule},
	planner.Frontend: {shell: true, edit: anyFile,
		prompt: "Your role is frontend developer: you write user interface code and its tests. If the task builds on a contract, follow it exactly. " + addTests + testRule},
	planner.Architect: {tag: llm.TagArchitecture, edit: contractFile, where: "documentation (.md), interface definitions (.proto, .graphql) and schemas under docs/ (.json, .yaml)",
		prompt: "Your role is architect: you write the contract that other agents will follow, not the code. Write names, types, fields, paths and error cases exactly, in as few words as possible. You have no shell."},
	planner.Writer: {edit: func(f string) bool { return security.OnlyDocs(f) }, where: "documentation (.md)",
		prompt: "Your role is technical writer: you write documentation for work that is already finished. Describe only what you saw in the files. You have no shell."},
	planner.Reviewer: {tag: llm.TagSecurity,
		prompt: "Your role is reviewer: you check finished work of other agents and you do not change it. Read the files that the task names or that its earlier results list. " +
			"Reject only for a concrete problem that must be fixed: a bug, an unmet condition of the task, a security problem or a broken contract. Style is not a reason. " + verdictRule},
	planner.DevOps: {shell: true,
		prompt: "Your role is build and test runner: you run the project's build and tests with bash_exec, directly and without a pipe, and report the real result. " +
			"You cannot edit files, and every file that a command creates is thrown away. Do not try to fix a failure; report the failing test, the file and line, and the cause. Reject if the build or a test fails. " + testRule + " " + verdictRule},
}

// addTests: gerçek denemede "eksik testleri yaz" görevi var olan testleri silip
// dosyayı baştan yazdı.
const addTests = "When a test file exists, add to it with a small edit and keep the tests that are already there. "

// testRule: küçük modeller testi tek dosyayla ya da paket adıyla çalıştırmaya
// çalışıp bütçelerini bitiriyordu.
const testRule = "Run tests from the project root with the project's usual command, for example `go test ./...` or `npm test`, not on a single file."

const verdictRule = "Start your report with one line that is exactly \"" + planner.Approved + "\" or \"" + planner.Rejected + "\". After it, write the report items. " +
	"When you reject, each item is one problem: the file, the line, what is wrong and what it must be. List only problems, not what passed."

// rolePrompt, alt ajanın sistem mesajına rolünü ekler.
func rolePrompt(base string, r planner.Role) string {
	if p := roles[r].prompt; p != "" {
		return base + "\n\n" + p
	}
	return base
}

// scopedTools, rolün kullanamayacağı araçları gizler ve engeller, dosya
// düzenlemelerini rolün alanıyla sınırlar.
type scopedTools struct {
	Executor
	role   planner.Role
	locked []string // mimarın kilitlediği sözleşme dosyaları
	// unread, projeden henüz hiçbir şey okunmadıysa dosyayı yazmadan önce
	// okunabilecekleri döner (nil: okuma şartı yok).
	unread func(target string) []string
}

func (s scopedTools) hidden(tool string) bool {
	r := roles[s.role]
	return tool == shellToolName && !r.shell || tool == editToolName && r.edit == nil
}

func (s scopedTools) Definitions() []llm.ToolDef {
	return slices.DeleteFunc(slices.Clone(s.Executor.Definitions()), func(d llm.ToolDef) bool { return s.hidden(d.Function.Name) })
}

func (s scopedTools) Assess(name, argsJSON string) security.Assessment {
	if err := s.denied(name, argsJSON); err != nil {
		return security.Assessment{Decision: security.PolicyRequiresApproval, Err: err}
	}
	return s.Executor.Assess(name, argsJSON)
}

func (s scopedTools) Execute(ctx context.Context, name, argsJSON string) (string, error) {
	if err := s.denied(name, argsJSON); err != nil {
		return "", err
	}
	return s.Executor.Execute(ctx, name, argsJSON)
}

func (s scopedTools) denied(name, argsJSON string) error {
	if s.hidden(name) {
		return fmt.Errorf("PERMISSION_DENIED: the %s role has no %s tool", s.role, name)
	}
	if name != editToolName {
		return nil
	}
	var a struct {
		Path string `json:"path"`
	}
	if json.Unmarshal([]byte(argsJSON), &a) != nil || filepath.IsAbs(a.Path) {
		return nil // aracın kendi hatası; sonuç runWriter'da yeniden denetlenir
	}
	target := path.Clean(filepath.ToSlash(a.Path))
	if why := outOfScope(s.role, s.locked, []string{target}); why != "" {
		return errors.New("PERMISSION_DENIED: " + why)
	}
	if s.unread != nil {
		if files := s.unread(target); len(files) > 0 {
			return fmt.Errorf("PERMISSION_DENIED: you have not read any file that %s is about. Your next call must be read_file on one of these: %s. After that, write what the files really contain",
				target, strings.Join(files, ", "))
		}
	}
	return nil
}

// unreadProject, yazarın okuma şartıdır: yazacağı belgeden başka bir dosya
// okumalıdır. Projede başka dosya yoksa şart da yoktur. Gerçek denemede yazar
// paketleri hiç açmadan anlattı; dosya adı verilmeyen ret ise işe yaramadı,
// aynı çağrıyı yineledi. Önce kaynak dosyalar önerilir.
func unreadProject(files []string, rec *recordingTools) func(string) []string {
	return func(target string) []string {
		other := func(f string) bool { return !strings.HasPrefix(f, "(") && !strings.EqualFold(f, target) }
		if slices.ContainsFunc(rec.files, other) {
			return nil
		}
		var source, rest []string
		for _, f := range files {
			switch {
			case !other(f):
			case codeExt.MatchString(f) && !security.OnlyDocs(f):
				source = append(source, f)
			default:
				rest = append(rest, f)
			}
		}
		if len(source) == 0 {
			source = rest
		}
		return source[:min(len(source), 5)]
	}
}

// outOfScope, rolün değiştiremeyeceği ilk dosyayı ve nedenini yazar; yoksa "".
// Adlar büyük-küçük harf ayırmadan karşılaştırılır: macOS'ta ikisi aynı dosyadır.
func outOfScope(r planner.Role, locked, files []string) string {
	for _, f := range files {
		switch {
		case r != planner.Architect && slices.ContainsFunc(locked, func(l string) bool { return strings.EqualFold(l, f) }):
			return f + " is a locked contract; only an architect task may change it. If the contract is wrong, say so in your report"
		case roles[r].edit != nil && !roles[r].edit(f):
			return fmt.Sprintf("the %s role may only change %s, not %s", r, roles[r].where, f)
		}
	}
	return ""
}

var verdictLine = regexp.MustCompile(`(?mi)^[\s*_#>\x60-]*VERDICT[\s*_:\x60]+(APPROVED|REJECTED)\b[^\n]*$`)

// verdict, denetleyen rolün cevabını karar ve bulgulara ayırır. problem doluysa
// cevap kullanılamaz.
func verdict(answer string) (result string, items []string, problem string) {
	found := map[string]bool{}
	for _, m := range verdictLine.FindAllStringSubmatch(answer, -1) {
		found["VERDICT: "+strings.ToUpper(m[1])] = true
	}
	if rest := strings.TrimSpace(verdictLine.ReplaceAllString(answer, "")); rest != "" {
		items = reportItems(rest)
	}
	switch {
	case len(found) != 1:
		return "", items, "Your report was rejected: it must start with exactly one verdict line, \"" + planner.Approved + "\" or \"" + planner.Rejected + "\"."
	case found[planner.Rejected] && len(items) == 0:
		return "", nil, "Your report was rejected: a rejection must list the problems: file, line, what is wrong and what it must be."
	case found[planner.Rejected]:
		return planner.Rejected, items, ""
	}
	return planner.Approved, items, ""
}

// setVerdict, raporu karara çevirir. Testleri çalıştıran rolde son söz
// modelin değil çıkış kodunundur.
func (r *SubAgentReport) setVerdict(answer string, v *verification) error {
	result, items, problem := verdict(answer)
	if problem != "" {
		return errors.New("the sub-agent gave no usable verdict")
	}
	if v != nil && len(v.failed) > 0 && result == planner.Approved {
		result = planner.Rejected
		items = append([]string{"`" + v.failed[len(v.failed)-1].Command + "` failed when it last ran, although the report said that it passed"}, items...)
	}
	r.Verdict, r.Summary = result, items
	return nil
}
