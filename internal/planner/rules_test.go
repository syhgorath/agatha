package planner

import (
	"strings"
	"testing"
)

// Onaylı karar, onu anan göreve; hiçbiri anmıyorsa hepsine eklenir.
func TestApplyRules(t *testing.T) {
	p := parse(t, task("t1", "a"), task("t2", "a"))
	p.Node("t1").Description = "k1'e göre yaz (k12 değil)"
	if err := p.ApplyRules([]Rule{{"k1", "db: SQLite"}, {"k2", "dil: Go"}}); err != nil {
		t.Fatal(err)
	}
	d1, d2 := p.Node("t1").Description, p.Node("t2").Description
	if !strings.Contains(d1, "k1 = db: SQLite") || strings.Contains(d2, "SQLite") || !strings.Contains(d1, "k2 = dil: Go") || !strings.Contains(d2, "k2 = dil: Go") {
		t.Fatalf("t1=%q\nt2=%q", d1, d2)
	}
	p = parse(t, task("t1", "a"), task("t2", "a"))
	p.Node("t1").Description = "k12 ile yap"
	p.ApplyRules([]Rule{{"k1", "bir"}, {"k12", "oniki"}})
	// k1, k12 ile karıştırılmaz: kimse anmadığı için t2 de onu alır.
	if !strings.Contains(p.Node("t2").Description, "k1 = bir") || strings.Contains(p.Node("t2").Description, "oniki") ||
		strings.Count(p.Node("t1").Description, "Decisions of the user") != 1 || !strings.Contains(p.Node("t1").Description, "k1 = bir") {
		t.Fatal(p.Node("t1").Description)
	}
	if err := p.ApplyRules([]Rule{{"k3", strings.Repeat("uzun ", 3000)}}); err == nil {
		t.Fatal("a task that no longer fits was accepted")
	}
}
