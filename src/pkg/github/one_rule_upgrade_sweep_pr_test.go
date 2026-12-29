package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const sweepHead = "aaaa111"

// parkedPR serves one open pull request the hive parked, acme/widget#1.
type parkedPR struct {
	author     string
	conclusion string
	noChecks   bool
	labels     []string
	comments   []map[string]any
	reviews    []map[string]any
	verdict    review.Verdict
	mergeKind  askpolicy.MergeKind
	removed    []string
}

func (p *parkedPR) sweep(t *testing.T, dir string) *OneRuleSweepReport {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const item = "/repos/acme/widget/issues/1"
		labels := []map[string]any{{"name": issueNeedsHumanLabel}}
		for _, name := range p.labels {
			labels = append(labels, map[string]any{"name": name})
		}
		var out any = []any{}
		switch {
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, item+"/labels/"):
			p.removed = append(p.removed, strings.TrimPrefix(r.URL.Path, item+"/labels/"))
		case r.URL.Path == item+"/labels":
			out = labels
		case r.URL.Path == "/repos/acme/widget/issues":
			out = []any{map[string]any{"number": 1, "labels": labels, "pull_request": map[string]any{"url": "x"}}}
		case r.URL.Path == item+"/timeline":
			out = []any{map[string]any{
				"event": "labeled", "created_at": stuckAt,
				"label": map[string]any{"name": issueNeedsHumanLabel},
				"actor": map[string]any{"login": stuckBot},
			}}
		case r.URL.Path == item+"/comments":
			out = p.comments
		case r.URL.Path == "/repos/acme/widget/pulls/1":
			out = map[string]any{
				"number": 1, "state": "open", "mergeable_state": "clean",
				"head": map[string]any{"sha": sweepHead},
				"user": map[string]any{"login": p.author}, "author_association": "NONE",
			}
		case r.URL.Path == "/repos/acme/widget/pulls/1/reviews":
			out = p.reviews
		case r.URL.Path == "/repos/acme/widget/commits/"+sweepHead+"/check-runs":
			if p.noChecks {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			out = map[string]any{"total_count": 1, "check_runs": []any{map[string]any{
				"id": 1, "name": "test", "head_sha": sweepHead, "status": "completed", "conclusion": p.conclusion,
			}}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	c := NewClientForTest(srv.URL, "acme", []string{"widget"}, prTestLogger())
	c.SetAppBotLogin(stuckBot)
	c.SetOneRule(OneRuleHooks{Mode: func() string { return config.OneRuleModeEnforce }})

	artifact := filepath.Join(t.TempDir(), "review-verdicts.json")
	if p.verdict != "" {
		agg := review.Aggregate{
			Repo: "acme/widget", Number: 1, HeadSHA: sweepHead, Verdict: p.verdict,
			MergeEligible: p.verdict == review.VerdictApprove,
			Perspectives:  map[review.Perspective]review.Verdict{review.PerspectiveSecurity: p.verdict},
			RecordedAt:    stuckAt,
		}
		if err := review.WriteArtifact(artifact, review.Artifact{Items: []review.Aggregate{agg}}); err != nil {
			t.Fatal(err)
		}
	}
	store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stages.json"), nil)
	key := stagelabels.Key("acme/widget", 1)
	store.ObserveHead(key, sweepHead, stagelabels.Reviewed, sweepParkOwnReason)
	store.SetMergeKind(key, sweepHead, string(p.mergeKind))

	report, err := c.SweepOneRuleUpgrade(context.Background(), OneRuleSweepOptions{DataDir: dir, ReviewArtifactPath: artifact, Records: store})
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestUpgradeSweepReleasesOnlyAStalePullRequestPark(t *testing.T) {
	changeRequest := func(commit string) []map[string]any {
		return []map[string]any{{"id": 1, "state": "CHANGES_REQUESTED", "commit_id": commit, "submitted_at": stuckAt, "user": map[string]any{"login": "alice", "type": "User"}}}
	}
	ready := func(p parkedPR) parkedPR {
		p.conclusion, p.verdict = "success", review.VerdictApprove
		return p
	}
	for _, tc := range []struct {
		name string
		pr   parkedPR
		want string
	}{
		{name: "red CI", pr: parkedPR{conclusion: "failure"}, want: OneRuleSweepReleased},
		{name: "ready for the hive to merge", pr: ready(parkedPR{}), want: OneRuleSweepReleased},
		{name: "a change request nobody answered", pr: ready(parkedPR{reviews: changeRequest(sweepHead)}), want: OneRuleSweepReleased},
		{name: "a fix pushed after a change request", pr: ready(parkedPR{reviews: changeRequest("0000old")}), want: OneRuleSweepKeptAsk + string(askpolicy.AskPRHiveMayNotMerge)},
		{name: "a kind the hive may not merge", pr: ready(parkedPR{mergeKind: askpolicy.MergeKindBreakingChange}), want: OneRuleSweepKeptAsk + string(askpolicy.AskPRHiveMayNotMerge)},
		{name: "the review asked for a person", pr: parkedPR{conclusion: "success", verdict: review.VerdictRequiresHuman}, want: OneRuleSweepKeptReview},
		{name: "an outside author", pr: parkedPR{author: "stranger", conclusion: "failure"}, want: OneRuleSweepKeptOutside},
		{name: "a trust hold", pr: parkedPR{conclusion: "failure", comments: []map[string]any{stuckComment(stuckBot, ReporterTrustNoticeMarker, 0)}}, want: OneRuleSweepKeptHold},
		{name: "a hold label", pr: parkedPR{conclusion: "failure", labels: []string{"hold"}}, want: OneRuleSweepKeptHold},
		{name: "the adjudicator has it", pr: parkedPR{conclusion: "failure", labels: []string{askpolicy.LabelAdjudicating}}, want: OneRuleSweepKeptGuard},
		{name: "unreadable checks", pr: parkedPR{noChecks: true}, want: OneRuleSweepKeptUnread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.pr.author == "" {
				tc.pr.author = stuckBot
			}
			report := tc.pr.sweep(t, t.TempDir())
			if len(report.Items) != 1 || report.Items[0].Verdict != tc.want {
				t.Fatalf("items = %+v, want %q", report.Items, tc.want)
			}
			released := tc.want == OneRuleSweepReleased
			if slices.Contains(tc.pr.removed, issueNeedsHumanLabel) != released || (!released && len(tc.pr.removed) != 0) {
				t.Fatalf("removed %v, want the park lifted: %v", tc.pr.removed, released)
			}
		})
	}
}

func TestUpgradeSweepStillSweepsPullRequestsAfterAnIssueOnlyRun(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, OneRuleSweepID+".done"), []byte("done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pr := &parkedPR{author: stuckBot, conclusion: "failure"}
	if report := pr.sweep(t, dir); report == nil || report.ByVerdict[OneRuleSweepReleased] != 1 {
		t.Fatalf("report = %+v, want the pull request released", report)
	}
	if report := pr.sweep(t, dir); report != nil {
		t.Fatalf("a second run: %+v, want nothing to do", report)
	}
}
