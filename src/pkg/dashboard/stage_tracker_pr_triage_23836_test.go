package dashboard

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#23836: an untrusted contributor's RFC issue (#23833) is
// at 018-open-for-discussion but still wears the reporter-trust needs-triage
// label, and its mention of the open PR (#23836) nests that PR under the
// row. The tracker offered Accept triage and captioned the row "Triage
// needed · contributor PR #23836 open", even though the PR was approved,
// DCO-signed and its checks were running and the stage engine's own rule
// puts 018 past triage (stageengine.unclaimedIssueStage). Triage is an issue
// action; it must not describe a pull request at review.
func TestStageTrackerDiscussionIssueDoesNotTriageItsPR(t *testing.T) {
	now := time.Date(2026, 12, 14, 16, 30, 0, 0, time.UTC)
	s := newTestServer()
	store := stagelabels.NewStore("", func() time.Time { return now })
	s.stageStore = store
	store.Observe(stagelabels.Key("hivecommons/hive", 23833), stagelabels.OpenForDiscussion, "open for discussion: kind/rfc")

	status := minimalPayload()
	status.HiveID = "hv-test"
	status.Repos = []FrontendRepo{{
		Name: "hive", Full: "hivecommons/hive",
		// The reporter-trust gate keeps the untrusted reporter's RFC in the
		// reporter_triage bucket; the stage engine still derives 018 because
		// a proposal outranks the triage stage.
		NonActionableIssues: []any{
			github.RepoWorkIssue{Repo: "hivecommons/hive", Number: 23833, Title: "RFC: more contributor CLI backends", Author: "repires", AuthorIsHuman: true, AuthorTrusted: false,
				Labels: []string{"help wanted", "needs-triage", "stage/018-open-for-discussion"}, Bucket: "reporter_triage", Reason: "Awaiting maintainer triage label"},
		},
		OpenPrs: []any{
			FrontendPR{PullRequest: github.PullRequest{
				Number: 23836, Title: "backends: Qwen Code and Crush", Author: "repires",
				Labels:   []string{"ok-to-test", "size/XS", "approved", "dco"},
				CIStatus: "pending", CIChecksRunning: true,
				// A bare first-paragraph mention is how the enumeration
				// records "Implements slice 1 of #23833" (PRReferencedIssues).
				ReferencedIssues: []github.PRLinkedIssue{{Number: 23833, Repo: "hivecommons/hive", Via: github.PRLinkViaMention}},
			}},
		},
	}}
	s.UpdateStatus(status)
	resp := s.buildStageTracker(s.status, store, now)

	pr := trackerItem(t, resp, "pr", 23836)
	if pr.Stage != 0 || pr.StageSlug != StageTrackerNewSlug {
		t.Fatalf("PR #23836 stage = %d (%s), want the 000-new pre-stage: its checks are running and no lane has staged it", pr.Stage, pr.StageSlug)
	}
	if strings.Contains(strings.ToLower(pr.Caption), "triage") {
		t.Fatalf("PR #23836 caption %q describes a PR at review as needing triage", pr.Caption)
	}
	if pr.StageActor != nil && strings.Contains(strings.ToLower(pr.StageActor.HumanReason+pr.StageActor.Why), "triage") {
		t.Fatalf("PR #23836 actor = %+v, want no triage ask", *pr.StageActor)
	}
	if pr.NestedUnder != 23833 {
		t.Fatalf("PR #23836 nested_under = %d, want 23833 (the row that draws it)", pr.NestedUnder)
	}

	issue := trackerItem(t, resp, "issue", 23833)
	if issue.Stage != stagelabels.OpenForDiscussion.Number() || issue.TriagePR != nil {
		t.Fatalf("issue #23833 = stage %d triage_pr %+v, want 018 with no contributor-PR triage caption", issue.Stage, issue.TriagePR)
	}
	if strings.Contains(strings.ToLower(issue.Caption), "triage") {
		t.Fatalf("issue #23833 caption %q narrates a PR at review as needing triage", issue.Caption)
	}
	// The chip is still the label readout at 018 (before the claim) but it
	// is no longer an ask; the existing 018 contract pins it.
	if !slices.Contains(issue.Modifiers, modNeedsTriage) {
		t.Fatalf("issue #23833 modifiers %v lost the informational needs-triage chip", issue.Modifiers)
	}
	if issue.DecisionNeeded != nil && slices.ContainsFunc(issue.DecisionNeeded.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionAcceptTriage }) {
		t.Fatalf("issue #23833 offers Accept triage at 018: %+v", issue.DecisionNeeded.Options)
	}
}

// A stage/015 label or a stale TriageNeeded record on a pull request has no
// PR meaning (stagelabels.TriageNeeded.Applies(PRItem) is false; Stage.For
// yields None). The tracker must not read it as triage: a PR has no triage
// state, and an approved, DCO-signed PR without a PR stage stays on the
// 000-new pre-stage until the next sweep places it.
func TestStageTrackerPRNeverReadsIssueOnlyStage(t *testing.T) {
	now := time.Date(2026, 12, 14, 16, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		labels []string
		record bool
	}{
		{name: "hand-applied stage/015 label", labels: []string{"ok-to-test", "approved", "dco", "stage/015-triage-needed"}},
		{name: "stale TriageNeeded record", labels: []string{"ok-to-test", "approved", "dco"}, record: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer()
			store := stagelabels.NewStore("", func() time.Time { return now })
			s.stageStore = store
			if tc.record {
				store.Observe(stagelabels.Key("hivecommons/hive", 23836), stagelabels.TriageNeeded, "triage needed: carries needs-triage")
			}
			status := minimalPayload()
			status.HiveID = "hv-test"
			status.Repos = []FrontendRepo{{
				Name: "hive", Full: "hivecommons/hive",
				OpenPrs: []any{FrontendPR{PullRequest: github.PullRequest{
					Number: 23836, Title: "backends: Qwen Code and Crush", Author: "repires",
					Labels: tc.labels, CIStatus: "pending", CIChecksRunning: true,
				}}},
			}}
			s.UpdateStatus(status)
			resp := s.buildStageTracker(s.status, store, now)
			pr := trackerItem(t, resp, "pr", 23836)
			if pr.Stage != 0 {
				t.Fatalf("PR stage = %d, want 0: an issue-only stage has no meaning on a PR", pr.Stage)
			}
			if strings.Contains(strings.ToLower(pr.Caption), "triage") {
				t.Fatalf("PR caption %q describes it as needing triage", pr.Caption)
			}
			if pr.StageActor != nil && strings.Contains(strings.ToLower(pr.StageActor.HumanReason+pr.StageActor.Why), "triage") {
				t.Fatalf("PR actor = %+v, want no triage ask", *pr.StageActor)
			}
			if pr.DecisionNeeded != nil && slices.ContainsFunc(pr.DecisionNeeded.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionAcceptTriage }) {
				t.Fatalf("PR offers Accept triage: %+v", pr.DecisionNeeded.Options)
			}
		})
	}
}

// 015-triage-needed keeps exactly its behaviour for a human-filed issue
// awaiting accept-or-close: the caption, the maintainer actor, and the
// Accept triage answer must all stay (requirement of #23836's fix).
func TestStageTrackerTriageNeededIssueStillAsks(t *testing.T) {
	now := time.Date(2026, 12, 14, 16, 30, 0, 0, time.UTC)
	s := newTestServer()
	store := stagelabels.NewStore("", func() time.Time { return now })
	s.stageStore = store
	store.Observe(stagelabels.Key("hivecommons/hive", 23830), stagelabels.TriageNeeded, "triage needed: carries needs-triage")
	status := minimalPayload()
	status.HiveID = "hv-test"
	status.Repos = []FrontendRepo{{
		Name: "hive", Full: "hivecommons/hive",
		ActionableIssues: []any{
			github.Issue{Number: 23830, Title: "A maintainer has not looked yet", Author: "newcomer", AuthorIsHuman: true, AuthorTrusted: false,
				Labels: []string{"stage/015-triage-needed", "needs-triage"}},
		},
	}}
	s.UpdateStatus(status)
	resp := s.buildStageTracker(s.status, store, now)
	issue := trackerItem(t, resp, "issue", 23830)
	if issue.Stage != stagelabels.TriageNeeded.Number() || issue.Caption != stageTrackerTriageNeededCaption || issue.Actor != StageTrackerMoverMaintainer {
		t.Fatalf("015 issue = stage %d caption %q actor %q, want the triage ask", issue.Stage, issue.Caption, issue.Actor)
	}
	if issue.DecisionNeeded == nil || !slices.ContainsFunc(issue.DecisionNeeded.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionAcceptTriage }) {
		t.Fatalf("015 issue decision = %+v, want Accept triage", issue.DecisionNeeded)
	}
}
