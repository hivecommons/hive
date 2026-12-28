package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#27562: parked at the old head because a worker cannot push
// to a bot's branch, then green and approved at a new head. The sentinel
// finding on it is only a notice, so nobody else's question is open and the
// hive's own needs-human comes off. A blocking alert keeps it on.
func TestSettledParkIsLiftedUnderASentinelNotice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		notice bool
		labels []string
		want   int
	}{
		{"a notice", true, []string{"needs-human", "stage/085-needs-decision"}, 1},
		{"a blocking alert", false, []string{"needs-human", "stage/085-needs-decision", "sentinel-alert"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forge := &liftForge{}
			s, _, _ := liftServer(t, forge)
			simpleMode(s, true)
			s.stageStore = stagelabels.NewStore("", nil)
			it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: movedHead,
				Stage: stagelabels.NeedsDecision.Number(), Reason: "label:needs-human",
				Labels: tc.labels, Modifiers: []string{modNeedsHuman},
				SentinelAlert: true, SentinelNotice: tc.notice,
				CIActivity: &StageTrackerActivity{Head: movedHead, State: "unknown"},
				ReviewActivity: &StageTrackerActivity{Head: movedHead, State: "approved",
					Perspectives: []StageTrackerPerspective{{Name: "security", Verdict: "approve"}}}}
			key := stagelabels.Key(it.Repo, it.Number)
			s.stageStore.ObserveHead(key, it.Head, stagelabels.NeedsDecision, it.Reason)
			s.stageStore.NoteStallFallback(key, simpleUnmovedReason, parkedHead, stagelabels.StallActionNeedsHuman,
				clankerLaneOutcomeNotWritable, 5, lift305StallAt)
			setListedPR(s, listedHead(movedHead, "failure", nil, map[string]string{"unit": "success"}))

			s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, lift305StallAt.Add(2*time.Hour))

			if got := forge.removals(); got != tc.want {
				t.Fatalf("needs-human removals = %d, want %d", got, tc.want)
			}
		})
	}
}
