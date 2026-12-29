package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/syhgorath/agatha/internal/council"
	"github.com/syhgorath/agatha/internal/planner"
)

func TestCouncilsConflictAndLock(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first, err := s.CreateCouncil(ctx, "/ws", &council.Session{Topic: "bir"})
	if err != nil {
		t.Fatal(err)
	}
	s.CreateCouncil(ctx, "/ws", &council.Session{Topic: "iki"})
	if r, err := s.LoadCouncil(ctx, "/ws", ""); err != nil || r.Session.Topic != "iki" {
		t.Fatalf("latest = %+v, %v", r, err)
	}
	if _, err := s.LoadCouncil(ctx, "/baska", first.ID); err == nil {
		t.Fatal("a council of another workspace was loaded")
	}
	a, _ := s.LoadCouncil(ctx, "/ws", first.ID)
	b, _ := s.LoadCouncil(ctx, "/ws", first.ID)
	a.Session.Topic = "a"
	if err := s.SaveCouncil(ctx, a); err != nil {
		t.Fatal(err)
	}
	// Eski hali okuyan süreç ne yazabilir ne de kilitleyebilir; plan da kalmaz.
	if err := s.SaveCouncil(ctx, b); !errors.Is(err, ErrCouncilChanged) {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.LockCouncil(ctx, b, &planner.Plan{Request: "x"}); !errors.Is(err, ErrCouncilChanged) || b.Session.PlanID != "" {
		t.Fatalf("err = %v plan = %q", err, b.Session.PlanID)
	}
	if plans, _ := s.ListPlans(ctx, "/ws"); len(plans) != 0 {
		t.Fatalf("%d orphan plans", len(plans))
	}
	plan, err := s.LockCouncil(ctx, a, &planner.Plan{Request: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := s.LoadCouncil(ctx, "/ws", first.ID); r.Session.PlanID != plan.ID || r.Session.Topic != "a" {
		t.Fatalf("stored = %+v", r.Session)
	}
	if _, err := s.LoadPlan(ctx, "/ws", plan.ID); err != nil {
		t.Fatal(err)
	}
}
