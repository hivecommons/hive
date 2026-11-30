package governor

import (
	"testing"
	"time"
)

func TestBudgetGateClosedFor(t *testing.T) {
	cfg, agents := standardConfig("scanner", "outreach")
	g := New(cfg, agents, testLogger())
	if g.BudgetGateClosedFor("scanner") {
		t.Fatal("no budget limit: gate must be open")
	}
	g.SetBudgetLimit(1000)
	g.SeedBudget(1500, nil, nil, time.Now())
	g.SetBudgetIgnored([]string{"outreach"})
	if !g.BudgetGateClosedFor("scanner") {
		t.Error("exhausted budget must close the gate for a non-exempt agent")
	}
	if g.BudgetGateClosedFor("outreach") {
		t.Error("an exempt agent must pass the gate")
	}
}
