package stageengine

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

const stickyTurnLabel = "ready-for-review"

type stickyHarness struct {
	t       *testing.T
	w       *fakeWriter
	store   *StickyLabels
	on      bool
	now     time.Time
	r       Reconciler
	ref     Ref
	path    string
	profile *workflowmodel.Profile
}

func newStickyHarness(t *testing.T) *stickyHarness {
	t.Helper()
	h := &stickyHarness{t: t, w: newFakeWriter(), on: true, now: time.Unix(1_700_000_000, 0), ref: Ref{Owner: "acme", Repo: "widgets", Number: 7, Kind: stagelabels.PRItem}}
	h.path = filepath.Join(t.TempDir(), StickyLabelFile)
	h.profile = &workflowmodel.Profile{
		Name: "custom", Mode: workflowmodel.DerivationRules,
		States: map[string]*workflowmodel.State{"review": {}, "contributor": {}},
		Labels: workflowmodel.LabelSet{Entries: []workflowmodel.LabelEntry{
			{Name: stickyTurnLabel, State: "review"}, {Name: "returned-to-contributor", State: "contributor"},
		}},
	}
	h.store = OpenStickyLabels(h.path)
	h.build()
	return h
}

// build (re)creates the reconciler over the current store; the facts' Title
// names the model state.
func (h *stickyHarness) build() {
	h.r = New(Options{
		Mode: ModeEnforce, Store: stagelabels.NewStore("", nil), Writer: h.w, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		PR: DeriverFunc(stagelabels.PRItem, func(f Facts) Decision {
			return Decision{Stage: stagelabels.ReviewPending, Reason: "r", ModelProfile: h.profile, ModelState: f.Title}
		}),
		StickyLabels:       h.store,
		StickyLabelRemoval: func() bool { return h.on },
		Now:                func() time.Time { return h.now },
	})
}

func (h *stickyHarness) pass(state, head string) []string {
	h.t.Helper()
	h.now = h.now.Add(time.Minute)
	labels, _ := h.w.Labels(context.Background(), h.ref.Owner, h.ref.Repo, h.ref.Number)
	f := Facts{Ref: h.ref, Title: state, Open: true, Labels: labels, ObservedAt: h.now, PR: &PRFacts{HeadSHA: head}}
	if _, err := h.r.Reconcile(context.Background(), f); err != nil {
		h.t.Fatal(err)
	}
	got, _ := h.w.Labels(context.Background(), h.ref.Owner, h.ref.Repo, h.ref.Number)
	return got
}

func (h *stickyHarness) personRemoves(label string) {
	h.t.Helper()
	if err := h.w.RemoveLabel(context.Background(), h.ref.Owner, h.ref.Repo, h.ref.Number, label); err != nil {
		h.t.Fatal(err)
	}
}

func TestStickyRemovalSticks(t *testing.T) {
	h := newStickyHarness(t)
	if got := h.pass("review", "aaa"); !slices.Contains(got, stickyTurnLabel) {
		t.Fatalf("label not applied: %v", got)
	}
	h.personRemoves(stickyTurnLabel)
	for range 3 {
		if got := h.pass("review", "aaa"); slices.Contains(got, stickyTurnLabel) {
			t.Fatalf("label re-added: %v", got)
		}
	}
	if len(h.store.Suppressed(h.ref.Key())) != 1 {
		t.Fatalf("want one suppression: %v", h.store.Suppressed(h.ref.Key()))
	}
}

func TestStickyRemovalClearsOnNewCommit(t *testing.T) {
	h := newStickyHarness(t)
	h.pass("review", "aaa")
	h.personRemoves(stickyTurnLabel)
	h.pass("review", "aaa")
	if got := h.pass("review", "bbb"); !slices.Contains(got, stickyTurnLabel) {
		t.Fatalf("new head must clear the override: %v", got)
	}
}

func TestStickyRemovalClearsOnStateChange(t *testing.T) {
	h := newStickyHarness(t)
	h.pass("review", "aaa")
	h.personRemoves(stickyTurnLabel)
	h.pass("review", "aaa")
	got := h.pass("contributor", "aaa")
	if !slices.Contains(got, "returned-to-contributor") {
		t.Fatalf("new state's label missing: %v", got)
	}
	if got = h.pass("review", "aaa"); !slices.Contains(got, stickyTurnLabel) {
		t.Fatalf("state change must clear the override: %v", got)
	}
}

func TestStickyHiveRemovalDoesNotSuppress(t *testing.T) {
	h := newStickyHarness(t)
	h.pass("review", "aaa")
	// The state moves on: the hive itself takes the review label off.
	if got := h.pass("contributor", "aaa"); slices.Contains(got, stickyTurnLabel) {
		t.Fatalf("hive did not remove the old label: %v", got)
	}
	if n := len(h.store.Suppressed(h.ref.Key())); n != 0 {
		t.Fatalf("hive removal recorded as suppression: %d", n)
	}
	if got := h.pass("review", "aaa"); !slices.Contains(got, stickyTurnLabel) {
		t.Fatalf("label must come back when the state does: %v", got)
	}
}

func TestStickyRemovalSettingOff(t *testing.T) {
	h := newStickyHarness(t)
	h.on = false
	h.pass("review", "aaa")
	h.personRemoves(stickyTurnLabel)
	if got := h.pass("review", "aaa"); !slices.Contains(got, stickyTurnLabel) {
		t.Fatalf("setting off must restore re-adding: %v", got)
	}
}

func TestStickyRemovalTurnedOffClearsSuppression(t *testing.T) {
	h := newStickyHarness(t)
	h.pass("review", "aaa")
	h.personRemoves(stickyTurnLabel)
	h.pass("review", "aaa")
	h.on = false
	if got := h.pass("review", "aaa"); !slices.Contains(got, stickyTurnLabel) {
		t.Fatalf("label must return when the setting is turned off: %v", got)
	}
	h.on = true
	if got := h.pass("review", "aaa"); !slices.Contains(got, stickyTurnLabel) || len(h.store.Suppressed(h.ref.Key())) != 0 {
		t.Fatalf("stale suppression survived turning the setting off: %v", got)
	}
}

func TestStickyRemovalSurvivesRestart(t *testing.T) {
	h := newStickyHarness(t)
	h.pass("review", "aaa")
	h.personRemoves(stickyTurnLabel)
	h.pass("review", "aaa")
	h.store = OpenStickyLabels(h.path)
	h.build()
	if got := h.pass("review", "aaa"); slices.Contains(got, stickyTurnLabel) {
		t.Fatalf("suppression lost across restart: %v", got)
	}
}

func TestStickyRemovalDuringDowntimeIsDetectedAfterRestart(t *testing.T) {
	h := newStickyHarness(t)
	h.pass("review", "aaa")
	h.store = OpenStickyLabels(h.path)
	h.build()
	h.personRemoves(stickyTurnLabel)
	if got := h.pass("review", "aaa"); slices.Contains(got, stickyTurnLabel) {
		t.Fatalf("removal made while down was undone: %v", got)
	}
}

func TestStickyLabelsPrune(t *testing.T) {
	s := OpenStickyLabels("")
	now := time.Unix(1_700_000_000, 0)
	s.Wrote("old#1", "fp", []string{"a"}, nil, now.Add(-2*StickyLabelTTL))
	s.Filter("new#2", false, []string{"a"}, []string{"a"}, "fp", now, now)
	s.Filter("new#2", false, nil, []string{"a"}, "fp", now, now)
	if _, ok := s.items["old#1"]; ok {
		t.Fatal("expired item not pruned")
	}
	if len(s.Suppressed("new#2")) != 1 {
		t.Fatal("live item lost")
	}
}
