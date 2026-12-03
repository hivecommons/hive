package review

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/outputschema"
)

// tokenFailureSummary is the reviewer text from projectbluefin/testsuite#1295
// (hivecommons/hive#21213): the review never ran because the reviewer's
// per-agent GitHub token was missing.
const tokenFailureSummary = "Could not review head 5f79c47f: the per-agent GitHub token for reviewer-3 is missing (/var/run/hive-metrics/agent-tokens/gh-token-reviewer-3.cache absent; gh refused with reason=token_cache_unavailable). No findings asserted."

func tokenFailureReports(sha string) []PerspectiveReport {
	var out []PerspectiveReport
	for _, p := range DefaultPerspectives {
		out = append(out, PerspectiveReport{
			AgentReport: outputschema.AgentReport{Summary: tokenFailureSummary},
			Perspective: p, Verdict: VerdictRequiresHuman, HiveAuthored: true,
			Repo: "acme/hive", Number: 7, HeadSHA: sha, ReporterAgent: "r1",
		})
	}
	return out
}

func tokenFailureArtifact(sha string, receivedAt time.Time) Artifact {
	agg := AggregateReports(tokenFailureReports(sha), AggregateOptions{})
	agg.RecordedAt = receivedAt
	for _, p := range DefaultPerspectives {
		agg.ReportReceipts = append(agg.ReportReceipts, ReportReceipt{Perspective: p, Agent: "r1", ReceivedAt: receivedAt})
	}
	return Artifact{Items: []Aggregate{agg}}
}

func TestHiveSideFailureText(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{tokenFailureSummary, true},
		{"gh refused with reason=token_cache_unavailable", true},
		{"Unable to review: GitHub API rate limit exceeded for the reviewer token.", true},
		{"Could not fetch the diff: Bad credentials (HTTP 401).", true},
		{"No findings asserted. The deploy credential rotation needs a maintainer's confirmation.", false},
		{"No findings asserted; the quota change needs an owner decision.", false},
		{"This PR rotates the deploy credential; a maintainer must confirm the new secret is provisioned.", false},
		{"The workflow raises the API quota for every run; needs an owner decision.", false},
		{"Could not review the generated file, it is too large; please split the PR.", false},
	} {
		if got := HiveSideFailureText(tc.text); got != tc.want {
			t.Errorf("HiveSideFailureText(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestAggregateReportsHiveSideFailureIsNotFinal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		hive   bool
		policy string
	}{
		{name: "hive-authored, escalate policy", hive: true, policy: "escalate"},
		{name: "hive-authored, resolve policy", hive: true},
		{name: "contributor", hive: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reports := tokenFailureReports("sha1")
			for i := range reports {
				reports[i].HiveAuthored = tc.hive
			}
			agg := AggregateReports(reports, AggregateOptions{SelfAuthoredDecisionPolicy: tc.policy})
			if agg.Verdict != VerdictIncomplete || !agg.ReviewError || agg.RequiresHuman || agg.DecisionRequested || agg.MergeEligible {
				t.Fatalf("verdict=%s review_error=%v requires_human=%v merge_eligible=%v reasons=%v, want an incomplete review_error that is neither a decision nor mergeable",
					agg.Verdict, agg.ReviewError, agg.RequiresHuman, agg.MergeEligible, agg.Reasons)
			}
			if len(agg.ReviewErrorPerspectives) != len(DefaultPerspectives) || len(agg.Perspectives) != 0 {
				t.Fatalf("review_error_perspectives=%v perspectives=%v, want every perspective unreported", agg.ReviewErrorPerspectives, agg.Perspectives)
			}
			if len(agg.Reasons) != 1 || !strings.HasPrefix(agg.Reasons[0], ReviewErrorReason+":") {
				t.Fatalf("reasons = %v, want one review_error reason", agg.Reasons)
			}
		})
	}
}

func TestAggregateReportsHiveSideFailureKeepsRealJudgement(t *testing.T) {
	reports := tokenFailureReports("sha1")
	reports[0].Summary = "This change rewrites how release secrets are scoped; a maintainer must decide whether that is intended."
	agg := AggregateReports(reports, AggregateOptions{})
	if agg.Verdict != VerdictRequiresHuman || agg.ReviewError {
		t.Fatalf("a real requires_human was reclassified: verdict=%s review_error=%v", agg.Verdict, agg.ReviewError)
	}
}

func TestPlanDispatchRetriesHiveSideFailureAfterBackoff(t *testing.T) {
	failedAt := time.Date(2026, 11, 28, 23, 45, 0, 0, time.UTC)
	artifact := tokenFailureArtifact("sha1", failedAt)
	state := DispatchState{
		Pending: pendingForHead("sha1", failedAt.Add(-10*time.Minute)),
		Human: []HumanReviewHold{{Repo: "acme/hive", Number: 7, HeadSHA: "sha1",
			Reason: "correctness" + RequiresHumanSummarySeparator + tokenFailureSummary, UpdatedAt: failedAt}},
	}

	early := PlanDispatch([]PullRequest{dispatchPR("sha1")}, artifact, state, pendingTTLOpts(failedAt.Add(5*time.Minute)))
	if len(early.ReviewKicks) != 0 {
		t.Fatalf("retried before the backoff: kicks=%d", len(early.ReviewKicks))
	}
	if len(early.State.Human) != 0 {
		t.Fatalf("hive-side failure kept on the Decide band: holds=%+v", early.State.Human)
	}
	if len(early.State.ReviewErrors) != 1 || early.State.ReviewErrors[0].Count != 1 {
		t.Fatalf("review_errors = %+v, want one failure recorded", early.State.ReviewErrors)
	}

	due := PlanDispatch([]PullRequest{dispatchPR("sha1")}, artifact, early.State, pendingTTLOpts(failedAt.Add(DefaultReviewErrorBackoff+time.Minute)))
	if len(due.ReviewKicks) != 1 {
		t.Fatalf("head not re-queued after the backoff: kicks=%d", len(due.ReviewKicks))
	}
	if got := due.ReviewKicks[0].Perspectives; len(got) != len(DefaultPerspectives) {
		t.Fatalf("re-asked perspectives = %v, want all of them", got)
	}
	if len(due.State.Human) != 0 || len(due.ReviewErrorEscalations) != 0 {
		t.Fatalf("first retry held or escalated: holds=%+v escalations=%+v", due.State.Human, due.ReviewErrorEscalations)
	}
	if due.State.ReviewErrors[0].Count != 1 {
		t.Fatalf("the same failure was counted twice: %+v", due.State.ReviewErrors)
	}
}

func TestPlanDispatchRepeatedHiveSideFailureEscalatesToOperator(t *testing.T) {
	failedAt := time.Date(2026, 11, 30, 18, 30, 0, 0, time.UTC)
	artifact := tokenFailureArtifact("sha1", failedAt)
	state := DispatchState{ReviewErrors: []ReviewErrorRetry{{Repo: "acme/hive", Number: 7, HeadSHA: "sha1",
		Count: ReviewErrorEscalateAfter - 1, FailedAt: failedAt.Add(-time.Hour)}}}

	plan := PlanDispatch([]PullRequest{dispatchPR("sha1")}, artifact, state, pendingTTLOpts(failedAt.Add(DefaultReviewErrorBackoff+time.Minute)))
	if len(plan.ReviewErrorEscalations) != 1 || plan.ReviewErrorEscalations[0].Count != ReviewErrorEscalateAfter {
		t.Fatalf("escalations = %+v, want one at %d failures", plan.ReviewErrorEscalations, ReviewErrorEscalateAfter)
	}
	if len(plan.ReviewKicks) != 0 {
		t.Fatalf("retried before the grown backoff (%s): kicks=%d", ReviewErrorBackoff(ReviewErrorEscalateAfter), len(plan.ReviewKicks))
	}
	if len(plan.State.Human) != 0 {
		t.Fatalf("repeated hive-side failure handed to the maintainer: holds=%+v", plan.State.Human)
	}
}

func TestMergeCollectedReviewErrorReplacesStoredRequiresHuman(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/" + ReviewVerdictsFile
	stored := Aggregate{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Verdict: VerdictRequiresHuman, RequiresHuman: true,
		Perspectives: map[Perspective]Verdict{PerspectiveCorrectness: VerdictRequiresHuman},
		Reasons:      []string{"correctness" + RequiresHumanSummarySeparator + tokenFailureSummary},
		RecordedAt:   time.Date(2026, 11, 28, 23, 45, 0, 0, time.UTC)}
	if err := WriteArtifact(path, Artifact{Items: []Aggregate{stored}}); err != nil {
		t.Fatal(err)
	}
	fresh := Artifact{Items: []Aggregate{AggregateReports(tokenFailureReports("sha1"), AggregateOptions{})}}
	merged, err := mergeCollected(fresh, dir, path, time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	agg, ok := merged.AggregateFor("acme/hive", 7, "sha1")
	if !ok || agg.Verdict != VerdictIncomplete || !agg.ReviewError {
		t.Fatalf("stored requires_human survived recollection: %+v", agg)
	}
}
