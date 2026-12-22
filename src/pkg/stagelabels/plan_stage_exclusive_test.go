package stagelabels

import (
	"context"
	"reflect"
	"testing"
)

// Stage labels are one mutually exclusive family (hivecommons/crux#210: a PR
// wore stage/085-needs-decision and stage/070-fixing at once, the engine
// reported 070, adoption was refused and the PR wedged for 40 hours). Plan
// must compose that exclusivity into the diff itself, so one write leaves
// exactly the derived stage however many stage labels the item started with.

func allStages() []Stage {
	out := make([]Stage, 0, len(Table))
	for _, d := range Table {
		out = append(out, d.Stage)
	}
	return out
}

// applyLabelPlan returns the label set Plan would produce.
func applyLabelPlan(current, add, remove []string) []string {
	dropped := map[string]bool{}
	for _, l := range remove {
		dropped[l] = true
	}
	out := make([]string, 0, len(current)+len(add))
	for _, l := range current {
		if !dropped[l] {
			out = append(out, l)
		}
	}
	return append(out, add...)
}

// TestPlan_StageLabelsAreMutuallyExclusive is exhaustive over the table:
// for every pair of current stage labels and every derived stage, the plan
// leaves at most one stage label, and it is the derived one.
func TestPlan_StageLabelsAreMutuallyExclusive(t *testing.T) {
	stages := allStages()
	for _, first := range stages {
		for _, second := range stages {
			if first == second {
				continue
			}
			for _, want := range append([]Stage{None}, stages...) {
				current := []string{"bug", first.Label(), second.Label(), RoleContributor.Label()}
				add, remove := Plan(current, Desired{Stage: want})
				got := StageLabels(applyLabelPlan(current, add, remove))
				if len(got) > 1 {
					t.Fatalf("Plan(%v, want %s) leaves %v: an item must never hold two stage labels",
						current, want.String(), got)
				}
				if want == None {
					if len(got) != 0 {
						t.Fatalf("Plan(%v, want none) leaves stage label %v, want none", current, got)
					}
					continue
				}
				wantLabel := want.Label()
				if len(got) != 1 || got[0] != wantLabel {
					t.Fatalf("Plan(%v, want %s) leaves %v, want exactly [%s]",
						current, want.String(), got, wantLabel)
				}
			}
		}
	}
}

// A model preserve pattern or model-managed set is configuration, not an
// exemption: it must never keep (or smuggle in) a second stage label.
func TestPlan_StageExclusivityBeatsModelLabels(t *testing.T) {
	current := []string{Fixing.Label(), NeedsDecision.Label(), "WORKFLOW/NEW", "kind/bug"}
	add, remove := Plan(current, Desired{
		Stage:       NeedsDecision,
		ModelLabels: []string{"WORKFLOW/NEW", Fixing.Label()},
		// A broad preserve pattern that matches the stray stage label.
		ModelPreserve: []string{"stage/*"},
	})
	got := StageLabels(applyLabelPlan(current, add, remove))
	if want := []string{NeedsDecision.Label()}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stage labels after plan = %v, want %v (model config cannot keep a second stage)", got, want)
	}
	if want := []string{Fixing.Label()}; !reflect.DeepEqual(remove, want) {
		t.Fatalf("remove = %v, want %v", remove, want)
	}
	if len(add) != 0 {
		t.Fatalf("add = %v, want nothing (the model label is already present and the stray stage is not added)", add)
	}
}

// The sweep's single write (Enforce) must repair a two-stage item and leave
// exactly the derived stage. The sweep's hint is the list payload, so it
// carries both labels here; the write still plans from a fresh read.
func TestEnforce_SweepLeavesOneStage(t *testing.T) {
	stages := allStages()
	for _, want := range stages {
		if !want.Applies(PRItem) {
			// Enforce clamps an inapplicable stage to None on a PR.
			continue
		}
		for _, other := range stages {
			if want == other {
				continue
			}
			truth := []string{"bug", other.Label(), want.Label()}
			f := &fakeLabeler{truth: append([]string(nil), truth...)}
			out, err := Enforce(context.Background(), f, PRItem, "acme", "widgets", 12,
				truth, Desired{Stage: want})
			if err != nil {
				t.Fatalf("want %s other %s: %v", want.String(), other.String(), err)
			}
			if !out.Healed {
				t.Fatalf("want %s other %s: two stage labels must be reported as healed", want.String(), other.String())
			}
			if got := StageLabels(f.truth); len(got) != 1 || got[0] != want.Label() {
				t.Fatalf("want %s other %s: item carries %v after the sweep, want exactly [%s]",
					want.String(), other.String(), got, want.Label())
			}
		}
	}
}
