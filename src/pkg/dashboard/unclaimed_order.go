package dashboard

import (
	"sort"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github"
)

// The unclaimed set and its one ordering (hivecommons/hive#25060 follow-up).
//
// An operator's contract: a Clanker takes anything in the ready/unclaimed
// queue, pushes a head, releases the item and moves on. The unclaimed set is
// made of THREE classes, not one:
//
//   - actionable issues (the issue lane's own filters),
//   - PRs that failed CI (the fix queue's red-PR items), and
//   - PRs that failed review (the same fix queue, an item whose reviewer asked
//     for changes: fixqueue.Item.HumanChangesRequested).
//
// One order covers them, shared by the lane endpoint and the websocket task
// selector so a lane worker and a relay never disagree about what is next:
//
//  1. priority, HIGHEST first. For an issue this is the ranking the repo
//     already publishes: an END-USER issue leads, then the priority tier
//     (human-filed work with a priority label, other human work,
//     human-acknowledged hive work, the rest) and the mapped priority label
//     inside the first tier — github.ActionableIssueRank, the same key
//     github.RankActionableIssues sorts by. A PR carries no priority of its
//     own and ranks with the lowest issue tier.
//  2. then age, OLDEST first: an issue's enumerated age, or a PR's own
//     creation age.
//
// A PR's age is its OWN creation age (fixqueue.Item.OpenedAt), not the age of
// its failing head: the failing head is replaced by every push, including the
// fixer's own, so an old red PR would look brand new after each attempt and
// could be starved by younger work forever. PR creation age is the age of the
// outstanding problem, and it is the clock sortQueue already read.

// prPriorityTier is where a PR ranks against issues: the lowest actionable
// issue tier. A PR has no end-user author and no priority label, so it queues
// with ordinary backlog work and age decides against it.
const prPriorityTier = 3

// unclaimedRank is the ordering key of one unclaimed item.
type unclaimedRank struct {
	// EndUser is true only for an actionable issue whose author is an end
	// user. No PR carries it.
	EndUser bool
	// PriorityTier is the actionable-issue tier (0 highest) for an issue, and
	// prPriorityTier for a PR.
	PriorityTier int
	// PriorityLabel is true when the row carries one of the repo's priority
	// labels (github.IssueHasPriorityLabel — priority/*, triage/accepted,
	// kind/bug, ..., the same set and the same match the tier reads, so the
	// two can never disagree on a hive whose governor.labels.priority
	// replaces it). It
	// ranks a labelled row ahead of an unlabelled one of
	// the same author class and age, whoever wrote it: for an issue the tier
	// already promotes a human-author label into tier 0, but our own
	// relay-authored work never leaves tier 3, and an operator's priority
	// label on it must still win.
	PriorityLabel bool
	// PriorityRank is the mapped priority label's index inside tier 0; 0 for
	// every item that carries no priority label.
	PriorityRank int
	// BaseOnly is true for PR rework whose only problem is its base (a
	// conflict or needs-rebase with no failing check and no changes
	// requested). Inside one priority class it is offered after everything
	// else, so a worker is not spent on a rebase the next sibling merge
	// undoes (contribute.rework_base_only_last, hivecommons/hive#26253). No
	// issue carries it.
	BaseOnly bool
	// AgeMinutes is how long the work has been outstanding.
	AgeMinutes int
}

// issueUnclaimedRank reuses the repository's one actionable-issue ranking.
// It is the ONE encoding of the tier-0 proxy — a rank in tier 0 is a
// human-filed issue carrying a priority label, so the JSON priority_label
// field is derived from the tier here and nowhere else: every lane item
// builds its priority keys through this function (or through
// trackerUnclaimedRank / prUnclaimedRank below), so the ladder behind
// actionableIssueRankTier and the JSON field cannot drift apart.
func issueUnclaimedRank(r github.ActionableIssueRank) unclaimedRank {
	return unclaimedRank{
		EndUser:       r.EndUser,
		PriorityTier:  r.Tier,
		PriorityLabel: r.Tier == 0,
		PriorityRank:  r.PriorityRank,
		AgeMinutes:    r.AgeMinutes,
	}
}

// trackerUnclaimedRank ranks one board row (a stage-070 fixing PR or a
// claimed-stage issue the scanner may take back) by the SAME classification
// the repository already applies to issues (github.ActionableIssueRankOf):
// an end-user row leads, a human — an external contributor — outranks our own
// hive and relay authors, and the repo's priority labels mark a row as
// labelled. Age breaks ties, oldest first. It is the lane's half of "what
// matters, not what is newest": a relay-authored row can never be offered
// ahead of an external contributor's row of the same age class.
func trackerUnclaimedRank(it StageTrackerItem, ageMinutes int) unclaimedRank {
	r := github.ActionableIssueRankOf(github.Issue{
		EndUser:       it.EndUserIssue,
		AuthorIsHuman: it.AuthorKind == authorKindHuman,
		Labels:        it.Labels,
		AgeMinutes:    ageMinutes,
	})
	rank := issueUnclaimedRank(r)
	// The board row's own labels answer the membership question through the
	// repo's one predicate, so a relay-authored row whose operator added a
	// priority label ranks as labelled even though its tier never leaves 3.
	rank.PriorityLabel = rank.PriorityLabel || github.IssueHasPriorityLabel(it.Labels)
	return rank
}

// prUnclaimedRank is a queued PR's rank: no end-user author, the lowest issue
// tier, no priority label.
func prUnclaimedRank(it fixqueue.Item, now time.Time) unclaimedRank {
	return unclaimedRank{PriorityTier: prPriorityTier, AgeMinutes: prAgeMinutes(it, now)}
}

// unclaimedLess reports whether a is offered before b: end-user first, then
// priority tier, then the priority label, then rework with a defect of its own
// before base-only rework, then the older item.
func unclaimedLess(a, b unclaimedRank) bool {
	if a.EndUser != b.EndUser {
		return a.EndUser
	}
	if a.PriorityTier != b.PriorityTier {
		return a.PriorityTier < b.PriorityTier
	}
	if a.PriorityLabel != b.PriorityLabel {
		return a.PriorityLabel
	}
	if a.PriorityRank != b.PriorityRank {
		return a.PriorityRank < b.PriorityRank
	}
	if a.BaseOnly != b.BaseOnly {
		return !a.BaseOnly
	}
	return a.AgeMinutes > b.AgeMinutes
}

// prAgeMinutes is a queued PR's age for the unclaimed order: the time since
// the PR was opened, or since it entered the fix queue when its open time is
// unknown (an older enqueueing path that did not record OpenedAt). A zero
// reading makes the item the youngest, never the oldest, so an unknown age
// cannot jump the queue.
func prAgeMinutes(it fixqueue.Item, now time.Time) int {
	opened := it.OpenedAt
	if opened.IsZero() {
		opened = it.EnqueuedAt
	}
	if opened.IsZero() || now.Before(opened) {
		return 0
	}
	return int(now.Sub(opened).Minutes())
}

// sortUnclaimedItems orders a lane page by the operator's contract. The
// tie-breakers (source, repo, number) are deterministic so two builds of the
// same snapshot return the same page.
func sortUnclaimedItems(items []clankerRoleWorkItem) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		ra := unclaimedRank{EndUser: a.EndUser, PriorityTier: a.PriorityTier, PriorityLabel: a.PriorityLabel, PriorityRank: a.PriorityRank, BaseOnly: a.BaseOnly, AgeMinutes: a.AgeMinutes}
		rb := unclaimedRank{EndUser: b.EndUser, PriorityTier: b.PriorityTier, PriorityLabel: b.PriorityLabel, PriorityRank: b.PriorityRank, BaseOnly: b.BaseOnly, AgeMinutes: b.AgeMinutes}
		if unclaimedLess(ra, rb) {
			return true
		}
		if unclaimedLess(rb, ra) {
			return false
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		return a.Number < b.Number
	})
}

// issueAgeMinutesFromMap reads the enumerated issue's age in minutes. Absent
// or malformed reads 0 (youngest), so an older snapshot cannot accidentally
// outrank newer work.
func issueAgeMinutesFromMap(issue map[string]any) int {
	switch n := issue["age_minutes"].(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	default:
		return 0
	}
}

// actionableIssueRankFromMap builds the one actionable-issue rank from the
// enumerated issue map, so the lane and the relay selector read the same key
// github.RankActionableIssues uses.
func actionableIssueRankFromMap(issue map[string]any) github.ActionableIssueRank {
	return github.ActionableIssueRankOf(github.Issue{
		EndUser:           issueEndUserFromMap(issue),
		AuthorIsHuman:     boolFromAny(issue["author_is_human"]),
		HumanAcknowledged: boolFromAny(issue["human_acknowledged"]),
		Labels:            stringSliceFromAny(issue["labels"]),
		Assignees:         stringSliceFromAny(issue["assignees"]),
		AgeMinutes:        issueAgeMinutesFromMap(issue),
	})
}

// boolFromAny reads an optional boolean field; a missing or non-boolean value
// is false.
func boolFromAny(v any) bool {
	b, _ := v.(bool)
	return b
}
