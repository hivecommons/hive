package automerge

// The owner's rule for a trusted author (hivecommons/hive#27895): reviewed
// and green, the lane merges it with nobody asked; what still stops it is a
// blocking security result, a review that did not approve, a hold, a draft,
// an author nobody vouches for, or a change to an ADOPTERS file.

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestTrustedAuthorReviewedGreenMergesUnlessSomethingBlocks(t *testing.T) {
	ordinary := []string{"Justfile", "src/deploy/test_contribute_k8s_workload.sh"}
	noPaths := func(string) DecisionGatePolicy {
		return DecisionGatePolicy{Enabled: true, Paths: config.DecisionGateConfig{Paths: []string{}}.EffectivePaths(), Sentinel: true}
	}
	informational := []map[string]any{{
		"id": 1, "user": map[string]string{"login": testHiveAppBotLogin},
		"body": "<!-- hive-sentinel-notice sha7 -->\nSentinel: informational, author is trusted (owner), merge is not blocked.",
	}}
	for _, tc := range []struct {
		name       string
		fx         trustedSweepFixture
		files      []string
		reviews    []map[string]any
		verdict    ReviewGateVerdict
		gate       func(string) DecisionGatePolicy
		wantReason string // "" means the lane merges it
	}{
		{name: "reviewed and green", verdict: reviewGateApproved},
		{name: "informational Sentinel notice", fx: trustedSweepFixture{issueComments: informational}, verdict: reviewGateApproved},
		{name: "blocking Sentinel label", fx: trustedSweepFixture{labels: []string{defaultSentinelLabel}}, verdict: reviewGateApproved, wantReason: autoMergeReasonSentinelDecision},
		{name: "security review withheld approval", verdict: reviewGateRequiresHuman, wantReason: autoMergeReasonReviewGatePrefix + ReviewGateOutcomeRequiresHuman},
		{name: "changes requested", verdict: reviewGateChanges, wantReason: autoMergeReasonReviewGatePrefix + "changes-requested:correctness,security"},
		{name: "review not finished", verdict: reviewGateAwaiting, wantReason: autoMergeReasonReviewGatePrefix + ReviewGateOutcomeAwaiting},
		{name: "untrusted author", fx: trustedSweepFixture{author: "mallory"}, verdict: reviewGateApproved, wantReason: "untrusted-author-role"},
		{name: "draft", fx: trustedSweepFixture{draft: true}, verdict: reviewGateApproved, wantReason: "draft"},
		{name: "hold", fx: trustedSweepFixture{labels: []string{"hold"}}, verdict: reviewGateApproved, wantReason: "label:hold"},
		{name: "do-not-merge", fx: trustedSweepFixture{labels: []string{"do-not-merge/hold"}}, verdict: reviewGateApproved, wantReason: "label:do-not-merge/hold"},
		{name: "needs-human", fx: trustedSweepFixture{labels: []string{"needs-human"}}, verdict: reviewGateApproved, wantReason: "label:needs-human"},
		{name: "blocked", fx: trustedSweepFixture{labels: []string{"blocked"}}, verdict: reviewGateApproved, wantReason: autoMergeReasonLabelBlocked},
		{name: "ADOPTERS change", files: []string{"ADOPTERS.md"}, verdict: reviewGateApproved, wantReason: autoMergeReasonAdoptersDecision},
		{name: "ADOPTERS change among others, any case and directory", files: []string{"ROADMAP.md", "docs/Adopters.MD"}, verdict: reviewGateApproved, wantReason: autoMergeReasonAdoptersDecision},
		{name: "ADOPTERS change with the path list emptied", files: []string{"ADOPTERS.md"}, verdict: reviewGateApproved, gate: noPaths, wantReason: autoMergeReasonAdoptersDecision},
		{name: "ADOPTERS change approved on an older head", files: []string{"ADOPTERS.md"}, reviews: []map[string]any{decisionApprovedReview("carol", "sha6")}, verdict: reviewGateApproved, wantReason: autoMergeReasonAdoptersDecision},
		{name: "ADOPTERS change a person approved", files: []string{"ADOPTERS.md"}, reviews: []map[string]any{decisionApprovedReview("carol", "sha7")}, verdict: reviewGateApproved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := tc.fx
			api := newTrustedSweepAPI(t, &fx)
			defer api.Close()
			files, gate := tc.files, tc.gate
			if files == nil {
				files = ordinary
			}
			if gate == nil {
				gate = decisionGateOn()
			}
			srv := newDecisionFront(t, api.URL, &decisionFront{files: files, reviews: tc.reviews})
			defer srv.Close()
			engine, policy := newDecisionTrustedEngine(srv.URL, gate)
			engine.SetReviewGate(&ReviewGate{
				Mode:    func() string { return ReviewGateModeEnforce },
				Verdict: func(string, int, string) ReviewGateVerdict { return tc.verdict },
			})
			_, reason, err := engine.trySweepTrustedAuthorPR(context.Background(), "widget", "acme", "widget", 7, policy)
			if err != nil {
				t.Fatal(err)
			}
			wantMerges := 0
			if tc.wantReason == "" {
				wantMerges = 1
			}
			if reason != tc.wantReason || fx.merges != wantMerges {
				t.Fatalf("reason = %q, merges = %d; want %q / %d", reason, fx.merges, tc.wantReason, wantMerges)
			}
		})
	}
}

// The contributor lane admits a trusted tier without a person, so it holds an
// ADOPTERS change the same way.
func TestContributorLaneAdoptersChangeNeedsAPerson(t *testing.T) {
	for _, tc := range []struct {
		file       string
		wantReason string
		wantMerges int
	}{
		{file: "ADOPTERS.md", wantReason: autoMergeReasonAdoptersDecision},
		{file: "docs/adopting.md", wantMerges: 1},
	} {
		t.Run(tc.file, func(t *testing.T) {
			fx := validContributorFixture()
			fx.files = []map[string]any{{"filename": tc.file, "status": "modified", "additions": 1}}
			api := newContributorLaneAPI(t, &fx)
			defer api.Close()
			policy := defaultContributorLanePolicy()
			policy.Soak = 0
			engine := newContributorLaneEngine(api.URL, policy, clock0(), Options{DecisionGate: decisionGateOn(), StageStore: stagelabels.NewStore("", nil)})
			_, reason, err := engine.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy)
			if err != nil || reason != tc.wantReason || fx.merges != tc.wantMerges {
				t.Fatalf("reason = %q, err = %v, merges = %d; want %q / %d", reason, err, fx.merges, tc.wantReason, tc.wantMerges)
			}
		})
	}
}

// The hold reads as a person's decision at 085, and the board asks for it by
// name rather than as a security sign-off.
func TestAdoptersDecisionIsAskedByName(t *testing.T) {
	v := stageengine.ClassifyStage(stageObservation{Lane: stageLaneTrusted, Reason: autoMergeReasonAdoptersDecision, HeadSHA: "sha7"})
	if v.Stage != stagelabels.NeedsDecision || !v.Human {
		t.Fatalf("stage = %v human %v, want 085 on a person", v.Stage, v.Human)
	}
	ask := askpolicy.Decide(askpolicy.ApplyReason(askpolicy.Facts{Kind: askpolicy.KindPR, Author: askpolicy.TrustTrusted, ReviewFinished: true, CI: askpolicy.CIGreen}, autoMergeReasonAdoptersDecision))
	if ask == nil || ask.Kind != askpolicy.AskPRHiveMayNotMerge || ask.MergeKind != askpolicy.MergeKindAdoptersFile {
		t.Fatalf("ask = %+v, want the ADOPTERS ask", ask)
	}
}

// The #27880 shape: every perspective approved, and only the governor's next
// eval cycle would have told the contributor lane. The lane collects the
// reports itself before it calls the head unreviewed. A verdict that is in
// is never collected again, and a collect that finds changes requested, a
// person's call or a review still short of a perspective does not merge.
func TestContributorLaneCollectsARecordedReviewBeforeNoVerdict(t *testing.T) {
	verdict := func(v string, approved bool) ContributorLaneVerdict {
		return ContributorLaneVerdict{Configured: true, Verdict: v, Approved: approved}
	}
	for _, tc := range []struct {
		name          string
		before, after ContributorLaneVerdict
		labels        []string
		wantCollects  int
		wantReason    string
		wantMerges    int
	}{
		{name: "all approved since the last cycle", before: verdict("", false), after: verdict("approve", true), wantCollects: 1, wantMerges: 1},
		{name: "last perspective in since the last cycle", before: verdict("incomplete", false), after: verdict("approve", true), wantCollects: 1, wantMerges: 1},
		{name: "still incomplete", before: verdict("", false), after: verdict("incomplete", false), wantCollects: 1, wantReason: contributorLaneReasonNoVerdict},
		{name: "changes requested since the last cycle", before: verdict("", false), after: verdict("changes_requested", false), wantCollects: 1, wantReason: contributorLaneReasonChangesRequested},
		{name: "a person's call since the last cycle", before: verdict("", false), after: verdict("requires_human", false), wantCollects: 1, wantReason: contributorLaneReasonNoVerdict},
		{name: "changes requested is not asked again", before: verdict("changes_requested", false), after: verdict("approve", true), wantReason: contributorLaneReasonChangesRequested},
		{name: "approved is not asked again", before: verdict("approve", true), after: verdict("incomplete", false), wantMerges: 1},
		{name: "a held pull request is not read at all", before: verdict("", false), after: verdict("approve", true), labels: []string{"hold"}, wantReason: "label:hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := validContributorFixture()
			fx.labels = tc.labels
			api := newContributorLaneAPI(t, &fx)
			defer api.Close()
			policy := defaultContributorLanePolicy()
			policy.Soak = 0
			collects := 0
			engine := newContributorLaneEngine(api.URL, policy, clock0(), Options{
				StageStore: stagelabels.NewStore("", nil),
				ContributorLaneVerdict: func(string, int, string) ContributorLaneVerdict {
					if collects > 0 {
						return tc.after
					}
					return tc.before
				},
			})
			engine.SetReviewGate(&ReviewGate{Collect: func(repo string, number int, head string, _ []string) bool {
				if repo != "acme/widget" || number != 7 || head != "sha7" {
					t.Errorf("collected %s#%d@%s, want acme/widget#7@sha7", repo, number, head)
				}
				collects++
				return true
			}})
			_, reason, err := engine.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy)
			if err != nil || reason != tc.wantReason || fx.merges != tc.wantMerges || collects != tc.wantCollects {
				t.Fatalf("reason = %q, err = %v, merges = %d, collects = %d; want %q / %d / %d", reason, err, fx.merges, collects, tc.wantReason, tc.wantMerges, tc.wantCollects)
			}
		})
	}
}
