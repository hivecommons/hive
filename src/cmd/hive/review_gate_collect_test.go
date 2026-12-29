package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review"
)

// The live rows: hivecommons/hotshot#418 to #424 on 2026-12-22. Reviewers
// recorded all five perspectives for each head through the off-pod verdict
// route; the merge gate read review-verdicts.json, which the eval cycle had
// not refreshed yet, and held #421 as no-review-bundle at 12:42:00, 12:49:37
// and 12:50:43 UTC with the five approvals on file since 12:35:18, and #418
// as awaiting-review-approval from a two-perspective aggregate collected at
// 06:56 (hivecommons/hive#26132).
const (
	hotshotRepo    = "hivecommons/hotshot"
	hotshotHead418 = "bec4efb686ada42c4a2b98cadcdeb6dfd2ae88a6"
	hotshotHead421 = "66b2412aa3ad42b54c5c1e3653fd2266afc5c858"
)

func hotshotGateConfig() *config.Config {
	c := reviewSwarmConfig()
	c.Project.Org = "hivecommons"
	return c
}

func writeHotshotReport(t *testing.T, dir string, number int, head string, p review.Perspective, verdict review.Verdict, arrived time.Time) {
	t.Helper()
	report := review.PerspectiveReport{
		AgentReport: outputschema.AgentReport{
			Lane: "review-swarm", Kind: outputschema.KindReview, Summary: string(p) + " review",
			Findings: []outputschema.Finding{}, PRsOpened: []outputschema.PROpened{}, BeadsFiled: []outputschema.BeadFiled{},
		},
		Repo: hotshotRepo, Number: number, HeadSHA: head, Perspective: p, Verdict: verdict, ReceivedAt: arrived,
	}
	if verdict == review.VerdictChangesRequested {
		report.Findings = []outputschema.Finding{{Title: "broken link", Severity: outputschema.SeverityMedium, Summary: "the runbook link is dead"}}
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, review.ReportFilePrefix(hotshotRepo, number)+string(p)+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// gateOutcomeOwed is the gate's reading "the swarm has not settled this
// head": review-gate:no-review-bundle or review-gate:awaiting-review-approval.
func gateOutcomeOwed(v automerge.ReviewGateVerdict) bool {
	return !v.Loaded || !v.Found || v.Verdict == string(review.VerdictIncomplete) || (v.Verdict == string(review.VerdictApprove) && !v.Approved)
}

// A head with every perspective on file is approved by the gate on the same
// evaluation, without waiting for the eval cycle to aggregate it.
func TestReviewGateCollectsRecordedVerdictsBeforeHolding(t *testing.T) {
	dir := redirectReviewPaths(t)
	cfg := hotshotGateConfig()
	gate := selfMergeReviewGate(cfg, restoreTestLogger(), nil)
	if gate.Collect == nil {
		t.Fatal("selfMergeReviewGate installs no Collect: the gate reads only what the last eval cycle aggregated")
	}
	recorded := time.Now().UTC().Add(-7 * time.Minute)
	for i, p := range review.DefaultPerspectives {
		writeHotshotReport(t, dir, 421, hotshotHead421, p, review.VerdictApprove, recorded.Add(time.Duration(i)*time.Second))
	}

	// What the gate read at 12:42:00: no aggregate for the head.
	if v := gate.Verdict(hotshotRepo, 421, hotshotHead421); v.Found {
		t.Fatalf("before any collect the artifact already holds the head: %+v", v)
	}
	if !gate.Collect(hotshotRepo, 421, hotshotHead421, []string{"size/M", "dco"}) {
		t.Fatal("Collect = false with five uncollected approvals on file for the head")
	}
	v := gate.Verdict(hotshotRepo, 421, hotshotHead421)
	if !v.Found || !v.Approved || v.Verdict != string(review.VerdictApprove) {
		t.Fatalf("after Collect the gate reads %+v, want the recorded approve", v)
	}
	// The verdict is on the same record the reviewer lane and the Review
	// track read, so the head is settled for all three at once.
	artifact, err := review.LoadArtifact("")
	if err != nil {
		t.Fatal(err)
	}
	if !artifact.HasAggregateApproval(hotshotRepo, 421, hotshotHead421) {
		t.Fatal("the collected approve is not in review-verdicts.json")
	}
	// Nothing new on file: the next sweep does not collect again.
	if gate.Collect(hotshotRepo, 421, hotshotHead421, nil) {
		t.Fatal("Collect ran again with no report newer than the aggregate")
	}
}

// hotshot#418: an incomplete aggregate from two perspectives, then the other
// three recorded later. The gate said awaiting-review-approval until the next
// cycle; it now folds them in and approves.
func TestReviewGateCollectCompletesAnIncompleteAggregate(t *testing.T) {
	dir := redirectReviewPaths(t)
	cfg := hotshotGateConfig()
	gate := selfMergeReviewGate(cfg, restoreTestLogger(), nil)
	early := time.Now().UTC().Add(-6 * time.Hour)
	for _, p := range []review.Perspective{review.PerspectiveSecurity, review.PerspectiveCorrectness} {
		writeHotshotReport(t, dir, 418, hotshotHead418, p, review.VerdictApprove, early)
	}
	refreshReviewVerdictsForPRs(cfg, []review.PullRequest{{Repo: hotshotRepo, Number: 418}}, restoreTestLogger())
	if v := gate.Verdict(hotshotRepo, 418, hotshotHead418); !v.Found || v.Approved || !gateOutcomeOwed(v) {
		t.Fatalf("two of five perspectives read as %+v, want an incomplete aggregate", v)
	}
	// Every report on file is in the aggregate: nothing to collect.
	if gate.Collect(hotshotRepo, 418, hotshotHead418, nil) {
		t.Fatal("Collect ran with no report newer than the incomplete aggregate")
	}
	late := time.Now().UTC().Add(time.Minute)
	for _, p := range review.DefaultPerspectives {
		if p == review.PerspectiveSecurity || p == review.PerspectiveCorrectness {
			continue
		}
		writeHotshotReport(t, dir, 418, hotshotHead418, p, review.VerdictApprove, late)
	}
	if !gate.Collect(hotshotRepo, 418, hotshotHead418, nil) {
		t.Fatal("Collect = false with three perspectives recorded after the incomplete aggregate")
	}
	if v := gate.Verdict(hotshotRepo, 418, hotshotHead418); !v.Approved {
		t.Fatalf("after Collect the gate reads %+v, want approved", v)
	}
}

// A recorded change request is collected as one: the gate holds on it for
// the right reason instead of calling the head unreviewed.
func TestReviewGateCollectKeepsAChangeRequestAHold(t *testing.T) {
	dir := redirectReviewPaths(t)
	gate := selfMergeReviewGate(hotshotGateConfig(), restoreTestLogger(), nil)
	at := time.Now().UTC().Add(-time.Minute)
	for _, p := range review.DefaultPerspectives {
		verdict := review.VerdictApprove
		if p == review.PerspectiveDocsCurrency {
			verdict = review.VerdictChangesRequested
		}
		writeHotshotReport(t, dir, 421, hotshotHead421, p, verdict, at)
	}
	if !gate.Collect(hotshotRepo, 421, hotshotHead421, nil) {
		t.Fatal("Collect = false with reports on file")
	}
	v := gate.Verdict(hotshotRepo, 421, hotshotHead421)
	if !v.Found || v.Approved || gateOutcomeOwed(v) || len(v.ChangesRequested) != 1 || v.ChangesRequested[0] != string(review.PerspectiveDocsCurrency) {
		t.Fatalf("gate reads %+v, want a settled change request from docs-currency", v)
	}
}

func TestReviewGateCollectLeavesTheseToTheEvalCycle(t *testing.T) {
	write := func(t *testing.T) (string, *config.Config) {
		dir := redirectReviewPaths(t)
		for _, p := range review.DefaultPerspectives {
			writeHotshotReport(t, dir, 421, hotshotHead421, p, review.VerdictApprove, time.Now().UTC().Add(-time.Minute))
		}
		return dir, hotshotGateConfig()
	}
	uncollected := func(t *testing.T) {
		t.Helper()
		if artifact, err := review.LoadArtifact(""); err == nil {
			if _, ok := artifact.AggregateFor(hotshotRepo, 421, hotshotHead421); ok {
				t.Fatal("the head was collected")
			}
		}
	}
	t.Run("no config", func(t *testing.T) {
		write(t)
		if reviewGateCollector(nil, restoreTestLogger())(hotshotRepo, 421, hotshotHead421, nil) {
			t.Fatal("Collect ran without a config")
		}
		uncollected(t)
	})
	t.Run("the clanker-requested policy is still deciding on the PR", func(t *testing.T) {
		_, cfg := write(t)
		old := reviewClankerBlocked
		t.Cleanup(func() { reviewClankerBlocked = old })
		var sawLabels []string
		reviewClankerBlocked = func(repo string, number int, labels []string) bool {
			sawLabels = labels
			return repo == hotshotRepo && number == 421
		}
		if reviewGateCollector(cfg, restoreTestLogger())(hotshotRepo, 421, hotshotHead421, []string{"clanker-requested"}) {
			t.Fatal("Collect ran for a PR the clanker policy blocks")
		}
		if len(sawLabels) != 1 || sawLabels[0] != "clanker-requested" {
			t.Fatalf("the policy was asked with labels %v, want the PR's", sawLabels)
		}
		uncollected(t)
	})
	t.Run("a PR the hive adopted in place", func(t *testing.T) {
		_, cfg := write(t)
		adoptInPlace(t, hotshotRepo, 421, hotshotHead421)
		if reviewGateCollector(cfg, restoreTestLogger())(hotshotRepo, 421, hotshotHead421, nil) {
			t.Fatal("Collect ran for an adopted PR, whose fix cycle cap needs the author the gate does not have")
		}
		uncollected(t)
	})
	t.Run("nothing on file for the head", func(t *testing.T) {
		_, cfg := write(t)
		if reviewGateCollector(cfg, restoreTestLogger())(hotshotRepo, 421, hotshotHead418, nil) {
			t.Fatal("Collect ran for a head with no report on file")
		}
		uncollected(t)
	})
}

// A report that arrives after a collect is collected; the same report is not
// collected twice even when the aggregate's timestamp cannot show it was
// (the merge keeps a settled non-approve verdict and its timestamp over an
// incomplete re-collect).
func TestReviewGateCollectRunsOncePerNewReport(t *testing.T) {
	dir := redirectReviewPaths(t)
	cfg := hotshotGateConfig()
	collect := reviewGateCollector(cfg, restoreTestLogger())
	settled := time.Now().UTC().Add(-time.Hour)
	if err := review.WriteArtifact("", review.Artifact{Items: []review.Aggregate{{
		Repo: hotshotRepo, Number: 421, HeadSHA: hotshotHead421, Verdict: review.VerdictRequiresHuman, RequiresHuman: true,
		DecisionRequested: true, DecisionQuestion: "may this land?", RecordedAt: settled, FirstRecordedAt: settled,
		Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveSecurity: review.VerdictRequiresHuman},
	}}}); err != nil {
		t.Fatal(err)
	}
	first := settled.Add(10 * time.Minute)
	writeHotshotReport(t, dir, 421, hotshotHead421, review.PerspectiveStyle, review.VerdictApprove, first)
	if !collect(hotshotRepo, 421, hotshotHead421, nil) {
		t.Fatal("Collect = false for a report newer than the aggregate")
	}
	if collect(hotshotRepo, 421, hotshotHead421, nil) {
		t.Fatal("the same report was collected a second time")
	}
	writeHotshotReport(t, dir, 421, hotshotHead421, review.PerspectiveCorrectness, review.VerdictApprove, first.Add(time.Minute))
	if !collect(hotshotRepo, 421, hotshotHead421, nil) {
		t.Fatal("Collect = false for a report newer than the last one collected")
	}
}

func TestReviewGateCollectMemoIsBounded(t *testing.T) {
	const bound = 2
	at := time.Date(2026, 12, 22, 12, 35, 18, 0, time.UTC)
	memo := &reviewGateCollectMemo{max: bound}
	if !memo.admit("hivecommons/hotshot#421@66b2412", at) {
		t.Fatal("a first report was not admitted")
	}
	if memo.admit("hivecommons/hotshot#421@66b2412", at) {
		t.Fatal("the same report was admitted twice")
	}
	if memo.admit("hivecommons/hotshot#421@66b2412", at.Add(-time.Second)) {
		t.Fatal("an older report was admitted after a newer one")
	}
	if !memo.admit("hivecommons/hotshot#421@66b2412", at.Add(time.Second)) {
		t.Fatal("a newer report was not admitted")
	}
	if !memo.admit("hivecommons/hotshot#418@bec4efb", at) || len(memo.seen) != bound {
		t.Fatalf("memo holds %d heads, want %d", len(memo.seen), bound)
	}
	// At the bound the memo is forgotten wholesale rather than grown.
	if !memo.admit("hivecommons/hotshot#423@e75cf3d", at) || len(memo.seen) != 1 {
		t.Fatalf("memo holds %d heads after passing its bound of %d, want 1", len(memo.seen), bound)
	}
	if !memo.admit("hivecommons/hotshot#421@66b2412", at) {
		t.Fatal("a forgotten head was not admitted again")
	}
}

// The reviewer lane withholds a head as review_settled when
// review.Artifact.AggregateFor finds a settled aggregate for it
// (github.ReviewQueueEntry.Reviewed without ReviewIncomplete, falling back to
// the repository's short name). The gate must then never read the same head
// as owing a verdict: a head no reviewer may claim and the gate will not
// accept can never move.
func TestReviewGateAndReviewerLaneReadOneVerdict(t *testing.T) {
	approve := func(repo, head string) review.Aggregate {
		return review.Aggregate{Repo: repo, Number: 421, HeadSHA: head, Verdict: review.VerdictApprove, MergeEligible: true,
			Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveSecurity: review.VerdictApprove}}
	}
	incomplete := approve(hotshotRepo, hotshotHead421)
	incomplete.Verdict, incomplete.MergeEligible = review.VerdictIncomplete, false
	changes := approve(hotshotRepo, hotshotHead421)
	changes.Verdict, changes.MergeEligible = review.VerdictChangesRequested, false
	changes.Perspectives[review.PerspectiveSecurity] = review.VerdictChangesRequested
	cases := []struct {
		name        string
		artifact    review.Artifact
		wantSettled bool
	}{
		{name: "no aggregate (hotshot#421 before the collect)", artifact: review.Artifact{}},
		{name: "another head's aggregate", artifact: review.Artifact{Items: []review.Aggregate{approve(hotshotRepo, hotshotHead418)}}},
		{name: "incomplete aggregate (hotshot#418)", artifact: review.Artifact{Items: []review.Aggregate{incomplete}}},
		{name: "approve", artifact: review.Artifact{Items: []review.Aggregate{approve(hotshotRepo, hotshotHead421)}}, wantSettled: true},
		{name: "changes requested", artifact: review.Artifact{Items: []review.Aggregate{changes}}, wantSettled: true},
		{name: "approve recorded under an abbreviated head", artifact: review.Artifact{Items: []review.Aggregate{approve(hotshotRepo, hotshotHead421[:12])}}, wantSettled: true},
		{name: "approve recorded under an upper-case head", artifact: review.Artifact{Items: []review.Aggregate{approve(hotshotRepo, "66B2412AA3AD42B54C5C1E3653FD2266AFC5C858")}}, wantSettled: true},
		{name: "approve recorded under the short repo name", artifact: review.Artifact{Items: []review.Aggregate{approve("hotshot", hotshotHead421)}}, wantSettled: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The lane's own reading (github.buildReviewQueueEntry).
			agg, reviewed := tc.artifact.AggregateFor(hotshotRepo, 421, hotshotHead421)
			if !reviewed {
				agg, reviewed = tc.artifact.AggregateFor("hotshot", 421, hotshotHead421)
			}
			laneSettled := reviewed && agg.Verdict != review.VerdictIncomplete
			if laneSettled != tc.wantSettled {
				t.Fatalf("lane settled = %t, want %t", laneSettled, tc.wantSettled)
			}
			v := selfMergeReviewGateVerdictFromArtifact(tc.artifact, hotshotRepo, 421, hotshotHead421)
			if owed := gateOutcomeOwed(v); owed == laneSettled {
				t.Fatalf("lane settled = %t but the gate reads %+v (owes a verdict = %t): no reviewer may claim a head the gate will not accept", laneSettled, v, owed)
			}
		})
	}
	// A repository with no owner part has no short name to fall back to.
	if v := selfMergeReviewGateVerdictFromArtifact(review.Artifact{Items: []review.Aggregate{approve("other", hotshotHead421)}}, "hotshot", 421, hotshotHead421); v.Found {
		t.Fatalf("a bare repo name matched another repository's aggregate: %+v", v)
	}
}

// hivecommons/hive#27880 on 2026-12-29: five approvals on file, and the
// contributor lane's own reading of the verdict stayed empty until the next
// eval cycle. The collector the merge gate installs settles that reading too,
// and a review short of a perspective or with a change request stays
// unapproved.
func TestReviewGateCollectSettlesTheContributorLaneVerdict(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reports map[review.Perspective]review.Verdict
		want    bool
	}{
		{name: "all approve", want: true},
		{name: "one asks for changes", reports: map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictChangesRequested}},
		{name: "security asks a person", reports: map[review.Perspective]review.Verdict{review.PerspectiveSecurity: review.VerdictRequiresHuman}},
		{name: "one is missing", reports: map[review.Perspective]review.Verdict{review.PerspectiveStyle: ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := redirectReviewPaths(t)
			cfg := hotshotGateConfig()
			gate := selfMergeReviewGate(cfg, restoreTestLogger(), nil)
			verdict := contributorLaneVerdictFunc(cfg, restoreTestLogger())
			for _, p := range review.DefaultPerspectives {
				v, set := tc.reports[p]
				if !set {
					v = review.VerdictApprove
				}
				if v != "" {
					writeHotshotReport(t, dir, 421, hotshotHead421, p, v, time.Now().UTC().Add(-time.Minute))
				}
			}
			if v := verdict(hotshotRepo, 421, hotshotHead421); v.Approved || v.Verdict != "" {
				t.Fatalf("before a collect the lane reads %+v, want no verdict", v)
			}
			if !gate.Collect(hotshotRepo, 421, hotshotHead421, nil) {
				t.Fatal("Collect = false with uncollected reports on file")
			}
			if v := verdict(hotshotRepo, 421, hotshotHead421); v.Approved != tc.want || v.Verdict == "" {
				t.Fatalf("after a collect the lane reads %+v, want approved = %v", v, tc.want)
			}
		})
	}
}
