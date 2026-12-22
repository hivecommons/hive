package github

import (
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The covering-PR agreement (hivecommons/pluk#601, #611): an issue an open
// pull request claims is stage/040-covered-by-pr however the sweep reached it
// — the actionable list, a work-detail row, or an out-of-cycle fact — because
// the scanner lane refuses that same issue under open_pr_claim. A label that
// said 010 while the lane withheld the issue advertised work no scanner could
// take. These cases drive the sweep with the enumeration view and the claim
// ledger the duplicate-PR guard would use.

const (
	coverAgreeIssue = 611
	coverAgreePR    = 612
)

// coverAgreeClaim is the ledger claim a hive PR that closes the issue records.
func coverAgreeClaim(reference bool) IssueClaim {
	return IssueClaim{
		Repo: "widgets", Issue: coverAgreeIssue, PRNumber: coverAgreePR, PRRepo: "widgets",
		PRAuthor: "hive[bot]", Closing: !reference, Reference: reference,
	}
}

// coverAgreeSweep runs one issue stage sweep over a single actionable issue,
// with the claim ledger answering from ledgerClaims (nil = no claim at all),
// and returns the labels the sweep wrote plus the store record it left.
func coverAgreeSweep(t *testing.T, worn []string, item Issue, ledgerClaims ...IssueClaim) ([]string, stagelabels.Record) {
	t.Helper()
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	c.coveredByPRLabel.mark(item.Repo)
	c.SetPRClaimLookup(claimLookupOf(ledgerClaims...))
	store := stagelabels.NewStore("", stageNow)
	key := stagelabels.Key(item.Repo, item.Number)
	store.Forget(key)
	store.Forget(stagelabels.Key(item.Repo, coverAgreePR))
	t.Cleanup(func() {
		store.Forget(key)
		store.Forget(stagelabels.Key(item.Repo, coverAgreePR))
	})

	item.Labels = slices.Clone(worn)
	result := &ActionableResult{Issues: IssueResult{Items: []Issue{item}, Count: 1}}
	syncSeeded(t, fake, c, result, store, stageNow())

	fake.mu.Lock()
	added := slices.Clone(fake.added[item.Number])
	fake.mu.Unlock()
	rec, _ := store.Get(key)
	return added, rec
}

// TestIssueStageCoverAgreement_OpenPRStagesCovered: an issue with an open
// covering PR lands at 040 and the record names the PR; closing that PR
// unmerged returns it to 010; an issue with no covering PR never leaves 010.
func TestIssueStageCoverAgreement_OpenPRStagesCovered(t *testing.T) {
	issue := Issue{Repo: "acme/widgets", Number: coverAgreeIssue, Title: "[operations] release pipeline has no alarm", Author: "hive[bot]", AuthorTrusted: true}

	t.Run("open covering PR lands at covered-by-pr", func(t *testing.T) {
		added, rec := coverAgreeSweep(t, nil, issue, coverAgreeClaim(false))
		if !slices.Contains(added, stagelabels.CoveredByPR.Label()) {
			t.Fatalf("labels added = %v, want %s", added, stagelabels.CoveredByPR.Label())
		}
		if rec.Stage != stagelabels.CoveredByPR || rec.CoveringPR != stagelabels.Key("acme/widgets", coverAgreePR) {
			t.Fatalf("record = %+v, want 040 naming acme/widgets#%d", rec, coverAgreePR)
		}
	})

	t.Run("PR closed unmerged returns the issue to actionable", func(t *testing.T) {
		// The claim ledger dropped the claim when the PR closed: the sweep
		// derives the same 010 the scanner lane now admits.
		added, rec := coverAgreeSweep(t, []string{stagelabels.CoveredByPR.Label()}, issue)
		if !slices.Contains(added, stagelabels.Actionable.Label()) {
			t.Fatalf("labels added = %v, want %s", added, stagelabels.Actionable.Label())
		}
		if rec.Stage != stagelabels.Actionable {
			t.Fatalf("record = %+v, want 010", rec)
		}
	})

	t.Run("no covering PR is unchanged", func(t *testing.T) {
		added, rec := coverAgreeSweep(t, nil, issue)
		if !slices.Contains(added, stagelabels.Actionable.Label()) {
			t.Fatalf("labels added = %v, want %s", added, stagelabels.Actionable.Label())
		}
		if rec.Stage != stagelabels.Actionable {
			t.Fatalf("record = %+v, want 010", rec)
		}
	})

	t.Run("a non-closing reference claim is 040 partial", func(t *testing.T) {
		added, rec := coverAgreeSweep(t, nil, issue, coverAgreeClaim(true))
		if !slices.Contains(added, stagelabels.CoveredByPR.Label()) {
			t.Fatalf("labels added = %v, want %s", added, stagelabels.CoveredByPR.Label())
		}
		if rec.Stage != stagelabels.CoveredByPR || !stageengine.ReasonIsPartialCover(rec.Reason) {
			t.Fatalf("record = %+v, want 040 with the partial-cover reason", rec)
		}
	})
}

// TestIssueStageCoverAgreement_ReleasedClaimStaysActionable pins the two
// deliberate exceptions: an issue the guard released from a red+stale claim,
// and an issue whose claim a reopen voided, are staged from their bucket (010)
// even though a claim context names the PR.
func TestIssueStageCoverAgreement_ReleasedClaimStaysActionable(t *testing.T) {
	for name, decision := range map[string]string{
		"red+stale release": ClaimDecisionReleasedRedStalePR,
		"reopened issue":    ClaimDecisionReopenedAfterMerge,
	} {
		t.Run(name, func(t *testing.T) {
			issue := Issue{
				Repo: "acme/widgets", Number: coverAgreeIssue, Title: "released", Author: "hive[bot]", AuthorTrusted: true,
				ClaimContext: &IssueClaimContext{PRNumber: coverAgreePR, PRRepo: "widgets", Decision: decision},
			}
			added, rec := coverAgreeSweep(t, nil, issue)
			if !slices.Contains(added, stagelabels.Actionable.Label()) {
				t.Fatalf("labels added = %v, want %s", added, stagelabels.Actionable.Label())
			}
			if rec.Stage != stagelabels.Actionable {
				t.Fatalf("record = %+v, want 010", rec)
			}
		})
	}
}

// TestIssueStageCoverAgreement_NeverMergeDraftStaysActionable pins
// hivecommons/hive#25907 (the quorum#197 shape): an issue whose referencing
// PR is a draft that never merges — or carries a never-merge marker — stays
// at 010 and keeps no memory of the PR as its cover, so the row is work the
// board can hand out. An open non-draft PR still covers it at 040 (pinned
// above), and the cover returns the moment the PR is marked ready and the
// marker comes off: the next scan re-records the claim without NeverMerges.
func TestIssueStageCoverAgreement_NeverMergeDraftStaysActionable(t *testing.T) {
	issue := Issue{Repo: "acme/widgets", Number: coverAgreeIssue, Title: "spike C placement cost comparison", Author: "hive[bot]", AuthorTrusted: true}

	t.Run("never-merge draft reference PR leaves the issue actionable", func(t *testing.T) {
		claim := coverAgreeClaim(true)
		claim.NeverMerges = true
		added, rec := coverAgreeSweep(t, nil, issue, claim)
		if !slices.Contains(added, stagelabels.Actionable.Label()) {
			t.Fatalf("labels added = %v, want %s", added, stagelabels.Actionable.Label())
		}
		if rec.Stage != stagelabels.Actionable {
			t.Fatalf("record = %+v, want 010 under a never-merge PR", rec)
		}
		if rec.CoveringPR != "" {
			t.Fatalf("record remembers covering PR %q; a never-merge PR is not a cover", rec.CoveringPR)
		}
	})

	t.Run("never-merge draft closing PR leaves the issue actionable", func(t *testing.T) {
		claim := coverAgreeClaim(false)
		claim.NeverMerges = true
		added, rec := coverAgreeSweep(t, nil, issue, claim)
		if !slices.Contains(added, stagelabels.Actionable.Label()) {
			t.Fatalf("labels added = %v, want %s", added, stagelabels.Actionable.Label())
		}
		if rec.Stage != stagelabels.Actionable {
			t.Fatalf("record = %+v, want 010 under a never-merge PR", rec)
		}
	})

	t.Run("a stale 040 label under a never-merge PR is replaced", func(t *testing.T) {
		claim := coverAgreeClaim(true)
		claim.NeverMerges = true
		added, rec := coverAgreeSweep(t, []string{stagelabels.CoveredByPR.Label()}, issue, claim)
		if !slices.Contains(added, stagelabels.Actionable.Label()) {
			t.Fatalf("labels added = %v, want %s to replace the stale 040", added, stagelabels.Actionable.Label())
		}
		if rec.Stage != stagelabels.Actionable {
			t.Fatalf("record = %+v, want 010 under a never-merge PR", rec)
		}
	})
}
