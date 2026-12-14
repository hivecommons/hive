package panes

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
)

func TestRunsSelectionAndEmptyState(t *testing.T) {
	pane := NewRuns()
	if _, ok := pane.SelectedRun(); ok {
		t.Fatal("SelectedRun before data returned ok")
	}

	updated, _ := pane.Update(RunsMsg{})
	loaded := updated.(Runs)
	if view := loaded.View(40, 6); !strings.Contains(view, "no active runs") || strings.Contains(view, "waiting for data") {
		t.Fatalf("empty runs view not loaded empty state:\n%s", view)
	}
}

func TestRunsSelectionMovesAndClamps(t *testing.T) {
	pane, _ := NewRuns().Update(RunsMsg{Runs: []client.Run{{Key: "one"}, {Key: "two"}}})
	runs := pane.(Runs)

	next, _ := runs.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	runs = next.(Runs)
	selected, ok := runs.SelectedRun()
	if !ok || selected.Key != "two" {
		t.Fatalf("after j selected %+v ok=%v, want two", selected, ok)
	}

	next, _ = runs.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	runs = next.(Runs)
	selected, _ = runs.SelectedRun()
	if selected.Key != "two" {
		t.Fatalf("selection did not clamp at bottom: %+v", selected)
	}

	next, _ = runs.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("k")})
	runs = next.(Runs)
	selected, _ = runs.SelectedRun()
	if selected.Key != "one" {
		t.Fatalf("after k selected %+v, want one", selected)
	}
}

func TestRunAge(t *testing.T) {
	now := time.Date(2026, time.September, 22, 20, 0, 0, 0, time.UTC)
	if got := runAge(client.Run{WaitingSince: "2026-09-22T19:45:00Z"}, now); got != "15m" {
		t.Fatalf("runAge waiting = %q, want 15m", got)
	}
	if got := runAge(client.Run{StageStartedAt: "2026-09-22T18:00:00Z"}, now); got != "2h" {
		t.Fatalf("runAge stage = %q, want 2h", got)
	}
	if got := runAge(client.Run{}, now); got != "—" {
		t.Fatalf("runAge empty = %q, want dash", got)
	}
}

func TestRunsReadErrorShownAndCleared(t *testing.T) {
	p, _ := NewRuns().Update(RunsErrMsg{Reason: "HTTP 404 Not Found"})
	view := p.View(60, 6)
	if !strings.Contains(view, "HTTP 404 Not Found") || strings.Contains(view, "waiting for data") {
		t.Fatalf("failed initial read not shown:\n%s", view)
	}

	p, _ = p.Update(RunsMsg{Runs: []client.Run{{Key: "one"}}})
	p, _ = p.Update(RunsErrMsg{Reason: "dashboard unreachable"})
	view = p.View(80, 6)
	if !strings.Contains(view, "one") || !strings.Contains(view, "stale") {
		t.Fatalf("failed refresh must keep rows and mark them stale:\n%s", view)
	}

	p, _ = p.Update(RunsMsg{Runs: []client.Run{{Key: "one"}}})
	if view = p.View(80, 6); strings.Contains(view, "stale") || strings.Contains(view, "failed") {
		t.Fatalf("successful read did not clear the error:\n%s", view)
	}
}

func TestRunsListsPlanGatesAfterRunsAndSelectsThem(t *testing.T) {
	pane, _ := NewRuns().Update(RunsMsg{Runs: []client.Run{{Key: "run-one"}}})
	pane, _ = pane.Update(PlanGatesMsg{Gates: []client.PlanGate{
		{Kind: client.PlanGateDesign, EpicID: "epic-d", EpicTitle: "Design me"},
		{Kind: client.PlanGateChild, EpicID: "epic-c", EpicTitle: "Draft", ChildID: "child-1", ChildRef: "T1", ChildTitle: "Human task"},
	}})
	runs := pane.(Runs)

	view := runs.View(120, 10)
	for _, want := range []string{"run-one", "PLAN GATES", "design", "plan epic-d Design me", "child", "plan epic-c Draft / child T1 child-1 Human task"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
	if _, ok := runs.SelectedGate(); ok {
		t.Fatal("gate selected while the cursor is on a run")
	}

	next, _ := runs.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	runs = next.(Runs)
	gate, ok := runs.SelectedGate()
	if !ok || gate.Kind != client.PlanGateDesign {
		t.Fatalf("after j gate = %+v ok=%v, want design gate", gate, ok)
	}
	if _, ok := runs.SelectedRun(); ok {
		t.Fatal("SelectedRun returned ok while a gate is selected")
	}
	next, _ = runs.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	runs = next.(Runs)
	next, _ = runs.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	runs = next.(Runs)
	gate, ok = runs.SelectedGate()
	if !ok || gate.Kind != client.PlanGateChild || gate.ChildID != "child-1" {
		t.Fatalf("selection did not clamp on the child gate: %+v ok=%v", gate, ok)
	}

	next, _ = runs.Update(PlanGatesMsg{})
	runs = next.(Runs)
	if _, ok := runs.SelectedGate(); ok {
		t.Fatal("gate still selected after the gates cleared")
	}
	if selected, ok := runs.SelectedRun(); !ok || selected.Key != "run-one" {
		t.Fatalf("selection after gates cleared = %+v ok=%v, want run-one", selected, ok)
	}
	if strings.Contains(runs.View(120, 10), "PLAN GATES") {
		t.Fatal("gate section rendered with no gates")
	}
}
