package dashboard

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#27810, with #27734 as the fixture: an issue a merged pull
// request refers to without a closing keyword (the merge landed on a branch
// GitHub's closing keywords do not reach, and close-on-merge skipped the pull
// request as an untrusted author's) carries hive/likely-done with its task
// box unticked. A merged pull request to verify is not an ask: the verify-once
// kick checks the box against the merged diff, then closes the issue or puts
// it back to work, and the row asks nobody while that verification is still
// to come.

// likelyDoneFixture is #27734's shape on the stageTrackerFixture repo: an
// actionable issue marked likely done whose covering pull request #27746
// merged three hours ago, with a claims ledger attached when ledger is not nil.
func likelyDoneFixture(t *testing.T, now time.Time, ledger *claims.Ledger) (*Server, *stagelabels.Store) {
	t.Helper()
	s, store := stageTrackerFixture(t, now)
	if ledger != nil {
		deps := testDeps(t)
		s.RegisterAPI(deps)
		deps.IssueClaims = ledger
	}
	created := now.Add(-30 * time.Hour)
	return likelyDoneMergedAt(s, now.Add(-3*time.Hour), created), store
}

// likelyDoneMergedAt puts that issue on s, its pull request merged at merged.
func likelyDoneMergedAt(s *Server, merged, created time.Time) *Server {
	s.statusMu.Lock()
	s.status.Repos[0].ActionableIssues = append(s.status.Repos[0].ActionableIssues,
		github.Issue{Number: 27734, Title: "Sidebar agents tree", Author: "pat", AuthorIsHuman: true,
			Labels: []string{"hive/likely-done", "kind/bug"}, CreatedAt: created, UpdatedAt: merged,
			ClaimContext: &github.IssueClaimContext{PRNumber: 27746, PRRepo: "acme/console", MergedPR: true, MergedAt: merged}})
	s.statusMu.Unlock()
	return s
}

func likelyDoneLedger(t *testing.T) *claims.Ledger {
	t.Helper()
	l, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// While the hive can verify — no agent claim on the issue postdates the
// covering merge — the row does not ask: no decision, no pill, and the
// caption says the hive is verifying.
func TestLikelyDoneRowDoesNotAskWhileHiveCanVerify(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	s, store := likelyDoneFixture(t, now, likelyDoneLedger(t))

	resp := s.buildStageTracker(s.status, store, now)

	it := trackerItem(t, resp, "issue", 27734)
	if it.Caption != stageTrackerLikelyDoneVerifyingCaption || it.Actor != StageTrackerMoverHive || it.likelyDone {
		t.Fatalf("pending likely-done row: caption %q actor %q likelyDone %v, want the verifying caption, the hive's actor and no marker", it.Caption, it.Actor, it.likelyDone)
	}
	if it.DecisionNeeded != nil {
		t.Fatalf("pending likely-done row carries a decision (%+v); a merged pull request to verify is not an ask", it.DecisionNeeded)
	}
	if sim := it.Simple; sim != nil && (sim.NeedsDecision || sim.Fact != simpleFactLikelyDone || !strings.Contains(sim.Why, "The hive is checking it")) {
		t.Fatalf("pending likely-done row asks: needs_decision=%v why=%q", sim.NeedsDecision, sim.Why)
	}
}

// Once the one verification was made — an agent claim postdates the covering
// merge and no verdict landed — the row asks, and its ask names its question,
// its options and a recommendation: Close leads, "Let hive decide" is first
// among the options, and the why-line is the ask's own sentence, never the
// generic "The hive needs your decision."
func TestLikelyDoneRowAsksOnceTheVerificationWasSpent(t *testing.T) {
	now := time.Now().UTC() // the ledger stamps the claim with the real clock
	ledger := likelyDoneLedger(t)
	if res, err := ledger.Claim(claims.Request{Repo: "acme/console", Issue: 27734, Holder: "scanner", Kind: claims.KindAgent}); err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("agent claim = %+v, %v; want it recorded as the spent verification", res, err)
	}
	s, store := likelyDoneFixture(t, now, ledger)

	resp := s.buildStageTracker(s.status, store, now)

	it := trackerItem(t, resp, "issue", 27734)
	if it.Caption != stageTrackerLikelyDoneCaption || it.Actor != StageTrackerMoverMaintainer || !it.likelyDone {
		t.Fatalf("spent likely-done row: caption %q actor %q likelyDone %v, want the confirmation caption and the maintainer's move", it.Caption, it.Actor, it.likelyDone)
	}
	d := it.DecisionNeeded
	if d == nil {
		t.Fatal("spent likely-done row carries no decision; want the confirmation ask")
	}
	if !slices.ContainsFunc(d.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionDelegate && o.Enabled }) {
		t.Fatalf("spent likely-done ask offers no Let hive decide: %+v", d.Options)
	}
	if !slices.ContainsFunc(d.Options, func(o StageTrackerDecisionOption) bool {
		return o.Action == decisionActionCloseIssue && o.Enabled
	}) {
		t.Fatalf("spent likely-done ask offers no Close as completed: %+v", d.Options)
	}
	sim := it.Simple
	if sim == nil || !sim.NeedsDecision {
		t.Fatalf("spent likely-done row does not ask: %+v", sim)
	}
	if sim.Why != simpleWhyLikelyDone {
		t.Fatalf("spent likely-done why = %q, want the ask's own sentence %q (never the generic line)", sim.Why, simpleWhyLikelyDone)
	}
	if strings.Contains(sim.Why, "needs your decision") || sim.WhyFull == "" {
		t.Fatalf("spent likely-done why fell back to a generic line: why=%q why_full=%q", sim.Why, sim.WhyFull)
	}
}

// The verified result closes or re-offers the issue: a verify-close row asks
// with Close leading and its own why-line, and hive/verified-open (the
// verifier found work left) cancels likely-done so the issue goes back to
// work instead of asking to close.
func TestLikelyDoneVerifiedResultClosesOrReoffers(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	verified := StageTrackerItem{Kind: "issue", Stage: 0, Labels: []string{string(github.VerifyCloseLabel)}}
	d := stageTrackerDecisionNeededAt(verified, nil, "", now)
	if d == nil || len(d.Options) == 0 || !d.Options[0].Lead || d.Options[0].Action != decisionActionCloseIssue {
		t.Fatalf("verify-close row decision = %+v, want the leading Close as completed", d)
	}
	row := StageTrackerItem{Kind: "issue", Stage: 0, DecisionNeeded: d, Labels: []string{string(github.VerifyCloseLabel)}}
	if got := simpleWhySentence(row, StageTrackerSimple{NeedsDecision: true}); got != simpleWhyVerifiedDone {
		t.Fatalf("verify-close why = %q, want %q", got, simpleWhyVerifiedDone)
	}
	reoffered := StageTrackerItem{Kind: "issue", Stage: 0, Labels: []string{"hive/likely-done", "hive/verified-open"}}
	if stageTrackerLikelyDoneIssue(reoffered) {
		t.Fatal("hive/verified-open did not cancel hive/likely-done; the verifier's partial verdict must re-offer the issue, not ask to close it")
	}
	if step := stageTrackerNextStepStuck(reoffered, now, 0); step != nil && step.Kind == nextStepLikelyDone {
		t.Fatalf("verified-open row still asks the likely-done question: %+v", step)
	}
}

// stageTrackerVerifyPending is the verify-once gate's own test on the row:
// pending while no agent claim postdates the covering merge, spent once one
// does, and never pending without a ledger or a merged-PR context (no
// verification is coming then, so the row keeps its ask).
func TestStageTrackerVerifyPendingReadsTheClaimsLedger(t *testing.T) {
	now := time.Now()
	merged := now.Add(-3 * time.Hour)
	ledger := likelyDoneLedger(t)
	deps := testDeps(t)
	s := NewServer(0, nil)
	s.RegisterAPI(deps)
	deps.IssueClaims = ledger
	ask := func(s *Server, at time.Time) bool {
		pending, unchecked := s.stageTrackerVerifyPending("acme/console", 27734, at, now)
		if unchecked != "" {
			t.Fatalf("inside the limit: unchecked = %q", unchecked)
		}
		return pending
	}
	if !ask(s, merged) {
		t.Fatal("no claim on the ledger: the verification is still to come")
	}
	if res, err := ledger.Claim(claims.Request{Repo: "acme/console", Issue: 27734, Holder: "scanner", Kind: claims.KindAgent}); err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("agent claim = %+v, %v", res, err)
	}
	if ask(s, merged) {
		t.Fatal("an agent claim postdates the covering merge: the one verification was spent")
	}
	if ask(s, time.Time{}) {
		t.Fatal("no merged-PR context: nothing is waiting on a verifier")
	}
	if ask(NewServer(0, nil), merged) {
		t.Fatal("no claims ledger: no verification is coming, so the row keeps its ask")
	}
}

// "The hive is verifying it" ends (review of hivecommons/hive#27826): just
// inside the limit the row still waits, just past it the row says that no
// agent checked the issue and asks with its options.
func TestLikelyDoneVerifyingHasAnEnd(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	build := func(merged time.Time) StageTrackerItem {
		s, store := stageTrackerFixture(t, now)
		deps := testDeps(t)
		s.RegisterAPI(deps)
		deps.IssueClaims = likelyDoneLedger(t)
		likelyDoneMergedAt(s, merged, now.Add(-72*time.Hour))
		return trackerItem(t, s.buildStageTracker(s.status, store, now), "issue", 27734)
	}
	inside := build(now.Add(-stageTrackerVerifyLimit + time.Minute))
	if inside.Caption != stageTrackerLikelyDoneVerifyingCaption || inside.Simple.NeedsDecision || inside.DecisionNeeded != nil {
		t.Fatalf("just inside the limit: caption %q simple %+v", inside.Caption, inside.Simple)
	}
	past := build(now.Add(-stageTrackerVerifyLimit - time.Minute))
	const said = "No agent has checked this since the pull request merged"
	if strings.Contains(past.Caption, "is verifying") || !strings.Contains(past.Caption, said) {
		t.Fatalf("just past the limit: caption %q, want what happened", past.Caption)
	}
	if !past.Simple.NeedsDecision || !strings.HasPrefix(past.Simple.Why, said) || past.Simple.NoDelegate {
		t.Fatalf("just past the limit: %+v, want an ask that says nobody checked, with Let hive decide", *past.Simple)
	}
	if past.DecisionNeeded == nil || !slices.ContainsFunc(past.DecisionNeeded.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionCloseIssue && o.Enabled }) {
		t.Fatalf("just past the limit: decision %+v, want its options", past.DecisionNeeded)
	}
}

// The ownership pass reads a likely-done issue no lane can take as verified
// done. While the hive's own verification is still to come that is no ask.
func TestLikelyDoneOwnershipReadingWaitsForTheVerification(t *testing.T) {
	it := StageTrackerItem{Kind: "issue", Labels: []string{"hive/likely-done"}, Ownership: &Ownership{YourTurn: true, ReasonCode: OwnershipReasonVerifiedDone}}
	if d := stageTrackerDecisionNeededAt(it, nil, "", time.Now()); d == nil {
		t.Fatal("without a pending verification the ownership reading asks")
	}
	it.verifyPending = true
	if d := stageTrackerDecisionNeededAt(it, nil, "", time.Now()); d != nil {
		t.Fatalf("decision = %+v, want none while the hive verifies", d)
	}
}
