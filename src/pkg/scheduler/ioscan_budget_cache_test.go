package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/ioscan"
)

// newCachedBudgetScheduler wires the production classifier shape
// (CachedClassifier around a model) with a per-pass budget of 3.
func newCachedBudgetScheduler(t *testing.T) (*Scheduler, *fakeInjectionClassifier, *[]classifierAuditEntry) {
	t.Helper()
	model := &fakeInjectionClassifier{score: ioscan.InjectionScore{Score: 0.02, Category: "benign"}}
	s := newSchedulerWithIoscanFailMode(true, "closed")
	s.SetClassifier(ioscan.NewCachedClassifier(model, ioscan.DefaultClassifierCacheEntries), ioscan.Thresholds{Warn: 0.5, Block: 0.8})
	s.SetClassifierBudgetPerEval(3)
	return s, model, collectClassifierAudit(s)
}

func budgetExhaustedSkips(calls []classifierAuditEntry) int {
	n := 0
	for _, e := range classifierEntries(calls) {
		if strings.Contains(e.detail, "reason=budget_exhausted") {
			n++
		}
	}
	return n
}

// Repeats of a text the classifier cache already scored make no model call
// and must not exhaust the per-pass budget (#23721).
func TestClassifierBudget_CachedRepeatsDoNotSpendBudget(t *testing.T) {
	s, model, audit := newCachedBudgetScheduler(t)
	const text = "label: needs-triage"
	for range 10 {
		s.enforceIssueTextVerdict(text)
	}
	if model.calls != 1 {
		t.Fatalf("model calls = %d, want 1", model.calls)
	}
	if got := budgetExhaustedSkips(*audit); got != 0 {
		t.Fatalf("budget_exhausted skips = %d, want 0 for cached repeats", got)
	}
}

// A new text after a pass full of cached texts is still classified.
func TestClassifierBudget_CachedTextsDoNotStarveNewText(t *testing.T) {
	s, model, audit := newCachedBudgetScheduler(t)
	old := []string{"label: bug", "label: help wanted", "PR #1 checks: all passing"}
	for _, x := range old {
		s.enforceIssueTextVerdict(x)
	}
	s.resetClassifierBudget()
	before := model.calls
	for _, x := range old {
		s.enforceIssueTextVerdict(x)
	}
	s.enforceIssueTextVerdict("a brand new issue title")
	if got := model.calls - before; got != 1 {
		t.Fatalf("model calls in pass 2 = %d, want 1 (the new text)", got)
	}
	if got := budgetExhaustedSkips(*audit); got != 0 {
		t.Fatalf("budget_exhausted skips = %d, want 0", got)
	}
}

// New texts still spend the budget: the fourth distinct text in a pass with
// budget 3 is skipped.
func TestClassifierBudget_NewTextsStillSpendBudget(t *testing.T) {
	s, model, audit := newCachedBudgetScheduler(t)
	for _, x := range []string{"one", "two", "three", "four"} {
		s.enforceIssueTextVerdict(x)
	}
	if model.calls != 3 {
		t.Fatalf("model calls = %d, want 3", model.calls)
	}
	if got := budgetExhaustedSkips(*audit); got != 1 {
		t.Fatalf("budget_exhausted skips = %d, want 1", got)
	}
}
