// Package stallfallback is the terminating fallback for stage reasons that
// otherwise ping-pong forever.
//
// A stage pass can move an item 085-needs-decision -> 072-returned-to-
// contributor -> 085 on the same reason class with nobody acting on either
// end. Every move looks like progress in the tracker, so the item cycles
// until a person notices: hivecommons/crux#210 did exactly that five times
// over 29 hours on `author-permission-missing`. This package turns a
// reason's repeated cycles into a bounded, named outcome:
//
//   - the table below maps a reason class to the fallback action and the
//     cycle budget, and every entry names WHO acts and WHAT happens when the
//     budget is spent;
//   - Cycles counts a transition into a stage the item has already visited
//     with the same reason class (the tracker exposes it as `stall_cycles`);
//   - Next answers the one action that ends the loop once the budget is
//     spent, and never answers the same auto action twice for a head: a
//     second recurrence escalates to needs-human, and a third answers
//     nothing, so an item cannot bounce back to the same stage with the same
//     reason again;
//   - an unknown reason defaults to needs-human, so nothing loops silently.
//
// The action vocabulary is the tracker's own decision vocabulary (adopt,
// reroute, needs-human); pkg/dashboard executes it through the same decision
// machinery a person's row action uses and records the cycle count in the
// audit trail.
package stallfallback

import (
	"strings"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Action is the fallback performed when a reason's cycle budget is spent.
type Action string

// The actions, matching the Activity monitor's decision ids.
const (
	// Adopt hands a contributor PR to the hive: the adoption engine opens
	// its own PR carrying the contributor's commits and sign-off unchanged,
	// and the contributor PR closes when that copy merges.
	Adopt Action = "adopt"
	// Reroute hands the follow-up work to another online clanker, whose hive
	// fixes the PR or opens a replacement carrying the author's commits.
	Reroute Action = "reroute"
	// NeedsHuman escalates to the operator: the item keeps its park (or is
	// parked at 085-needs-decision) with the stall explained, and no stage
	// pass moves it again on the same reason without a person. It shares
	// stagelabels.StallActionNeedsHuman with the record's ledger, so the
	// terminal action cannot drift between the two.
	NeedsHuman Action = Action(stagelabels.StallActionNeedsHuman)
)

// Actors name who performs an action.
const (
	// ActorHive means the hive performs the fallback on its own.
	ActorHive = "hive"
	// ActorOperator means a person performs it; the fallback only asks.
	ActorOperator = "operator"
)

// Reason classes the table names. The constants come from the producers so
// a rename there cannot leave this table matching nothing.
const (
	// ReasonAuthorPermissionMissing: the trusted-author lane refused the PR
	// because its author has no push permission on the repository
	// (automerge_sweep_trusted.go). A silent author here never gains the
	// permission, so waiting another cycle is waiting on nothing.
	ReasonAuthorPermissionMissing = "author-permission-missing"
	// ReasonContributorNoDCO: the contributor lane returned the PR for a
	// missing DCO sign-off (prstage.ContributorLaneReasonNoDCO). The author
	// may fix it; if they do not, the hive can reroute or adopt.
	ReasonContributorNoDCO = prstage.ContributorLaneReasonNoDCO
	// ReasonContributorNoDCA is the older spelling the same lane reason was
	// recorded under (`contributor-lane:no_dca/...`); both must terminate,
	// so the table carries a row for each.
	ReasonContributorNoDCA = "contributor-lane:no_dca"
	// ReasonSentinelBlocked: the sentinel alert blocks the PR. A person must
	// judge the finding; the hive never adopts or reroutes through it.
	ReasonSentinelBlocked = prstage.ContributorLaneReasonSentinelBlocked
	// ReasonSentinelDecision: a sentinel alert needs a person's decision on
	// this head before any lane merges (auto_merge.decision_gate.sentinel).
	ReasonSentinelDecision = prstage.AutoMergeReasonSentinelDecision
	// ReasonReviewGateNoBundle: the review gate is enforcing a head with no
	// review bundle, and the review planner has no verdict on the way.
	ReasonReviewGateNoBundle = prstage.AutoMergeReasonReviewGatePrefix + prstage.ReviewGateOutcomeNoBundle
)

// Rule is one row of the fallback table.
type Rule struct {
	// Reason is the reason class the rule matches; a longer reason that
	// starts with it (`reason:detail`, `reason/sub`) matches too.
	Reason string
	// Action is the fallback performed when the budget is spent.
	Action Action
	// Budget is how many re-visits of an already visited stage with this
	// reason class are tolerated before the fallback runs.
	Budget int
	// Actor names who performs the action ("hive" or "operator"), so the
	// board and the audit line can say who is expected to act.
	Actor string
	// Outcome says in one clause what happens when the budget is spent.
	Outcome string
	// NeverAuto forbids the hive from performing Adopt or Reroute for this
	// reason: the only fallback the table will answer is NeedsHuman.
	NeverAuto bool
}

// table is the fallback table. Entries are tried in order; the first match
// wins, so a specific reason must precede a broader one.
var table = []Rule{
	{
		Reason:  ReasonAuthorPermissionMissing,
		Action:  Adopt,
		Budget:  1,
		Actor:   ActorHive,
		Outcome: "the hive adopts the head (a hive PR carries the author's commits and sign-off); the contributor PR closes when that copy merges",
	},
	{
		Reason:  ReasonContributorNoDCO,
		Action:  Reroute,
		Budget:  2,
		Actor:   ActorHive,
		Outcome: "the hive reroutes the fix to any online clanker; when none can take it, the item escalates to needs-human",
	},
	{
		Reason:  ReasonContributorNoDCA,
		Action:  Reroute,
		Budget:  2,
		Actor:   ActorHive,
		Outcome: "the hive reroutes the fix to any online clanker; when none can take it, the item escalates to needs-human",
	},
	{
		Reason:    ReasonSentinelBlocked,
		Action:    NeedsHuman,
		Budget:    1,
		Actor:     ActorOperator,
		Outcome:   "the operator decides the sentinel finding; the hive never adopts or reroutes through a sentinel block",
		NeverAuto: true,
	},
	{
		Reason:    ReasonSentinelDecision,
		Action:    NeedsHuman,
		Budget:    1,
		Actor:     ActorOperator,
		Outcome:   "the operator records the sentinel decision for this head; the hive never adopts or reroutes through it",
		NeverAuto: true,
	},
	{
		Reason:  ReasonReviewGateNoBundle,
		Action:  NeedsHuman,
		Budget:  3,
		Actor:   ActorOperator,
		Outcome: "the operator escalates the missing review bundle (dispatch a reviewer or decide the head); no stage pass returns the item to the same reason again",
	},
}

// defaultRule answers every reason the table does not name: a person, at
// the second recurrence. needs-human keeps an unknown reason visible
// instead of letting it cycle silently.
var defaultRule = Rule{
	Reason:    "",
	Action:    NeedsHuman,
	Budget:    2,
	Actor:     ActorOperator,
	Outcome:   "the operator is asked what to do; an unmapped reason never loops silently",
	NeverAuto: true,
}

// waitReasons are reason classes that end on their own: a workflow run on
// the head is queued or running, and the reason changes when it finishes.
// A stage that flaps while one is in flight is not a loop nobody acts on,
// so the fallback never fires on them (Danathar/dns-failover#305, where a
// 50-minute advisory job parked an approved, required-green PR for a person).
// The merge lane's own waits (a release in progress, no free base-refresh
// slot) end the same way.
var waitReasons = []string{
	prstage.CIAwarenessReasonInFlight,
	// The merge lane pauses while a release is cut (automerge_sweep.go,
	// releaseInProgressStatusContext); the reason ends when the release
	// finishes. hivecommons/hive#26348 was parked on it while approved.
	"release-in-progress",
	// Every base-refresh slot on the base branch is in use by other merge
	// trains (automerge_merge_train_front.go, basePreparationSlotsInUse);
	// the reason ends when a slot frees.
	"base-refresh:refresh-slots-in-use",
	// The PR waits out its pre-merge soak, which ends on a clock.
	// projectbluefin/utah-packages#1647 was parked on it while approved.
	prstage.ContributorLaneReasonSoaking,
	// The PR waits its turn behind another PR in the merge train; the reason
	// ends when the train moves.
	prstage.MergeTrainReasonPrefix + prstage.MergeTrainStateQueuedBehind,
	// The PR is red because of a shared-CI incident or a red base branch.
	// The hive holds it until the incident closes or the base recovers, and
	// the work is on the incident's issue, not on this PR.
	strings.TrimSuffix(prstage.StageReasonSharedCIIncident, ":"),
	strings.TrimSuffix(prstage.StageReasonBaseBranchRed, ":"),
}

// isWaitReason reports whether class is one of waitReasons, alone or with
// detail after a colon (`ci-in-flight:Agent tooling`) or a hash
// (`merge-train:queued-behind#12:2/3`).
func isWaitReason(class string) bool {
	class = strings.TrimSpace(class)
	for _, r := range waitReasons {
		if class == r || strings.HasPrefix(class, r+":") || strings.HasPrefix(class, r+"#") {
			return true
		}
	}
	return false
}

// Rules returns the fallback table, default row included, for docs and
// tests that pin every entry to an actor and an outcome.
func Rules() []Rule {
	out := make([]Rule, 0, len(table)+1)
	out = append(out, table...)
	return append(out, defaultRule)
}

// RuleFor returns the rule that governs reason. The match is on the reason
// class (parenthesised detail dropped) and by prefix, so
// `contributor-lane:no_dca/abc` matches the no_dca entry. An empty or
// unknown reason gets the needs-human default.
func RuleFor(reason string) Rule {
	class := strings.TrimSpace(stagelabels.ReasonClass(reason))
	if class == "" {
		return defaultRule
	}
	for _, rule := range table {
		if class == rule.Reason || strings.HasPrefix(class, rule.Reason+":") || strings.HasPrefix(class, rule.Reason+"/") {
			return rule
		}
	}
	return defaultRule
}

// Cycles counts how many times history re-entered a stage it had already
// visited with reason's class on head. The first entry of each stage is not
// a cycle; every later entry of a stage already seen with the same class is
// one. Hops recorded on another head are ignored: a new head restarts the
// count, because a new revision is new work, not the same loop.
//
// On an item with a head (a pull request) the count starts at the first hop
// recorded on that head. Hops with no head recorded that come before it
// (records written before Hop.Head existed) are of an unknown revision and
// are not counted; a hop with no head after it still is. An item with no
// head (an issue) counts its whole history.
func Cycles(history []stagelabels.Hop, reason, head string) int {
	class := strings.TrimSpace(stagelabels.ReasonClass(reason))
	if class == "" {
		return 0
	}
	head = strings.TrimSpace(head)
	start := 0
	if head != "" {
		for i := len(history) - 1; i >= 0; i-- {
			if h := strings.TrimSpace(history[i].Head); h != "" && h != head {
				start = i + 1
				break
			}
		}
		first := len(history)
		for i := start; i < len(history); i++ {
			if strings.TrimSpace(history[i].Head) == head {
				first = i
				break
			}
		}
		start = first
	}
	visited := map[stagelabels.Stage]bool{}
	cycles := 0
	for _, hop := range history[start:] {
		if strings.TrimSpace(stagelabels.ReasonClass(hop.Reason)) != class {
			continue
		}
		if visited[hop.Stage] {
			cycles++
			continue
		}
		visited[hop.Stage] = true
	}
	return cycles
}

// Stall is one item's position against its reason's budget.
type Stall struct {
	// Reason and Class name the current reason and its class.
	Reason string
	Class  string
	// Head is the revision the count is for ("" for issues).
	Head string
	// Cycles is the re-entry count (Cycles) and Budget the rule's tolerance.
	Cycles int
	Budget int
	// Action is the fallback the rule names; Actor and Outcome say who
	// performs it and what happens (Rule).
	Action  Action
	Actor   string
	Outcome string
	// Spent reports that Cycles reached Budget.
	Spent bool
	// Applied reports that a fallback was already performed for this
	// reason and head, and AppliedAction names it.
	Applied       bool
	AppliedAction Action
}

// Assess returns the stall for reason on head from history, without the
// record's applied-fallback ledger (see Evaluate).
func Assess(history []stagelabels.Hop, reason, head string) Stall {
	rule := RuleFor(reason)
	s := Stall{
		Reason:  strings.TrimSpace(reason),
		Class:   strings.TrimSpace(stagelabels.ReasonClass(reason)),
		Head:    strings.TrimSpace(head),
		Cycles:  Cycles(history, reason, head),
		Budget:  rule.Budget,
		Action:  rule.Action,
		Actor:   rule.Actor,
		Outcome: rule.Outcome,
	}
	if rule.NeverAuto && s.Action != NeedsHuman {
		s.Action = NeedsHuman
	}
	s.Spent = s.Cycles >= s.Budget && !isWaitReason(s.Class)
	return s
}

// Evaluate is Assess plus the record's ledger: whether a fallback was
// already performed for the same reason class and head.
func Evaluate(rec stagelabels.Record, reason, head string) Stall {
	s := Assess(rec.History, reason, head)
	if applied, ok := rec.StallFallbackFor(reason, head); ok {
		s.Applied = true
		s.AppliedAction = Action(applied)
	}
	return s
}

// Next answers what to do now, and why. ok is false while the budget is
// unspent and once the loop is terminal. When the budget is spent:
//
//   - the first time it answers the rule's action (Adopt, Reroute or
//     NeedsHuman);
//   - if an auto action (Adopt/Reroute) was already performed for this
//     reason and head and the item recurred, it answers NeedsHuman once, so
//     the item parks instead of bouncing through the same stage again;
//   - if NeedsHuman was already performed, it answers nothing: the item is
//     a person's, and no further cycle can act on it.
//
// A NeverAuto rule can never answer Adopt or Reroute.
func Next(rec stagelabels.Record, reason, head string) (Action, Stall, bool) {
	s := Evaluate(rec, reason, head)
	if !s.Spent {
		return "", s, false
	}
	if s.Applied {
		// A lifted needs-human (the adjudicator cleared the head) is as
		// terminal as the park itself: re-parking the same head would undo it.
		if s.AppliedAction == NeedsHuman || string(s.AppliedAction) == stagelabels.StallActionNeedsHumanLifted {
			return "", s, false
		}
		return NeedsHuman, s, true
	}
	return s.Action, s, true
}

// ShouldAct reports whether Next would answer an action.
func ShouldAct(rec stagelabels.Record, reason, head string) bool {
	_, _, ok := Next(rec, reason, head)
	return ok
}

// ExhaustedReason is the reason recorded when a fallback escalates a spent
// budget to a person. It is distinct from the looping reason, so a reader
// can tell "the item came back on author-permission-missing" from "the
// fallback for author-permission-missing ran out".
const ExhaustedReasonPrefix = "stall-budget-spent:"

// ExhaustedReason renders the escalation reason for a spent stall.
func ExhaustedReason(reason string) string {
	return ExhaustedReasonPrefix + strings.TrimSpace(stagelabels.ReasonClass(reason))
}
