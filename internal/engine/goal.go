package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/security"
)

// Kalıcı hedef: kullanıcı bir komut verir, oturum o komut geçmeden bitmez.
// Bittiğine model değil komut karar verir; yerel modeller yarım işe "bitti"
// diyebiliyor. Komutu kullanıcı yazdığı için ayrıca onay sorulmaz.

const (
	// MaxGoalSteps, hedefli bir isteğin uzayabileceği en çok adımdır; asıl
	// sınır token bütçesidir.
	MaxGoalSteps = 120
	// maxGoalIdle, arada hiçbir şey değişmeden art arda tutmayan denemelerdir.
	maxGoalIdle = 3
	goalTimeout = 300 // saniye; bash_exec'in üst sınırı
	bashTool    = "bash_exec"
)

// ErrGoalNotMet, model ilerlemeyi bıraktığı için hedefin tutmadığını bildirir.
// Oturum aynı hedefle sürdürülebilir.
var ErrGoalNotMet = errors.New("goal not met")

const goalPrompt = "\n\nGoal set by the user: the task is finished only when this command succeeds:\n%s\nIt is run automatically after your final answer; if it fails, you get its output and must continue. Reach it by doing the requested work. Never make it pass by weakening or deleting tests or checks."

// Goal, geçerli hedef komutudur; "" hedef yok demektir.
func (e *Engine) Goal() string { return e.cfg.Goal }

// SetGoal, sonraki istekten başlayarak geçerli hedefi değiştirir; "" kaldırır.
func (e *Engine) SetGoal(command string) error {
	command = strings.TrimSpace(command)
	if err := e.checkGoal(command); err != nil {
		return err
	}
	e.cfg.Goal = command
	return nil
}

// checkGoal, hedef komutunun çalıştırılabilir olduğunu baştan doğrular.
func (e *Engine) checkGoal(command string) error {
	if command == "" {
		return nil
	}
	if e.cfg.ReadOnly {
		return errors.New("salt okunur oturumda hedef kullanılamaz: komut çalıştırılamaz")
	}
	if e.redact(command) != command {
		return errors.New("hedef komutunda gizli bir değer var; onu bir ortam değişkeninden okut")
	}
	switch as := e.tools.Assess(bashTool, goalArgs(command)); {
	case as.Err != nil:
		return fmt.Errorf("hedef komutu çalıştırılamaz: %w", as.Err)
	case as.Decision == security.PolicyBlocked:
		return errors.New("hedef komutu güvenlik kuralları gereği engelli")
	}
	return nil
}

func goalArgs(command string) string {
	b, _ := json.Marshal(map[string]any{"command": command, "timeout_sec": goalTimeout})
	return string(b)
}

// systemPrompt, sistem mesajıdır; hedef varsa modele baştan söylenir.
func (e *Engine) systemPrompt() string {
	if e.cfg.Goal == "" {
		return e.cfg.SystemPrompt
	}
	return e.cfg.SystemPrompt + fmt.Sprintf(goalPrompt, e.cfg.Goal)
}

// tryGoal, modelin nihai cevabından sonra hedefi dener. Tutmadıysa note modele gönderilecek çıktıdır; model artık
// ilerlemiyorsa err dolar.
func (e *Engine) tryGoal(ctx context.Context, step int) (met bool, note string, err error) {
	goal := e.cfg.Goal
	args := goalArgs(goal)
	as := e.tools.Assess(bashTool, args)
	e.setState(ctx, types.StateExecuting, step)
	start := time.Now()
	out, runErr := e.tools.Execute(ctx, bashTool, args)
	rec := audit.Record{Event: audit.EventToolCall, Step: step, Tool: bashTool, Args: args, Verdict: "goal",
		Outcome: "ok", DurationMS: time.Since(start).Milliseconds()}
	if err := ctx.Err(); err != nil {
		return false, "", err // durdurulan komut hedefin tutmadığını göstermez
	}
	if runErr == nil {
		// Cevap başka bir düşen test yüzünden geri çevrildiyse hedef yeniden
		// denenir; aynı soru ikinci kez sorulmaz.
		asked := e.verify.asked
		e.verify.observe(as, "ok")
		e.verify.asked = asked
		e.audit(rec)
		e.goalIdle = 0
		return true, "", nil
	}
	e.verify.observe(as, "error")
	e.sawFail, e.hard = true, true
	e.goalIdle++
	rec.Outcome, rec.Error = "error", e.redact(runErr.Error())
	out = e.redact(out + "\nERROR: " + runErr.Error())
	if e.cfg.Truncator != nil {
		if tr, err := e.cfg.Truncator.Process(fmt.Sprintf("step%d-goal", step), out); err == nil {
			out, rec.LogPath, rec.Truncated = tr.Output, tr.LogPath, tr.Truncated
		}
	}
	e.audit(rec)
	if e.goalIdle >= maxGoalIdle {
		return false, "", fmt.Errorf("%w: `%s` still fails and nothing changed in the last %d tries", ErrGoalNotMet, goal, maxGoalIdle-1)
	}
	return false, "The goal is not reached yet: `" + goal + "` failed.\n" + WrapUntrusted(bashTool, out) +
		"\nKeep working: fix the cause with tool calls, then give your final answer; the command is run again after it.\n\nThe user's request was:\n" +
		originalRequest(e.messages), nil
}

// goalMet, tutan hedefi kaldırır ve cevaba yazar; kayıtlı konuşmada da görünsün diye
// geçmişteki cevap da güncellenir.
func (e *Engine) goalMet(ctx context.Context, goal string) string {
	e.cfg.Goal = ""
	last := &e.messages[len(e.messages)-1]
	last.Content = strings.TrimSpace(last.Content) + "\n\nHedef tuttu: `" + goal + "`"
	e.saveMessages(ctx)
	return last.Content
}

// saveGoal, hedefi oturum kaydına yazar; sürdürmede oradan okunur.
func (e *Engine) saveGoal(ctx context.Context) error {
	if e.cfg.Store == nil || e.cfg.ParentID != "" {
		return nil
	}
	return e.cfg.Store.SetSessionGoal(ctx, e.cfg.SessionID, e.cfg.Goal)
}
