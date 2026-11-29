package mergelane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	ghub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// decidedWriteCheckGH is writeCheckGH answering the way RESTGitHub does:
// the refusal carries the gate's decision (writeback.SuppressedError).
type decidedWriteCheckGH struct {
	*writeCheckGH
}

func (g *decidedWriteCheckGH) PathCanWrite(ctx context.Context, repo string, n int) error {
	if err := g.writeCheckGH.PathCanWrite(ctx, repo, n); !errors.Is(err, writeback.ErrSuppressed) {
		return err
	}
	return &writeback.SuppressedError{
		Kind:        writeback.KindContributorAdopt,
		Decision:    writeback.Decision{Reason: writeback.ReasonNeedsLabel, Detail: fmt.Sprintf("#%d carries none of hive-review; contributor_adopt needs the label at L6 (%s is at L6)", n, repo)},
		OptInLabels: []string{"hive-review"},
		OptInLifts:  true,
	}
}

func newWithheldHarness(t *testing.T) (*harness, *writeCheckGH, *writeback.WithheldLedger) {
	t.Helper()
	h := newGateHarness(t)
	g := &writeCheckGH{fakeGH: h.f, suppressed: map[int]bool{}}
	store, err := OpenStore(h.path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	ledger := writeback.NewWithheldLedger(func() time.Time { return h.now })
	opts := h.options(store)
	opts.GitHub = &decidedWriteCheckGH{writeCheckGH: g}
	opts.Withheld = ledger
	if h.lane, err = New(opts); err != nil {
		t.Fatalf("New: %v", err)
	}
	return h, g, ledger
}

// The live case (a green, approved dependency-bot PR with no opt-in label
// at L6): the sweep merge path is refused and takes no lane place, as
// before, and the lane now notes the withheld merge so the merge verdict
// and the dashboard can put the PR on a person's turn. On origin/v6 the
// refusal went only to the log and nothing knew the PR waited on a person.
// Once the path may write (a person added the label) the note goes.
func TestSuppressedSweepPathNotesTheWithheldMerge(t *testing.T) {
	h, g, ledger := newWithheldHarness(t)
	h.f.addPR(743, "h743")
	g.suppressed[743] = true

	expectGate(t, h.gateVia(743, ghub.PRAuditPathSweep), ghub.LaneOutcomeRefused, suppressedReason)
	w, ok := ledger.For(testRepo, 743, "h743", nil)
	if !ok {
		t.Fatal("the refused sweep merge path left no withheld record")
	}
	if w.Step != writeback.WithheldStepMerge || w.Kind != writeback.KindContributorAdopt || w.Reason != writeback.ReasonNeedsLabel ||
		len(w.OptInLabels) != 1 || w.OptInLabels[0] != "hive-review" || !w.At.Equal(h.now) {
		t.Fatalf("withheld = %+v", w)
	}
	if rec := h.record(); rec.Front != nil || len(rec.Waiting) != 0 {
		t.Fatalf("lane = %+v, want the refused PR outside the lane", rec)
	}
	if len(h.f.merges) != 0 || len(h.f.updates) != 0 {
		t.Fatalf("merges = %v updates = %v, want no write", h.f.merges, h.f.updates)
	}

	// Opted in: the path may write, the PR merges and the record is gone.
	g.suppressed[743] = false
	expectGate(t, h.gateVia(743, ghub.PRAuditPathSweep), ghub.LaneOutcomeMerged, "merged")
	if _, ok := ledger.For(testRepo, 743, "", nil); ok {
		t.Fatal("the withheld record outlived a path that may write")
	}
}

// A solicited path (an owner's queue, the relay, the dashboard) is not
// contained and is never write-checked, so it notes nothing.
func TestSolicitedPathNotesNothingWithheld(t *testing.T) {
	h, g, ledger := newWithheldHarness(t)
	h.f.addPR(5, "h5")
	g.suppressed[5] = true
	expectGate(t, h.gateVia(5, ghub.PRAuditPathQueue), ghub.LaneOutcomeMerged, "merged")
	if _, ok := ledger.For(testRepo, 5, "", nil); ok {
		t.Fatal("a solicited merge noted a withheld step")
	}
}

// RESTGitHub's refusal keeps the gate's decision and the repo's opt-in
// labels, with the same text as before.
func TestRESTPathCanWriteKeepsTheDecision(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"number":42,"user":{"login":"renovate[bot]"},"labels":[],"pull_request":{}}`))
	}))
	defer srv.Close()
	client := ghub.NewClientForTest(srv.URL, "org", []string{"repo"}, nil)
	yes := true
	client.SetWritebackGate(writeback.New(writeback.Config{Unsolicited: writeback.UnsolicitedConfig{Backfill: &yes}},
		writeback.Deps{LevelFor: func(string) int { return 6 }}, ""))
	api := &RESTGitHub{Client: func() *ghub.Client { return client }}
	err := api.PathCanWrite(context.Background(), "org/repo", 42)
	var se *writeback.SuppressedError
	if !errors.As(err, &se) || !errors.Is(err, writeback.ErrSuppressed) {
		t.Fatalf("PathCanWrite = %v, want a SuppressedError", err)
	}
	if se.Kind != writeback.KindContributorAdopt || !se.OptInLifts || se.Decision.Reason != writeback.ReasonNeedsLabel || len(se.OptInLabels) != 1 || se.OptInLabels[0] != writeback.DefaultOptInLabel {
		t.Fatalf("refusal = %+v", se)
	}
	if want := fmt.Errorf("%w: %s", writeback.ErrSuppressed, se.Decision.Detail).Error(); err.Error() != want {
		t.Fatalf("refusal text = %q, want %q", err.Error(), want)
	}
}
