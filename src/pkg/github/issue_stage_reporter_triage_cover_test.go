package github

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// reporterTriageRow lists an untrusted reporter's issue the reporter-trust
// gate holds (bucket reporter_triage), as the enumeration does.
func reporterTriageRow(result *ActionableResult, number int, labels []string) {
	appendRepoWorkIssueDetail(result, Issue{
		Repo: "acme/widgets", Number: number, Author: "stranger", AuthorIsHuman: true,
		Labels: slices.Clone(labels),
	}, workBucketReporterTriage, reporterTriageAwaitingReason)
}

// claimLookupOf answers the duplicate-PR claim ledger read
// (SetPRClaimLookup) from a fixed set of claims, under the bare and the
// owner-qualified repo spelling.
func claimLookupOf(claims ...IssueClaim) func(repo string, number int) (IssueClaim, bool) {
	return func(repo string, number int) (IssueClaim, bool) {
		for _, c := range claims {
			if c.Issue == number && (repo == c.Repo || repo == "acme/"+c.Repo) {
				return c, true
			}
		}
		return IssueClaim{}, false
	}
}

// An untrusted reporter's issue the reporter-trust gate holds, wearing
// needs-triage (a triage bot puts it back whenever it comes off), is covered
// by a person's open PR that closes it. The issue sweep derived 015 from the
// reporter_triage bucket, the claim-ledger backfill moved the record to 040
// under the PR, and the next sweep put 015 back: the stage label flipped
// 040, 015, 040 on every pass. The sweep now reads the same ledger claim, so
// both writers say 040, the backfill finds nothing to heal, and nothing is
// written after the first pass.
func TestReporterTriageCoveredIssue_SweepAndBackfillAgree(t *testing.T) {
	const n, pr = 679, 744
	fake := newIssueStageServer(t)
	fake.prBodies[pr] = "Closes #679"
	fake.prAuthors[pr] = "maintainer"
	c := issueStageTestClient(t, fake.srv, true)
	c.coveredByPRLabel.mark("acme/widgets")
	ledger := backfillLedger(t, IssueClaim{Repo: "widgets", Issue: n, PRNumber: pr, PRRepo: "widgets", PRAuthor: "maintainer", ExternalAuthor: true, Closing: true})
	c.SetPRClaimLookup(ledger.Lookup)
	// The backfill reads the process-wide store, so the sweep runs on it too.
	store := stagelabels.Shared()
	key := stagelabels.Key("acme/widgets", n)
	forget := func() {
		store.Forget(key)
		store.Forget(stagelabels.Key("acme/widgets", pr))
	}
	forget()
	t.Cleanup(forget)

	labels := []string{"kind/bug", triageAwaitingLabel}
	addedSeen, removedSeen := 0, 0
	// settle applies a step's label writes to the issue, lets the triage
	// bot put needs-triage back, and makes the fresh read agree.
	settle := func() {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		for _, l := range fake.added[n][addedSeen:] {
			labels = addIssueLabel(labels, l)
		}
		addedSeen = len(fake.added[n])
		for _, l := range fake.removed[n][removedSeen:] {
			labels = removeIssueLabel(labels, l)
		}
		removedSeen = len(fake.removed[n])
		labels = addIssueLabel(labels, triageAwaitingLabel)
		fake.truth[n] = slices.Clone(labels)
	}
	sweep := func() {
		t.Helper()
		result := &ActionableResult{}
		reporterTriageRow(result, n, labels)
		syncSeeded(t, fake, c, result, store, time.Now())
		settle()
	}
	backfill := func() LedgerCoverBackfill {
		t.Helper()
		ResetRateLimitPacingForTest()
		res := c.BackfillCoveredByLedger(context.Background(), ledger, nil)
		settle()
		return res
	}
	var stages []string
	note := func(step string) {
		stages = append(stages, step+"="+stagelabels.Current(labels).Label())
	}

	sweep()
	note("sweep1")
	fake.mu.Lock()
	addsAfterFirst, removesAfterFirst := len(fake.added[n]), len(fake.removed[n])
	fake.mu.Unlock()
	res1 := backfill()
	note("backfill1")
	sweep()
	note("sweep2")
	res2 := backfill()
	note("backfill2")
	sweep()
	note("sweep3")

	want := stagelabels.CoveredByPR.Label()
	for _, s := range stages {
		if !strings.HasSuffix(s, "="+want) {
			t.Fatalf("stage per step = %v, want %s on every step (no flip between the sweep and the backfill)", stages, want)
		}
	}
	fake.mu.Lock()
	added, removed := slices.Clone(fake.added[n]), slices.Clone(fake.removed[n])
	fake.mu.Unlock()
	if slices.Contains(added, stagelabels.TriageNeeded.Label()) || slices.Contains(removed, stagelabels.CoveredByPR.Label()) {
		t.Fatalf("the stage flipped: added=%v removed=%v", added, removed)
	}
	if res1.Covered != 0 || res2.Covered != 0 {
		t.Fatalf("backfill healed a record the sweep had just written: first=%+v second=%+v", res1, res2)
	}
	if len(added) != addsAfterFirst || len(removed) != removesAfterFirst {
		t.Fatalf("labels written after the first sweep, want none: added=%v (first sweep %d) removed=%v (first sweep %d)", added, addsAfterFirst, removed, removesAfterFirst)
	}
	rec, _ := store.Get(key)
	if rec.Stage != stagelabels.CoveredByPR || rec.CoveringPR != stagelabels.Key("acme/widgets", pr) {
		t.Fatalf("record = %+v, want 040 under acme/widgets#%d", rec, pr)
	}
}

// The guards around that fix: only an open PR's ledger claim moves a
// reporter_triage issue to 040; an issue with no such claim keeps 015, and
// the existing claimed_by_pr derivation is unchanged.
func TestSyncIssueStageLabels_ReporterTriageLedgerCover(t *testing.T) {
	const (
		coveredTriage = 701 // reporter_triage, needs-triage, an open PR closes it
		coveredBare   = 702 // reporter_triage without needs-triage, an open PR closes it
		coveredByPR   = 703 // trusted author, claimed_by_pr bucket, no needs-triage
		uncovered     = 704 // reporter_triage, needs-triage, no ledger claim
		weakClaim     = 705 // reporter_triage, needs-triage, a hive "Refs" claim (040, partial)
		mergedClaim   = 706 // reporter_triage, needs-triage, the claiming PR merged
		externalRefs  = 707 // reporter_triage, needs-triage, a person's open PR that only references it
	)
	fake := newIssueStageServer(t)
	fake.prBodies[801] = "Closes #701"
	fake.prBodies[802] = "Fixes #702"
	c := issueStageTestClient(t, fake.srv, true)
	c.SetPRClaimLookup(claimLookupOf(
		IssueClaim{Repo: "widgets", Issue: coveredTriage, PRNumber: 801, PRRepo: "widgets", PRAuthor: "maintainer", ExternalAuthor: true, Closing: true},
		IssueClaim{Repo: "widgets", Issue: coveredBare, PRNumber: 802, PRRepo: "widgets", PRAuthor: "maintainer", ExternalAuthor: true, Closing: true},
		IssueClaim{Repo: "widgets", Issue: weakClaim, PRNumber: 805, PRRepo: "widgets", PRAuthor: "hive[bot]", Reference: true},
		IssueClaim{Repo: "widgets", Issue: mergedClaim, PRNumber: 806, PRRepo: "widgets", PRAuthor: "maintainer", ExternalAuthor: true, Closing: true, MergedPR: true, MergedAt: stageNow()},
		IssueClaim{Repo: "widgets", Issue: externalRefs, PRNumber: 807, PRRepo: "widgets", PRAuthor: "maintainer", ExternalAuthor: true, Reference: true},
	))
	result := &ActionableResult{}
	reporterTriageRow(result, coveredTriage, []string{triageAwaitingLabel})
	reporterTriageRow(result, coveredBare, []string{"kind/bug"})
	appendRepoWorkIssueDetail(result, Issue{
		Repo: "acme/widgets", Number: coveredByPR, Author: "maintainer", AuthorIsHuman: true, AuthorTrusted: true,
		Labels:       []string{"kind/bug"},
		ClaimContext: &IssueClaimContext{PRNumber: 803, Decision: ClaimDecisionCoveredByOpenPR},
	}, workBucketClaimedByPR, "Open external PR #803 covers this issue")
	reporterTriageRow(result, uncovered, []string{triageAwaitingLabel})
	reporterTriageRow(result, weakClaim, []string{triageAwaitingLabel})
	reporterTriageRow(result, mergedClaim, []string{triageAwaitingLabel})
	reporterTriageRow(result, externalRefs, []string{triageAwaitingLabel})

	store := stagelabels.NewStore("", stageNow)
	syncSeeded(t, fake, c, result, store, stageNow())

	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, tc := range []struct {
		number int
		want   stagelabels.Stage
	}{
		{coveredTriage, stagelabels.CoveredByPR},
		{coveredBare, stagelabels.CoveredByPR},
		{coveredByPR, stagelabels.CoveredByPR},
		{uncovered, stagelabels.TriageNeeded},
		// A hive-authored "Refs" claim is an open PR claim the scanner lane
		// refuses under open_pr_claim, so the sweep stages it 040 (partial)
		// instead of 015 (hivecommons/pluk#611).
		{weakClaim, stagelabels.CoveredByPR},
		{mergedClaim, stagelabels.TriageNeeded},
		{externalRefs, stagelabels.CoveredByPR},
	} {
		if got := fake.added[tc.number]; !slices.Equal(got, []string{tc.want.Label()}) {
			t.Errorf("#%d added %v, want exactly %s", tc.number, got, tc.want.Label())
		}
		if rec, _ := store.Get(stagelabels.Key("acme/widgets", tc.number)); rec.Stage != tc.want {
			t.Errorf("#%d record stage %s, want %s", tc.number, rec.Stage.Label(), tc.want.Label())
		}
	}
	// 040 settles triage: needs-triage comes off in the same write (once),
	// as on any covered issue. At 015 it stays.
	if !slices.Contains(fake.removed[coveredTriage], triageAwaitingLabel) {
		t.Errorf("#%d: %s must come off with the 040 write: removed=%v", coveredTriage, triageAwaitingLabel, fake.removed[coveredTriage])
	}
	for _, n := range []int{uncovered, mergedClaim} {
		if slices.Contains(fake.removed[n], triageAwaitingLabel) {
			t.Errorf("#%d at 015 must keep %s: removed=%v", n, triageAwaitingLabel, fake.removed[n])
		}
	}
	if rec, _ := store.Get(stagelabels.Key("acme/widgets", coveredTriage)); rec.CoveringPR != stagelabels.Key("acme/widgets", 801) {
		t.Errorf("#%d record names covering PR %q, want acme/widgets#801", coveredTriage, rec.CoveringPR)
	}
	// A person's "Refs #N" PR is a cover the guard suppresses for, staged as
	// "addresses part of it", the same answer the backfill's AddressedBy
	// gives (hivecommons/hive#15008).
	if rec, _ := store.Get(stagelabels.Key("acme/widgets", externalRefs)); !stageengine.ReasonIsPartialCover(rec.Reason) {
		t.Errorf("#%d record reason %q, want the partial-cover reason", externalRefs, rec.Reason)
	}
	// The hive's own "Refs #N" claim is the same 040: the scanner lane refuses
	// the issue under open_pr_claim, so the stage must say a PR covers it, with
	// the reason naming the partial cover and the record naming the PR.
	rec, _ := store.Get(stagelabels.Key("acme/widgets", weakClaim))
	if rec.Stage != stagelabels.CoveredByPR || !stageengine.ReasonIsPartialCover(rec.Reason) ||
		rec.CoveringPR != stagelabels.Key("acme/widgets", 805) {
		t.Errorf("#%d record = %+v, want 040 partial under acme/widgets#805", weakClaim, rec)
	}
	if !slices.Contains(fake.removed[weakClaim], triageAwaitingLabel) {
		t.Errorf("#%d: %s must come off at 040: removed=%v", weakClaim, triageAwaitingLabel, fake.removed[weakClaim])
	}
}

// The fix adds no hive write beyond the stage label on an issue the
// reporter-trust gate holds: the sweep's PR-link safeguard, which can post
// an issue stage-entry comment or edit a hive PR body, skips it. The same
// covering PR on an admitted (claimed_by_pr) issue still gets the comment.
func TestSyncIssueStageLabels_ReporterTriageCoverWritesOnlyTheStage(t *testing.T) {
	const (
		gatedRefs    = 751 // gated, a person's PR that only references it
		gatedNonBase = 752 // gated, a closing PR on a non-default base
		admitted     = 753 // admitted, the same PR as 752
	)
	fake := newIssueStageServer(t)
	fake.prBodies[851] = "Refs #751"
	fake.prBodies[852] = "Implements the fix"
	fake.prBases[852] = "release"
	c := issueStageTestClient(t, fake.srv, true)
	c.SetPRClaimLookup(claimLookupOf(
		IssueClaim{Repo: "widgets", Issue: gatedRefs, PRNumber: 851, PRRepo: "widgets", PRAuthor: "maintainer", ExternalAuthor: true, Reference: true},
		IssueClaim{Repo: "widgets", Issue: gatedNonBase, PRNumber: 852, PRRepo: "widgets", PRAuthor: "maintainer", ExternalAuthor: true, Closing: true},
	))
	result := &ActionableResult{}
	reporterTriageRow(result, gatedRefs, []string{triageAwaitingLabel})
	reporterTriageRow(result, gatedNonBase, []string{triageAwaitingLabel})
	appendRepoWorkIssueDetail(result, Issue{
		Repo: "acme/widgets", Number: admitted, Author: "maintainer", AuthorIsHuman: true, AuthorTrusted: true,
		ClaimContext: &IssueClaimContext{PRNumber: 852, PRRepo: "widgets", PRAuthor: "maintainer", ExternalAuthor: true, Closing: true, Decision: ClaimDecisionCoveredByOpenPR},
	}, workBucketClaimedByPR, "Open external PR #852 covers this issue")

	store := stagelabels.NewStore("", stageNow)
	syncSeeded(t, fake, c, result, store, stageNow())

	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, n := range []int{gatedRefs, gatedNonBase, admitted} {
		if rec, _ := store.Get(stagelabels.Key("acme/widgets", n)); rec.Stage != stagelabels.CoveredByPR {
			t.Errorf("#%d record stage %s, want %s", n, rec.Stage.Label(), stagelabels.CoveredByPR.Label())
		}
	}
	for _, n := range []int{gatedRefs, gatedNonBase} {
		if fake.comments[n] != 0 {
			t.Errorf("#%d: the hive commented on a held issue: %v", n, fake.commentBodies[n])
		}
	}
	if fake.comments[admitted] != 1 {
		t.Errorf("#%d: admitted issue comments = %d, want the one PR-link stage comment", admitted, fake.comments[admitted])
	}
	if fake.prLookups != 1 {
		t.Errorf("PR-link lookups = %d, want 1 (the admitted issue only)", fake.prLookups)
	}
	if len(fake.prPatches) != 0 {
		t.Errorf("PR bodies edited: %v", fake.prPatches)
	}
}
