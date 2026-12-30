package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/security"
)

type stubRunner struct{ wait chan struct{} }

func (r stubRunner) Run(context.Context, string) (*engine.Result, error) {
	<-r.wait
	return &engine.Result{}, nil
}

func (r stubRunner) Record() (op, id string) { return OpPlanShow, "yeni" }

// Projeyi kilitleyip kilitlememeye istemcinin read_only alanı değil daemon
// karar verir: plan çalıştırmak kilitler, plan yazmak ve konsey kilitlemez.
func TestOpsDecideTheirOwnAccess(t *testing.T) {
	wait := make(chan struct{})
	var got []Message
	dir, err := os.MkdirTemp("/tmp", "agd") // Unix soket yolu kısa olmalı
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	s, err := Listen(Config{SocketPath: filepath.Join(dir, "s"), Build: func(_ context.Context, req Message, _ string, _ security.Approver, _ *events.Bus, _ func(string, string)) (Runner, string, func(), error) {
		got = append(got, req)
		return stubRunner{wait}, req.Workspace, func() {}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	start := func(m Message) error {
		m.Type, m.Workspace = TypeStart, "/ws"
		_, err := s.start(ctx, m)
		return err
	}
	if err := start(Message{Op: OpPlanRun, RecordID: "p", ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	if err := start(Message{Op: OpPlanRun, RecordID: "p"}); !errors.Is(err, errBusy) {
		t.Errorf("a second run in the same workspace: %v", err)
	}
	if err := start(Message{Prompt: "yaz"}); !errors.Is(err, errBusy) {
		t.Errorf("a session next to a running plan: %v", err)
	}
	for _, m := range []Message{{Op: OpPlanNew, Prompt: "x", RecordID: "eski"}, {Op: OpCouncilNew, Prompt: "x"}, {Op: OpCouncilSay, Prompt: "x", RecordID: "k"}, {Op: OpCouncilLock, RecordID: "k"},
		{Op: OpPlanChat, Prompt: "x", RecordID: "p", Args: []string{"t1"}}, {Op: OpPlanRef, Prompt: "x", RecordID: "p", Args: []string{"t1"}}} {
		if err := start(m); err != nil {
			t.Errorf("%s next to a running plan: %v", m.Op, err)
		} else if last := got[len(got)-1]; !last.ReadOnly || m.Op == OpPlanNew && last.RecordID != "" {
			t.Errorf("%s was built as %+v", m.Op, last)
		}
	}
	for _, m := range []Message{{Op: "plan_sil", Prompt: "x"}, {Op: OpPlanRun}, {Op: OpCouncilSay, Prompt: "x"}, {Op: OpCouncilLock}, {Op: OpPlanNew}, {Op: OpCouncilSay, RecordID: "k"},
		{Op: OpPlanChat, Prompt: "x", RecordID: "p"}, {Op: OpPlanRef, Prompt: "x", Args: []string{"t1"}}, {Op: OpPlanRef, RecordID: "p", Args: []string{"t1"}}} {
		if err := start(m); err == nil {
			t.Errorf("%+v started", m)
		}
	}
	close(wait)
	s.wg.Wait()
	if f := s.recent[0].final; f.Op != OpPlanShow || f.RecordID != "yeni" {
		t.Errorf("final = %+v", f)
	}
}

func TestBoardNeedsAWorkspace(t *testing.T) {
	s := &Server{cfg: Config{Timing: DefaultTiming}}
	if _, err := s.board(context.Background(), Message{Workspace: "/ws"}); err == nil {
		t.Error("a daemon without plans answered")
	}
	s.cfg.Board = func(_ context.Context, m Message) (Message, error) { return Message{Warning: m.Op}, nil }
	if _, err := s.board(context.Background(), Message{Op: OpList}); err == nil || !strings.Contains(err.Error(), "workspace") {
		t.Errorf("err = %v", err)
	}
	if m, err := s.board(context.Background(), Message{Op: OpList, Workspace: "/ws"}); err != nil || m.Type != TypeBoard || m.Warning != OpList {
		t.Errorf("%+v %v", m, err)
	}
}
