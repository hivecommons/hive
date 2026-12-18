package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#24899 and #24915: the Adopt / Adopt now offerings asked
// the operator to take over work that is not take-over-able. The offering
// gate (stageTrackerAdoptOfferHeld) pins the operator's rule: the hive's own
// PR is never adoptable (the engine refuses to re-home its own branch,
// refuseSelfAuthoredSupersede), and while a pushed head's CI or re-review
// still runs the item is not ready: its own lane holds it until the run
// settles red or the review fails, and neither the hive, another clanker,
// nor a person may take it mid-run.

func adoptOfferGateNow() time.Time {
	return time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
}

func adoptOfferGatePresence() func(string) (automerge.ContributorPresence, bool) {
	// No relay profile for the login: the lane reads as dead, the state that
	// offered adopt before the gate.
	return func(string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{}, false
	}
}

// A hive-authored PR parked at 070 with its CI still running offers nothing:
// no row Adopt, no adoptable flag, and the gate says the hive already owns
// it. The row keeps rendering its owner and CI through the actor path.
func TestStageTrackerAdoptOfferHeldOnHiveAuthoredPR(t *testing.T) {
	now := adoptOfferGateNow()
	since := now.Add(-2 * time.Hour)
	it := StageTrackerItem{
		Kind: "pr", Repo: "hivecommons/hive", Number: 24899, Author: "hivecommons-hive[bot]",
		AuthorKind: authorKindHive, Head: "cafe1234",
		Stage: stagelabels.Fixing.Number(), StageSince: &since,
		Push: &StageTrackerPush{State: pushStatePushed, Sha: "cafe1234"},
	}
	clock := stageTrackerAdoptionClock{Enabled: true}
	if got := stageTrackerAdoptRowOffer(it, stagelabels.Record{}, false, adoptOfferGatePresence(), clock, config.AdoptionMaintainerPolicyAdopt, now); got != nil {
		t.Fatalf("the hive's own PR must not offer adopt, got %+v", got)
	}
	if stageTrackerAdoptable(it, stagelabels.Record{}, false, clock, config.AdoptionMaintainerPolicyAdopt) {
		t.Fatal("the hive's own PR must not be adoptable")
	}
	if got := stageTrackerAdoptOfferHeld(it); got != stageTrackerAdoptHeldSelf {
		t.Fatalf("hold reason = %q, want %q", got, stageTrackerAdoptHeldSelf)
	}
	// The same PR without a push in flight stays held: the hive's own PR is
	// never adoptable, settled CI or not.
	settled := it
	settled.Push = nil
	if got := stageTrackerAdoptRowOffer(settled, stagelabels.Record{}, false, adoptOfferGatePresence(), clock, config.AdoptionMaintainerPolicyAdopt, now); got != nil {
		t.Fatalf("the hive's own PR with settled CI must not offer adopt either, got %+v", got)
	}
}

// #24915's shape: a person's PR returned to its lane, the lane pushed, CI
// still running on the pushed head, no linked issue. Adopt now is held with
// the CI reason, and once the run settles the explicit operator action
// returns.
func TestStageTrackerAdoptNowHeldWhileCIOnPushedHead(t *testing.T) {
	now := adoptOfferGateNow()
	it := StageTrackerItem{
		Kind: "pr", Repo: "hivecommons/hive", Number: 24915, Author: "clubanderson",
		AuthorKind: authorKindHuman, Head: "6940036", Stage: trackerNumberReturned,
		Push: &StageTrackerPush{State: pushStatePushed, Login: "clubanderson", Sha: "6940036"},
	}
	clock := stageTrackerAdoptionClock{Enabled: true}
	tk := stageTrackerTakeover(it, stagelabels.Record{}, false, nil, nil, clock, now)
	if tk == nil {
		t.Fatal("a returned PR carries a takeover block even while CI runs")
	}
	if tk.AdoptNow || tk.AdoptNowReason != stageTrackerAdoptHeldCI {
		t.Fatalf("Adopt now must be held while CI runs on the pushed head: %+v", tk)
	}
	opts := takeoverDecisionOptions(tk, false)
	if len(opts) != 2 || opts[0].Action != decisionActionAdoptNow || opts[0].Enabled || opts[0].ReasonIfDisabled != stageTrackerAdoptHeldCI {
		t.Fatalf("popover options = %+v", opts)
	}
	// The unclaimed-queue release is held by the same gate, with the same
	// reason (hivecommons/hive#25040).
	if opts[1].Action != decisionActionReleaseQueue || opts[1].Enabled || opts[1].ReasonIfDisabled != stageTrackerAdoptHeldCI {
		t.Fatalf("release option = %+v", opts[1])
	}
	// The row's own Adopt affordance stays off too.
	if got := stageTrackerAdoptRowOffer(it, stagelabels.Record{}, false, adoptOfferGatePresence(), clock, config.AdoptionMaintainerPolicyAdopt, now); got != nil {
		t.Fatalf("a pushed row must not offer adopt, got %+v", got)
	}
	// Once the run settles the explicit operator action returns.
	settled := it
	settled.Push = nil
	tk = stageTrackerTakeover(settled, stagelabels.Record{}, false, nil, nil, clock, now)
	if tk == nil || !tk.AdoptNow || tk.AdoptNowReason != "" {
		t.Fatalf("settled CI must offer Adopt now again: %+v", tk)
	}
}

// A clanker's PR at 072 with CI running holds both takeover offerings: no
// Adopt now and no Reroute to another clanker mid-run. The re-review shape
// (#24917: a pushed head queued for the hive reviewer's re-review) and the
// same-head checks-running shape (#24915: ciChecking with no push pill)
// hold the same way.
func TestStageTrackerRerouteHeldWhileCIOnPushedHead(t *testing.T) {
	now := adoptOfferGateNow()
	base := StageTrackerItem{
		Kind: "pr", Repo: "hivecommons/hive", Number: 24916, Author: "thatguywob",
		AuthorKind: authorKindClanker, Head: "beef5678", Stage: trackerNumberReturned,
	}
	candidates := func(string) []RerouteCandidate {
		return []RerouteCandidate{{Login: "bee2", Capable: true}}
	}
	clock := stageTrackerAdoptionClock{Enabled: true}
	for name, it := range map[string]StageTrackerItem{
		"same-head checks running again": func() StageTrackerItem {
			i := base
			i.Push = &StageTrackerPush{State: pushStateChecking, Login: "thatguywob", Sha: "beef5678"}
			return i
		}(),
		"pushed head queued for re-review": func() StageTrackerItem {
			i := base
			i.Push = &StageTrackerPush{State: pushStatePushed, Login: "thatguywob", Sha: "beef5678", Next: pushNextReReview}
			return i
		}(),
		"checks running with no push pill": func() StageTrackerItem {
			i := base
			i.ciChecking = true
			return i
		}(),
		"shard failed while others still report": func() StageTrackerItem {
			i := base
			i.ciUnsettled = true
			return i
		}(),
	} {
		tk := stageTrackerTakeover(it, stagelabels.Record{}, false, nil, candidates, clock, now)
		if tk == nil {
			t.Fatalf("%s: takeover block missing", name)
		}
		if tk.AdoptNow || tk.AdoptNowReason != stageTrackerAdoptHeldCI {
			t.Fatalf("%s: Adopt now must be held while CI runs: %+v", name, tk)
		}
		if tk.Reroute || tk.RerouteReason != stageTrackerAdoptHeldCI {
			t.Fatalf("%s: Reroute must be held while CI runs: %+v", name, tk)
		}
		if tk.Release || tk.ReleaseReason != stageTrackerAdoptHeldCI {
			t.Fatalf("%s: the unclaimed-queue release must be held while CI runs: %+v", name, tk)
		}
		if got := stageTrackerAdoptRowOffer(it, stagelabels.Record{}, false, adoptOfferGatePresence(), clock, config.AdoptionMaintainerPolicyAdopt, now); got != nil {
			t.Fatalf("%s: a row with CI running must not offer adopt, got %+v", name, got)
		}
	}
}

// The gate must not over-block: a dead contributor lane with no push in
// flight still offers the row's Adopt (the #24311 invariant).
func TestStageTrackerAdoptOfferGateSparesDeadLane(t *testing.T) {
	now := adoptOfferGateNow()
	since := now.Add(-3 * time.Hour)
	it := StageTrackerItem{
		Kind: "pr", Repo: "hivecommons/hive", Number: 24311, Author: "thatguywob",
		AuthorKind: authorKindClanker, Head: "49f7c93",
		Stage: stagelabels.Fixing.Number(), StageSince: &since,
	}
	if got := stageTrackerAdoptOfferHeld(it); got != "" {
		t.Fatalf("a dead lane with no push in flight must not be held, got %q", got)
	}
	got := stageTrackerAdoptRowOffer(it, stagelabels.Record{}, false, adoptOfferGatePresence(), stageTrackerAdoptionClock{Enabled: true}, config.AdoptionMaintainerPolicyAdopt, now)
	if got == nil || !got.Due || got.Action != decisionActionAdopt {
		t.Fatalf("a dead lane must still offer adopt, got %+v", got)
	}
	// The unclaimed-queue release rides the same offer: wherever Adopt is
	// offered, so is it (hivecommons/hive#25040).
	if got.ReleaseAction != decisionActionReleaseQueue {
		t.Fatalf("a dead lane must offer the release next to adopt, got %+v", got)
	}
	// A rework merely requested, with no evidence anybody picked it up, is
	// the one rework state that stays adoptable once the run settles.
	requested := it
	requested.Rework = &StageTrackerRework{State: reworkStateRequested}
	if held := stageTrackerAdoptOfferHeld(requested); held != "" {
		t.Fatalf("a merely requested rework must not be held, got %q", held)
	}
}

// The operator's follow-up reports (hivecommons/hive#24942, #24922, #24959,
// #24931): four of the hive's own PRs still offered Adopt now. The gate
// answer, pinned per shape: a posting identity of this hive (ai_author or
// the App bot, whatever the author/<kind> label says) is never adoptable; a
// run that has not settled, failing shard included, is still in CI; a
// rework queued for the author's lane is in progress; and a PR whose
// closing issue was closed as not planned is cleanup, not a takeover.
func TestStageTrackerAdoptOfferHeldOnOwnIdentitiesAndLiveLanes(t *testing.T) {
	now := adoptOfferGateNow()
	clock := stageTrackerAdoptionClock{Enabled: true}
	base := StageTrackerItem{
		Kind: "pr", Repo: "hivecommons/hive", Number: 24942, Author: "clubanderson",
		AuthorKind: authorKindClanker, Head: "3ee0b05", Stage: trackerNumberReturned,
	}
	// #24942 and friends: authored by one of the hive's posting identities,
	// CI state irrelevant — the hive already owns the work.
	own := base
	own.hiveAuthored = true
	if got := stageTrackerAdoptOfferHeld(own); got != stageTrackerAdoptHeldSelf {
		t.Fatalf("a posting identity's PR must be held as the hive's own, got %q", got)
	}
	if stageTrackerAdoptable(own, stagelabels.Record{}, false, clock, config.AdoptionMaintainerPolicyAdopt) {
		t.Fatal("a posting identity's PR must not be adoptable")
	}
	if tk := stageTrackerTakeover(own, stagelabels.Record{}, false, nil, nil, clock, now); tk == nil || tk.AdoptNow || tk.AdoptNowReason != stageTrackerAdoptHeldSelf {
		t.Fatalf("a posting identity's PR must not offer Adopt now: %+v", tk)
	}
	if tk := stageTrackerTakeover(own, stagelabels.Record{}, false, nil, nil, clock, now); tk.Release || tk.ReleaseReason != stageTrackerAdoptHeldSelf {
		t.Fatalf("a posting identity's PR must not offer the release either: %+v", tk)
	}
	// #24922: a shard already failed while others still report. The run has
	// not settled, so the item is not ready.
	failing := base
	failing.ciUnsettled = true
	if got := stageTrackerAdoptOfferHeld(failing); got != stageTrackerAdoptHeldCI {
		t.Fatalf("an unsettled run with a failing shard must be held as in CI, got %q", got)
	}
	// #24959: the rework is queued for the author's lane and CI has not
	// started. The lane holds the work; nothing may take it over.
	queued := base
	queued.Rework = &StageTrackerRework{State: reworkStateRequested, Evidence: reworkEvidenceQueued}
	if got := stageTrackerAdoptOfferHeld(queued); got != stageTrackerAdoptHeldLane {
		t.Fatalf("a queued rework must be held as its lane's, got %q", got)
	}
	if tk := stageTrackerTakeover(queued, stagelabels.Record{}, false, nil, nil, clock, now); tk == nil || tk.AdoptNow || tk.AdoptNowReason != stageTrackerAdoptHeldLane {
		t.Fatalf("a queued rework must not offer Adopt now: %+v", tk)
	}
	// A rework its relay claimed holds the same way.
	claimed := base
	claimed.Rework = &StageTrackerRework{State: reworkStateInProgress, Evidence: reworkEvidenceClaim}
	if got := stageTrackerAdoptOfferHeld(claimed); got != stageTrackerAdoptHeldLane {
		t.Fatalf("a claimed rework must be held as its lane's, got %q", got)
	}
	// #24931: the closing issue is closed as not planned. The row points at
	// closing the PR, not at adopting it.
	moot := base
	moot.linkedIssueNotPlanned = true
	if got := stageTrackerAdoptOfferHeld(moot); got != stageTrackerAdoptHeldMoot {
		t.Fatalf("a PR whose issue closed as not planned must be held as moot, got %q", got)
	}
	if stageTrackerAdoptable(moot, stagelabels.Record{}, false, clock, config.AdoptionMaintainerPolicyAdopt) {
		t.Fatal("a moot PR must not be adoptable")
	}
}

// The moot marker reads the closing links only: an open issue, one closed
// as completed, or a soft reference to a closed-not-planned issue does not
// make the PR moot.
func TestStageTrackerPRLinkedIssueNotPlanned(t *testing.T) {
	if !stageTrackerPRLinkedIssueNotPlanned(github.PullRequest{LinkedIssues: []github.PRLinkedIssue{
		{Number: 18068, State: "closed", StateReason: "not_planned"},
	}}) {
		t.Fatal("a closing issue closed as not planned must mark the PR moot")
	}
	if stageTrackerPRLinkedIssueNotPlanned(github.PullRequest{LinkedIssues: []github.PRLinkedIssue{
		{Number: 1, State: "open"},
	}}) {
		t.Fatal("an open closing issue must not mark the PR moot")
	}
	if stageTrackerPRLinkedIssueNotPlanned(github.PullRequest{LinkedIssues: []github.PRLinkedIssue{
		{Number: 1, State: "closed", StateReason: "completed"},
	}}) {
		t.Fatal("an issue closed as completed is not the not-planned shape")
	}
	if stageTrackerPRLinkedIssueNotPlanned(github.PullRequest{LinkedIssues: []github.PRLinkedIssue{
		{Number: 1, State: "closed"},
	}}) {
		t.Fatal("a closed issue with no state reason is not the not-planned shape")
	}
	if stageTrackerPRLinkedIssueNotPlanned(github.PullRequest{ReferencedIssues: []github.PRLinkedIssue{
		{Number: 2, State: "closed", StateReason: "not_planned", Via: github.PRLinkViaRefs},
	}}) {
		t.Fatal("a soft reference must not mark the PR moot")
	}
}

// The adopt dialogs name the hive as the taker-over, never the operator:
// adoption is the hive's, only the decision is recorded as the operator's.
func TestStageTrackerAdoptDialogsDoNotNameTheOperator(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		"The hive takes the PR over, not you; only the decision is recorded as yours on the PR.",
		"'Have the hive adopt ' + refs + '? The author\\'s commits",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lacks %q", want)
		}
	}
	for _, banned := range []string{
		"Have the hive adopt ' + refs + ' as '",
		"Have the hive adopt ' + refs + ' now as '",
	} {
		if strings.Contains(html, banned) {
			t.Errorf("adopt dialog still interpolates the operator's login: %q", banned)
		}
	}
	runStageTrackerRowActionsScript(t, stageTrackerRowActionsPreamble(t, html)+`
const c = stageTrackerAdoptNowConfirm('hivecommons/hive#24915', false, '');
assert.strictEqual(c.title, 'Adopt now');
assert.ok(c.message.indexOf('Have the hive adopt hivecommons/hive#24915 now, without waiting') === 0, 'leads with the hive adopting: ' + c.message);
assert.ok(c.message.indexOf('The hive takes the PR over, not you') > 0, 'says who takes over: ' + c.message);
assert.ok(!/@[a-z0-9-]+/i.test(c.message), 'no login interpolated: ' + c.message);
`)
}
