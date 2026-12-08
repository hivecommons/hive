package github

import (
	"context"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#22430, seen on projectbluefin/ps-printer-app#294: a
// hive-authored PR held at 070 by the swarm's `reject` on its head took a
// maintainer's `/hive decision approve`. The owner chose that such an
// approval, recorded for the head, overrides the rejection on that head (as
// a GitHub Approve review does at the merge gate). The approval is recorded
// for the head, and the reply names the verdict it overrode, promises the
// merge path and says a new head drops the override.
func TestSweepIssueUnparkCommandsDecisionApproveOverridesBlockingVerdict(t *testing.T) {
	cases := []struct {
		name      string
		verdict   string
		blocking  bool
		wantReply []string
		notReply  []string
	}{
		{
			name: "reject on the head", verdict: "Reject", blocking: true,
			wantReply: []string{"Approval recorded by @clubanderson", "head `e653b6d`", "overrides the review swarm's `reject` verdict on this head", "merge path", "a new head is reviewed again", prDecisionHeadMarkerLine(liveDecisionHead, prDecisionApprove)},
			notReply:  []string{"does not move this PR", "stays in the fixing stage"},
		},
		{
			name: "changes_requested on the head", verdict: "changes_requested", blocking: true,
			wantReply: []string{"overrides the review swarm's `changes_requested` verdict on this head", "merge path"},
			notReply:  []string{"does not move this PR", "stays in the fixing stage"},
		},
		{
			name: "requires_human on the head", verdict: "requires_human", blocking: false,
			wantReply: []string{"Approval recorded by @clubanderson", "merge path"},
			notReply:  []string{"overrides the review swarm", "stays in the fixing stage"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issues := []unparkWireIssue{parkedPR(liveDecisionPR, "hive[bot]", []string{stagelabels.Fixing.Label(), "author/hive"}, humanComment(4242, "clubanderson", "/hive decision approve The overlap is accepted."))}
			c, rec := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
			store := review.NewHumanChangeRequests("")
			var asked []string
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
				HumanChangeRequests: store,
				TrustedMerger:       trustedMergerSet("clubanderson"),
				PRVerdictBlocking: func(repo string, number int, head string) (string, bool) {
					asked = append(asked, head)
					if repo != "org/repo" || number != liveDecisionPR || head != liveDecisionHead {
						return "", false
					}
					return tc.verdict, tc.blocking
				},
			})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if len(asked) != 1 || asked[0] != liveDecisionHead {
				t.Fatalf("verdict read for heads %v, want the live head once", asked)
			}
			if len(result.PRDecisions) != 1 || result.PRDecisions[0].Mode != string(prDecisionApprove) {
				t.Fatalf("decisions = %+v, want one approval", result.PRDecisions)
			}
			req, ok := store.For("org/repo", liveDecisionPR, liveDecisionHead)
			if !ok || req.Kind != review.HumanChangeRequestKindApprove || req.Actor != "clubanderson" {
				t.Fatalf("recorded = %+v, %v; the approval is kept for the head", req, ok)
			}
			facts := prDecisionFacts(t, c)
			if len(facts) != 1 || facts[0] != (stageengine.PRDecisionFact{Head: liveDecisionHead, By: "clubanderson", SelfAuthored: true}) {
				t.Fatalf("stage facts = %+v", facts)
			}
			if len(rec.posted[liveDecisionPR]) != 1 {
				t.Fatalf("posted = %v, want one reply", rec.posted[liveDecisionPR])
			}
			reply := rec.posted[liveDecisionPR][0]
			for _, want := range tc.wantReply {
				if !strings.Contains(reply, want) {
					t.Fatalf("reply missing %q:\n%s", want, reply)
				}
			}
			for _, not := range tc.notReply {
				if strings.Contains(reply, not) {
					t.Fatalf("reply says %q:\n%s", not, reply)
				}
			}
			// A restart rebuilds the record from the reply's marker alone.
			if mode, ok := parsePRDecisionHeadMarker(reply, liveDecisionHead); !ok || mode != prDecisionApprove {
				t.Fatalf("head marker = %q, %v; want approve", mode, ok)
			}
		})
	}
}
