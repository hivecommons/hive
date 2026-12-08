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
// maintainer's `/hive decision approve`. The approval is recorded for the
// head and, since the maintainer decision on the issue (option A), it
// overrides the blocking verdict in the stage engine, the merge gates and
// the fixer planner, so the reply's merge-path promise is true again: the
// PR leaves 070 on the next pass instead of cycling back to the maintainer
// queue. #22431 first made the reply name the verdict that held the PR;
// that park is gone, so the reply is the plain approval again.
func TestSweepIssueUnparkCommandsDecisionApproveOverBlockingVerdictRecordsAndRepliesMergePath(t *testing.T) {
	for _, verdict := range []string{"reject", "changes_requested"} {
		t.Run(verdict+" on the head", func(t *testing.T) {
			issues := []unparkWireIssue{parkedPR(liveDecisionPR, "hive[bot]", []string{stagelabels.Fixing.Label(), "author/hive"}, humanComment(4242, "clubanderson", "/hive decision approve The overlap is accepted."))}
			c, rec := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
				HumanChangeRequests: store,
				TrustedMerger:       trustedMergerSet("clubanderson"),
			})
			if err != nil {
				t.Fatalf("sweep: %v", err)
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
			for _, want := range []string{"Approval recorded by @clubanderson", "follows the merge path", prDecisionHeadMarkerLine(liveDecisionHead, prDecisionApprove)} {
				if !strings.Contains(reply, want) {
					t.Fatalf("reply missing %q:\n%s", want, reply)
				}
			}
			// A restart rebuilds the record from the reply's marker alone.
			if mode, ok := parsePRDecisionHeadMarker(reply, liveDecisionHead); !ok || mode != prDecisionApprove {
				t.Fatalf("head marker = %q, %v; want approve", mode, ok)
			}
		})
	}
}
