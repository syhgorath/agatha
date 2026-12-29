package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/syhgorath/agatha/internal/planner"
)

func TestPlansRoundTripAndConflict(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first, err := s.CreatePlan(ctx, "/ws", &planner.Plan{Request: "bir"})
	if err != nil {
		t.Fatal(err)
	}
	s.CreatePlan(ctx, "/ws", &planner.Plan{Request: "iki", Nodes: []*planner.Node{{ID: "root", Kind: planner.Root}}})
	if r, err := s.LoadPlan(ctx, "/ws", ""); err != nil || r.Plan.Request != "iki" || len(r.Plan.Nodes) != 1 {
		t.Fatalf("latest = %+v, %v", r, err)
	}
	if list, err := s.ListPlans(ctx, "/ws"); err != nil || len(list) != 2 || list[1].ID != first.ID {
		t.Fatalf("list = %v, %v", list, err)
	}
	if _, err := s.LoadPlan(ctx, "/baska", first.ID); err == nil {
		t.Fatal("a plan of another workspace was loaded")
	}

	// İki süreç aynı planı okur; ikinci yazan ilkini ezemez.
	a, _ := s.LoadPlan(ctx, "/ws", first.ID)
	b, _ := s.LoadPlan(ctx, "/ws", first.ID)
	a.OwnerPID, a.OwnerStarted, a.Plan.Request = 42, "dün", "a"
	for range 2 { // aynı kayıt art arda yazılabilir
		if err := s.SavePlan(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	b.Plan.Request = "b"
	if err := s.SavePlan(ctx, b); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("err = %v", err)
	}
	if r, _ := s.LoadPlan(ctx, "/ws", first.ID); r.Plan.Request != "a" || r.OwnerPID != 42 || r.OwnerStarted != "dün" {
		t.Fatalf("stored = %+v", r)
	}
}
