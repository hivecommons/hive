package stageengine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

const stickyTurnLabel = "ready-for-review"

type stickyHarness struct {
	t     *testing.T
	w     *fakeWriter
	store *StickyLabels
	on    bool
	// perWorkflow, when set, is StickyLabelRemovalFor (hivecommons/hive#28680).
	perWorkflow func(workflow string) bool
	now         time.Time
	r           Reconciler
	ref         Ref
	path        string
	profile     *workflowmodel.Profile
	actor       func(label string) RemovalActor
	actorErr    error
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
	opts := Options{
		Mode: ModeEnforce, Store: stagelabels.NewStore("", nil), Writer: h.w, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		PR: DeriverFunc(stagelabels.PRItem, func(f Facts) Decision {
			return Decision{Stage: stagelabels.ReviewPending, Reason: "r", ModelProfile: h.profile, ModelState: f.Title}
		}),
		StickyLabels:       h.store,
		StickyLabelRemoval: func() bool { return h.on },
		Now:                func() time.Time { return h.now },
	}
	if h.actor != nil || h.actorErr != nil {
		opts.StickyRemovalActor = func(_ context.Context, _ Ref, label string) (RemovalActor, error) {
			if h.actorErr != nil {
				return RemovalActor{}, h.actorErr
			}
			return h.actor(label), nil
		}
	}
	opts.StickyLabelRemovalFor = h.perWorkflow
	h.r = New(opts)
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

func TestStickyRemovalRecordsHumanActorAndState(t *testing.T) {
	h := newStickyHarness(t)
	h.actor = func(label string) RemovalActor {
		if label != stickyTurnLabel {
			t.Fatalf("actor resolved for unexpected label %q", label)
		}
		return RemovalActor{Login: "maintainer"}
	}
	h.build()
	h.pass("review", "aaa")
	h.personRemoves(stickyTurnLabel)
	h.pass("review", "aaa")

	got := h.store.Suppressed(h.ref.Key())[stickyTurnLabel]
	if got.RemovedBy != "maintainer" || got.RemovedByBot {
		t.Fatalf("human removal not attributed: %+v", got)
	}
	if got.State != "review" || got.HeadSHA != "aaa" || got.RemovedAt.IsZero() {
		t.Fatalf("removal not bound to state/head/time: %+v", got)
	}
}

func TestStickyRemovalBotActorIsMarkedAutomation(t *testing.T) {
	h := newStickyHarness(t)
	h.actor = func(string) RemovalActor { return RemovalActor{Login: "github-actions[bot]", Bot: true} }
	h.build()
	h.pass("review", "aaa")
	h.personRemoves(stickyTurnLabel)
	h.pass("review", "aaa")

	got := h.store.Suppressed(h.ref.Key())[stickyTurnLabel]
	if got.RemovedBy != "" || !got.RemovedByBot {
		t.Fatalf("bot removal must be marked automation without a human login: %+v", got)
	}
}

func TestStickyRemovalUnresolvedActorDegrades(t *testing.T) {
	h := newStickyHarness(t)
	h.actorErr = errors.New("timeline unavailable")
	h.build()
	h.pass("review", "aaa")
	h.personRemoves(stickyTurnLabel)
	// The pass must still record the suppression and leave the label off.
	if got := h.pass("review", "aaa"); slices.Contains(got, stickyTurnLabel) {
		t.Fatalf("label re-added despite recorded removal: %v", got)
	}
	got := h.store.Suppressed(h.ref.Key())[stickyTurnLabel]
	if got.RemovedBy != "" || got.RemovedByBot || got.Fingerprint == "" {
		t.Fatalf("unresolved actor must leave the record unknown but present: %+v", got)
	}
}

func TestStickyRemovalLoadsLegacyRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), StickyLabelFile)
	legacy := `{"acme/widgets#7":{"suppressed":{"ready-for-review":{"fingerprint":"aaa|review|review-pending|true|false|false","removed_at":"2023-11-14T22:13:20Z"}}}}`
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	got := OpenStickyLabels(path).Suppressed("acme/widgets#7")[stickyTurnLabel]
	if got.Fingerprint == "" || got.RemovedBy != "" || got.RemovedByBot || got.State != "" || got.HeadSHA != "" {
		t.Fatalf("legacy record not loaded with empty new fields: %+v", got)
	}
}

func TestStickyLabelsPrune(t *testing.T) {
	s := OpenStickyLabels("")
	now := time.Unix(1_700_000_000, 0)
	s.Wrote("old#1", "fp", []string{"a"}, nil, now.Add(-2*StickyLabelTTL))
	s.Filter("new#2", false, []string{"a"}, []string{"a"}, StickyPass{Fingerprint: "fp"}, now, now)
	s.Filter("new#2", false, nil, []string{"a"}, StickyPass{Fingerprint: "fp"}, now, now)
	if _, ok := s.items["old#1"]; ok {
		t.Fatal("expired item not pruned")
	}
	if len(s.Suppressed("new#2")) != 1 {
		t.Fatal("live item lost")
	}
}

// sticky_label_removal is per workflow (hivecommons/hive#28680): the item's
// workflow decides, and turning it off for that workflow forgets that item's
// record only, never another workflow's.
func TestStickyRemovalPerWorkflow(t *testing.T) {
	h := newStickyHarness(t)
	var asked []string
	custom := true
	h.on = false // the hive's value is not read once the setting is per workflow
	h.perWorkflow = func(workflow string) bool {
		asked = append(asked, workflow)
		return workflow == "custom" && custom
	}
	h.build()
	h.pass("review", "aaa")
	h.personRemoves(stickyTurnLabel)
	if got := h.pass("review", "aaa"); slices.Contains(got, stickyTurnLabel) {
		t.Fatalf("on for the item's workflow: label re-added: %v", got)
	}
	if len(asked) == 0 || asked[len(asked)-1] != "custom" {
		t.Fatalf("asked %v, want the item's workflow", asked)
	}
	other := "acme/widgets#99"
	h.store.Wrote(other, "fp", []string{stickyTurnLabel}, nil, h.now)
	custom = false
	if got := h.pass("review", "aaa"); !slices.Contains(got, stickyTurnLabel) {
		t.Fatalf("off for the item's workflow: label must return: %v", got)
	}
	if len(h.store.Suppressed(h.ref.Key())) != 0 {
		t.Fatal("the item's record survived its workflow turning the setting off")
	}
	h.store.mu.Lock()
	_, kept := h.store.items[other]
	h.store.mu.Unlock()
	if !kept {
		t.Fatal("another item's record was forgotten")
	}
}
