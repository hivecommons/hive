package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The verdict refresh feeds the fix dispatcher's per-PR attempts into the
// aggregate (review.AggregateOptions.FixAttemptsFor) for PRs the hive
// adopted in place and did not open (the stage store's live adoption), so
// an adopted contributor PR the dispatcher stopped fixing gets the fix
// cycle cap's requires_human. The hive's own PRs keep their verdict:
// at the cap the stage engine's fixer-exhausted route (re-author, or 085
// fixer-exhausted) handles them, and a requires_human would pre-empt it.

const fixCapOlderHead = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func fixCapConfig() *config.Config {
	c := reviewSwarmConfig()
	c.Project.Org = "acme"
	c.Project.AIAuthor = "widgets-agent"
	c.GitHub.AppSlug = "widgets-hive"
	return c
}

func fixCapState(attempts map[int]int) review.DispatchState {
	var state review.DispatchState
	for number, n := range attempts {
		state.FixAttempts = append(state.FixAttempts, review.FixAttempt{Repo: "acme/widgets", Number: number, HeadSHA: fixCapOlderHead, Agent: "scanner", Attempts: n})
	}
	return state
}

func TestReviewFixAttemptsForScopesToLiveInPlaceAdoptions(t *testing.T) {
	cfg := fixCapConfig()
	attempts := map[int]int{}
	for n := 7; n <= 13; n++ {
		attempts[n] = review.DefaultFixCycleCap
	}
	state := fixCapState(attempts)
	// A sixth fix still running on PR 9's live head.
	state.Fixes = []review.PendingFix{{Repo: "acme/widgets", Number: 9, HeadSHA: reviewTestSHA, Agent: "scanner", Attempts: review.DefaultFixCycleCap}}
	for _, n := range []int{7, 8, 9, 10, 11, 12} {
		adoptInPlace(t, "acme/widgets", n, reviewTestSHA)
	}
	// PR 12 was adopted in place, and a person took it back: its fix
	// history stays in the dispatch state, its adoption does not.
	stagelabels.Shared().ClearAdoption(stagelabels.Key("acme/widgets", 12))
	prs := []review.PullRequest{
		{Repo: "widgets", Number: 7, Author: "contributor"},
		{Repo: "acme/widgets", Number: 8, Author: "widgets-hive[bot]"},
		{Repo: "acme/widgets", Number: 9, Author: "contributor"},
		{Repo: "acme/widgets", Number: 10, Author: "widgets-agent"},
		{Repo: "acme/widgets", Number: 11, Author: "other-app[bot]", AppAuthored: true},
		{Repo: "acme/widgets", Number: 12, Author: "contributor"},
		// Never adopted: a contributor PR the hive does not fix.
		{Repo: "acme/widgets", Number: 13, Author: "contributor"},
	}
	fn := reviewFixAttemptsFor(cfg, state, prs)
	if fn == nil {
		t.Fatal("no per-PR fix attempts for a dispatch state with an adopted contributor PR at the cap")
	}
	cases := []struct {
		name   string
		number int
		want   int
	}{
		{name: "contributor PR adopted in place, at the cap (bare repo in the target)", number: 7, want: review.DefaultFixCycleCap},
		{name: "the App's own PR (hive identity)", number: 8},
		{name: "a fix still running on the head", number: 9},
		{name: "the ai_author's PR", number: 10},
		{name: "a PR the App login opened (AppAuthored)", number: 11},
		{name: "formerly adopted, no longer", number: 12},
		{name: "never adopted", number: 13},
	}
	for _, tc := range cases {
		if got := fn("acme/widgets", tc.number, reviewTestSHA); got != tc.want {
			t.Errorf("%s: attempts = %d, want %d", tc.name, got, tc.want)
		}
	}
	if reviewFixAttemptsFor(cfg, state, prs[1:2]) != nil {
		t.Fatal("only the hive's own PR targeted: want no per-PR source at all")
	}
}

// writeFixCapReport records one perspective's verdict on PR number at
// reviewTestSHA.
func writeFixCapReport(t *testing.T, dir string, number int, p review.Perspective, verdict review.Verdict, hiveAuthored bool) {
	t.Helper()
	report := review.PerspectiveReport{
		AgentReport: outputschema.AgentReport{
			Lane: "review-swarm", Kind: outputschema.KindReview, Summary: string(p) + " review",
			Findings: []outputschema.Finding{}, PRsOpened: []outputschema.PROpened{}, BeadsFiled: []outputschema.BeadFiled{},
		},
		Repo: "acme/widgets", Number: number, HeadSHA: reviewTestSHA, Perspective: p, Verdict: verdict, HiveAuthored: hiveAuthored,
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, review.ReportFilePrefix(report.Repo, report.Number)+string(p)+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshReviewVerdictsFixCycleCapForContributorPROnly(t *testing.T) {
	dir := redirectReviewPaths(t)
	adoptInPlace(t, "acme/widgets", 7, reviewTestSHA)
	// The hive's own PR with an adoption record still keeps its route.
	adoptInPlace(t, "acme/widgets", 8, reviewTestSHA)
	if err := review.WriteDispatchState("", fixCapState(map[int]int{7: review.DefaultFixCycleCap, 8: review.DefaultFixCycleCap})); err != nil {
		t.Fatal(err)
	}
	for _, pr := range []struct {
		number int
		hive   bool
	}{{7, false}, {8, true}} {
		for _, p := range review.DefaultPerspectives {
			verdict := review.VerdictApprove
			if p == review.PerspectiveCorrectness {
				verdict = review.VerdictChangesRequested
			}
			writeFixCapReport(t, dir, pr.number, p, verdict, pr.hive)
		}
	}
	refreshReviewVerdictsForPRs(fixCapConfig(), []review.PullRequest{
		{Repo: "acme/widgets", Number: 7, Author: "contributor"},
		{Repo: "acme/widgets", Number: 8, Author: "widgets-hive[bot]"},
	}, restoreTestLogger())
	artifact, err := review.LoadArtifact("")
	if err != nil {
		t.Fatal(err)
	}
	contributor, ok := artifact.AggregateFor("acme/widgets", 7, reviewTestSHA)
	if !ok {
		t.Fatalf("no verdict for the contributor PR: %+v", artifact)
	}
	if contributor.Verdict != review.VerdictRequiresHuman || !strings.Contains(strings.Join(contributor.Reasons, " "), "fix cycle cap reached (6/6)") {
		t.Fatalf("contributor PR at the cap = %s (%v), want requires_human on the fix cycle cap", contributor.Verdict, contributor.Reasons)
	}
	own, ok := artifact.AggregateFor("acme/widgets", 8, reviewTestSHA)
	if !ok {
		t.Fatalf("no verdict for the hive's own PR: %+v", artifact)
	}
	if own.Verdict != review.VerdictChangesRequested || !own.FixCycle {
		t.Fatalf("hive's own PR at the cap = %s (%v), want changes_requested for the stage engine's fixer-exhausted route", own.Verdict, own.Reasons)
	}
}
