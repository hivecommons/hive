package stageengine

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// handBackReconciler is a reconciler whose PR deriver reads the lane reason:
// a native-merge-queued reason is 100, anything else the person's 090.
// The clock is the caller's, so a test can step past the stage-flap guard.
func handBackReconciler(t *testing.T, now *time.Time) (Reconciler, *Counters, *stagelabels.Store, *fakeWriter) {
	t.Helper()
	clock := func() time.Time { return *now }
	store := stagelabels.NewStore("", clock)
	w := newFakeWriter()
	m := NewCounters()
	deriver := DeriverFunc(stagelabels.PRItem, func(f Facts) Decision {
		reason := f.PR.Lanes[0].Reason
		if strings.HasPrefix(reason, "native-merge-queued") {
			return Decision{Stage: stagelabels.MergeQueue, Kind: f.Author.Kind, Reason: reason}
		}
		return Decision{Stage: stagelabels.ReadyForHumanMerge, Role: stagelabels.RoleUntrusted, Reason: reason, Human: &stagelabels.Route{Stage: stagelabels.ReadyForHumanMerge}}
	})
	r := New(Options{
		Mode:    ModeEnforce,
		Store:   store,
		Writer:  w,
		Issue:   tableDeriver(stagelabels.IssueItem),
		PR:      deriver,
		Now:     clock,
		Logger:  slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
		Metrics: m,
	})
	return r, m, store, w
}

// A PR the lane only found in GitHub's merge queue goes back to 090 when the
// entry leaves: no regression, no anomaly. The same exit from the hive's own
// entry (native-merge-queued: queued ...) is booked exactly as before.
func TestNativeQueueHandBackIsNoRegressionOrAnomaly(t *testing.T) {
	for _, tc := range []struct {
		name, queued string
		wantFall     bool
	}{
		{name: "a person's entry the lane observed", queued: stagelabels.LaneReasonNativeQueueAlreadyQueued + " (position 1, AWAITING_CHECKS)"},
		{name: "the hive's own entry", queued: "native-merge-queued: queued (position 1, AWAITING_CHECKS)", wantFall: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Date(2026, 11, 28, 17, 0, 0, 0, time.UTC)
			r, m, store, w := handBackReconciler(t, &now)
			f := prFacts(7, "contributor-lane:no-linked-issue")
			step := func(reason string) Transition {
				t.Helper()
				f.PR.Lanes[0].Reason = reason
				f.Labels = append([]string{"bug"}, w.stageLabels(f.Ref)...)
				tr, err := r.Reconcile(ctx, f)
				if err != nil {
					t.Fatal(err)
				}
				return tr
			}
			step("contributor-lane:no-linked-issue")
			now = now.Add(time.Hour)
			if tr := step(tc.queued); tr.To != stagelabels.MergeQueue || tr.Anomaly != "" {
				t.Fatalf("into the queue: %+v", tr)
			}
			now = now.Add(stageFlapWindow + time.Minute) // past the flap guard
			tr := step("contributor-lane:no-linked-issue")
			rec, _ := store.Get(f.Ref.Key())
			if tr.To != stagelabels.ReadyForHumanMerge || rec.Stage != stagelabels.ReadyForHumanMerge {
				t.Fatalf("out of the queue: %+v record %+v, want 090", tr, rec)
			}
			if got := rec.Regressed(); got != tc.wantFall {
				t.Fatalf("regressed = %v, want %v (record %+v)", got, tc.wantFall, rec)
			}
			if got := tr.Anomaly != ""; got != tc.wantFall {
				t.Fatalf("anomaly %q, want one: %v", tr.Anomaly, tc.wantFall)
			}
			if want := map[bool]int{true: 1, false: 0}[tc.wantFall]; m.Total(MetricAnomaly) != want {
				t.Fatalf("anomaly counter %d, want %d", m.Total(MetricAnomaly), want)
			}
		})
	}
}
