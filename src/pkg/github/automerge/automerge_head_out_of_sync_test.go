package automerge

import (
	"context"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26914, 2026-12-25: GitHub accepted a push to the branch but
// kept the older commit as the pull request's head. Every update-branch was
// refused as a stale head, which the lane read as "the head just moved", and
// it tried again every minute for hours.
func TestPRHeadOutOfSyncWithItsBranchAsksAPerson(t *testing.T) {
	const outOfSync = "pr-head-out-of-sync"
	for _, tc := range []struct {
		name, tip, want string
	}{
		{"the branch has a commit the pull request does not show", "pushed-tip", outOfSync},
		{"the branch tip is the pull request's head", "head1", basePreparationPrefix + "snapshot-changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, srv := newPreparationAPI(t)
			api.prs[1].Head.Ref = gh.Ptr("feature1")
			api.branchTips = map[string]string{"feature1": tc.tip}
			c := preparationEngine(srv.URL, NewBasePreparationStore(""))
			now := time.Date(2026, 12, 25, 11, 56, 57, 0, time.UTC)
			c.now = func() time.Time { return now }
			if reason, err := c.admitBasePreparation(context.Background(), "acme", "widget", "main", 1, "head1", stageLaneTrusted, false); err != nil || reason != "" {
				t.Fatalf("admission: %q %v", reason, err)
			}
			update := func() string {
				t.Helper()
				_, reason, err := c.updateBranchAndSkip(context.Background(), "acme/widget", "acme", "widget", 1, "head1", "base1", currentBaseUpdateReason, nil)
				if err != nil {
					t.Fatal(err)
				}
				return reason
			}
			// Right after a push GitHub can lag for a moment: not a decision yet.
			if got := update(); got != basePreparationPrefix+"snapshot-changed" {
				t.Fatalf("first refusal: reason = %q", got)
			}
			now = now.Add(11 * time.Minute)
			if got := update(); got != tc.want {
				t.Fatalf("after 11 minutes: reason = %q, want %q", got, tc.want)
			}
		})
	}
	if got := classifyStage(stageObservation{Lane: stageLaneTrusted, Reason: outOfSync, HeadSHA: "head1"}); got.Stage != stagelabels.NeedsDecision || !got.Human {
		t.Fatalf("stage = %+v, want the 085 hand-off", got)
	}
	if got := decisionCause(outOfSync); !strings.Contains(got, "Close this pull request and reopen it") {
		t.Fatalf("decision cause = %q", got)
	}
}
