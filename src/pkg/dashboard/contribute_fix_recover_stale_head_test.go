package dashboard

import (
	"context"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#28565: the stage record held an older head than the pull
// request. The requeue asked about that head, and the worker's answer on the
// current head was erased as if a push had ended it.
func TestFixRecoverStaleStageHeadKeepsTheAnswerOnTheCurrentHead(t *testing.T) {
	for _, tc := range []struct {
		name, answerHead string
		wantRequeued     int
		wantKept         bool
	}{
		{"answer on the current head survives", "newhead", 0, true},
		{"a real new commit still ends the answer", "olderanswer", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, srv, store := reworkHub(t)
			hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
			hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) {
				return &gh.PullRequest{Head: &gh.PullRequestBranch{SHA: gh.Ptr("newhead")}}, nil
			}
			key := stagelabels.Key("org/r", 1)
			store.Observe(key, stagelabels.ReturnedToContributor, "conflicting")
			store.NoteAuthor(key, "alice")
			store.MarkNudged(key, "oldhead", 1, true, time.Now().Add(-time.Hour))
			claims := srv.clankerLaneClaims()
			if !claims.recordNoWork("org/r", 1, clankerLaneNoWork{HeadSHA: tc.answerHead, Outcome: clankerLaneOutcomeBlocked}) {
				t.Fatal("setup: record refused")
			}
			if got := hub.requeueLostRework("", hub.fixQueue()); got != tc.wantRequeued {
				t.Errorf("requeued %d, want %d", got, tc.wantRequeued)
			}
			if _, kept := claims.noWorkAtHead("org/r", 1, ""); kept != tc.wantKept {
				t.Errorf("answer kept = %v, want %v", kept, tc.wantKept)
			}
		})
	}
}
