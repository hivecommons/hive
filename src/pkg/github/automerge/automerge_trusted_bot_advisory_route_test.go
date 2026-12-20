package automerge

import (
	"context"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// TestTrustedBotAdvisoryVerdictReachesHumanMerge is projectbluefin/server#844:
// a trusted bot's PR on a repository with auto-merge off, whose review the
// trusted-bot lane treats as advisory. ClassifyStage chose 090, then the
// human route read the raw changes_requested again and wrote 070. The whole
// stage pass must keep 090, and must keep the raw verdict's stage when
// auto_merge.trusted_bot_skip_review is off.
func TestTrustedBotAdvisoryVerdictReachesHumanMerge(t *testing.T) {
	const bot = "mergeraptor[bot]"
	pendingChecks := func(context.Context, string, string, string) (hgithub.CommitChecksSummary, error) {
		return hgithub.CommitChecksSummary{Total: 3, Green: 2, Pending: 1, DCO: 1}, nil
	}
	for _, tc := range []struct {
		name       string
		verdict    string
		skipReview bool
		pending    bool
		want       stagelabels.Stage
	}{
		{name: "changes_requested, skip review on", verdict: "changes_requested", skipReview: true, want: stagelabels.ReadyForHumanMerge},
		{name: "requires_human, skip review on", verdict: "requires_human", skipReview: true, want: stagelabels.ReadyForHumanMerge},
		{name: "changes_requested, skip review on, checks running", verdict: "changes_requested", skipReview: true, pending: true, want: stagelabels.Reviewed},
		{name: "changes_requested, skip review off", verdict: "changes_requested", want: stagelabels.Fixing},
		{name: "requires_human, skip review off", verdict: "requires_human", want: stagelabels.NeedsDecision},
	} {
		api, closeAPI := seededStageAPI(t)
		t.Cleanup(closeAPI)
		clock := &contributorLaneClock{at: time.Date(2026, 12, 20, 1, 8, 0, 0, time.UTC)}
		raw := ContributorLaneVerdict{Configured: true, Verdict: tc.verdict}
		e, store := humanStageEngine(t, api.url, clock, &raw, 0)
		skip := tc.skipReview
		e.trustedBotAuthors = func() map[string]bool { return map[string]bool{bot: true} }
		e.trustedBotSkipReview = func() bool { return skip }
		if tc.pending {
			e.checkSummary = pendingChecks
		}
		pr := stagePR(9)
		pr.User = &gh.User{Login: gh.Ptr(bot), Type: gh.Ptr("Bot")}

		// What the self-authored sweep's trusted-bot lane does on an
		// auto-merge-off repository: note its verdict, record the PR.
		e.noteStageVerdict("acme", "widget", 9, e.trustedBotLaneVerdict("acme/widget", 9, "sha", laneTrustedBot, raw))
		e.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", pr, observeOnlyReasonRepoAutoMergeDisabled, false, nil)
		if _, err := e.ApplyStageLabels(context.Background()); err != nil {
			t.Fatalf("%s: ApplyStageLabels: %v", tc.name, err)
		}
		rec, ok := store.Get(stageKey("acme", "widget", 9))
		if !ok {
			t.Fatalf("%s: PR 9 has no stage record", tc.name)
		}
		if rec.Stage != tc.want {
			t.Fatalf("%s: stage %s (%s), want %s", tc.name, rec.Stage, rec.Reason, tc.want)
		}
		if tc.want == stagelabels.ReadyForHumanMerge && prstage.HumanMergeReason(rec.Reason) != prstage.HumanMergeReasonAutoMergeOff {
			t.Fatalf("%s: reason %q, want the auto-merge-off human merge", tc.name, rec.Reason)
		}
	}
}
