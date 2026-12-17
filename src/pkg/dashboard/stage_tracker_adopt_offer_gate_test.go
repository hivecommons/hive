package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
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
	if len(opts) != 1 || opts[0].Action != decisionActionAdoptNow || opts[0].Enabled || opts[0].ReasonIfDisabled != stageTrackerAdoptHeldCI {
		t.Fatalf("popover options = %+v", opts)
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
