package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#22430, seen on projectbluefin/ps-printer-app#294: a
// hive-authored PR parked at 070 by the swarm's reject on its head took a
// trusted maintainer's `/hive decision approve` recorded for that same
// head. The un-park sweep records the approval and the stage pass folds it
// into the detail's human approver (foldRecordedDecision ->
// WithDecisionAnswer), but a blocking verdict still won every park site, so
// the PR never left 070 and the tracker kept the reject reason. The
// maintainer decision on the issue (option A): a trusted human's approval
// standing on the head overrides the swarm's reject / changes_requested on
// that head, so the PR follows the merge path; a newer head drops the
// override.
func TestClassifyStageDecisionApproveOverridesBlockingVerdict(t *testing.T) {
	staleHead := "0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0"
	approvalFor := func(head string) stageDetail {
		v := ContributorLaneVerdict{Configured: true, Verdict: "reject"}
		return stageDetail{VerdictKnown: true, Verdict: v.WithDecisionAnswer("clubanderson", head, prstage.DecisionDirectiveApprove)}
	}
	cases := []struct {
		name      string
		reason    string
		verdict   string
		detail    stageDetail
		wantStage stagelabels.Stage
		wantFix   bool
	}{
		{
			name:      "reject on the head, approval on the head: the merge path, not 070",
			reason:    "review-verdict-reject",
			verdict:   "reject",
			detail:    approvalFor(goldenHead),
			wantStage: stagelabels.AwaitingMergeAdmission,
		},
		{
			name:      "changes_requested on the head, approval on the head: the soak path, not 070",
			reason:    "contributor-lane:soaking:45m",
			verdict:   "changes_requested",
			detail:    approvalFor(goldenHead),
			wantStage: stagelabels.PreMergeSoak,
		},
		{
			name:      "reject on the head, approval recorded for an older head: the verdict still holds",
			reason:    "review-verdict-reject",
			verdict:   "reject",
			detail:    approvalFor(staleHead),
			wantFix:   true,
			wantStage: stagelabels.Fixing,
		},
		{
			name:    "reject on the head, no approval: fixing as before",
			reason:  "review-verdict-reject",
			verdict: "reject",
			detail:  stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Verdict: "reject"}},
			wantFix: true, wantStage: stagelabels.Fixing,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := tc.detail
			if d.Verdict.Verdict == "" {
				d = stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Verdict: tc.verdict}}
			} else {
				d.Verdict.Verdict = tc.verdict
			}
			o := stageObservation{Lane: stageLaneSelf, Reason: tc.reason, HeadSHA: goldenHead, Detail: d}
			v := ClassifyStage(o)
			if tc.wantFix {
				if v.Stage != FixingStage(o) || v.Reason != StageVerdictReason(o.Detail) {
					t.Fatalf("classified as %+v, want fixing over the blocking verdict", v)
				}
				return
			}
			if v.Stage == FixingStage(o) {
				t.Fatalf("classified as fixing (%+v); the approval on the head must override the blocking verdict", v)
			}
			if v.Stage != tc.wantStage {
				t.Fatalf("classified as %+v, want stage %s on the merge path", v, tc.wantStage)
			}
		})
	}
}
