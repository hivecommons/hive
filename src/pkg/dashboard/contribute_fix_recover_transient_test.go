package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Observed 2026-12-24 on projectbluefin/utah#2339: another site was down
// while CI checked out the code. The hive's scanner marked every failing check
// on the head `hive-ci-transient` (it needs a re-run, not a commit), and the
// hub still handed the same head to the author's relay three more times.
func TestFixRecoverLeavesTransientRedToARerun(t *testing.T) {
	const optionalRed = "optional-check-failing:build image"
	cases := []struct {
		name         string
		reason       string
		recordedHead string
		snapshotHead string
		transient    bool
		wantHandOut  bool
	}{
		{"every failing check is transient", optionalRed, "abc123", "abc123", true, false},
		{"transient, no head recorded yet", optionalRed, "", "abc123", true, false},
		{"not triaged as transient", optionalRed, "abc123", "abc123", false, true},
		{"triage belongs to another head", optionalRed, "abc123", "def456", true, true},
		{"the reviewer asked for changes", "reviewer-verdict:changes_requested", "abc123", "abc123", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub, srv, store := reworkHub(t)
			hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
			fixPRStates(hub, nil)
			srv.deps.Scheduler = metricsSchedulerStub{actionable: &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{
				{Repo: "org/r", Number: 1, Author: "alice", HeadSHA: tc.snapshotHead, CIStatus: "failure", TransientCITriaged: tc.transient},
			}}}}
			now := time.Now()
			key := stagelabels.Key("org/r", 1)
			store.Observe(key, stagelabels.ReturnedToContributor, tc.reason)
			store.NoteAuthor(key, "alice")
			if tc.recordedHead != "" {
				store.MarkNudged(key, tc.recordedHead, 1, true, now.Add(-time.Hour))
			}
			c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now)

			msg := hub.selectFixTask(c)
			handedOut := msg != nil && msg.Kind == taskKindFixPR
			if handedOut != tc.wantHandOut {
				t.Fatalf("handed out = %v, want %v", handedOut, tc.wantHandOut)
			}
			rec, _ := store.Get(key)
			wantCount := 0
			if tc.wantHandOut {
				wantCount = 1
			}
			if rec.ReworkRequeue.Count != wantCount {
				t.Fatalf("hand-outs booked = %d, want %d", rec.ReworkRequeue.Count, wantCount)
			}
		})
	}
}
