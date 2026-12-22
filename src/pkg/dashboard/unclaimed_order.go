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
	// OverlapsOpenPR demotes a rework item whose pull request shares its
	// files with one already in flight below independent work of the same
	// priority (hivecommons/hive#26263, rule 3): while file-disjoint work
	// exists, a worker is not handed rework that edits a train member's
	// files. Priority still leads — the demotion never crosses a tier.
	OverlapsOpenPR bool
	// AgeMinutes is how long the work has been outstanding.
	AgeMinutes int
}

// issueUnclaimedRank reuses the repository's one actionable-issue ranking.
func issueUnclaimedRank(r github.ActionableIssueRank) unclaimedRank {
	return unclaimedRank{
		EndUser:      r.EndUser,
		PriorityTier: r.Tier,
		PriorityRank: r.PriorityRank,
		AgeMinutes:   r.AgeMinutes,
	}
}

// prUnclaimedRank is a queued PR's rank: no end-user author, the lowest issue
// tier, no priority label.
func prUnclaimedRank(it fixqueue.Item, now time.Time) unclaimedRank {
	return unclaimedRank{PriorityTier: prPriorityTier, AgeMinutes: prAgeMinutes(it, now)}
}

// unclaimedLess reports whether a is offered before b: end-user first, then
// priority tier, then the priority label, then rework with a defect of its own
// before base-only rework, then independent work over rework whose files a
// pull request already in flight carries, then the older item.
func unclaimedLess(a, b unclaimedRank) bool {
	if a.EndUser != b.EndUser {
		return a.EndUser
	}
	if a.PriorityTier != b.PriorityTier {
		return a.PriorityTier < b.PriorityTier
	}
	if a.PriorityRank != b.PriorityRank {
		return a.PriorityRank < b.PriorityRank
	}
	if a.BaseOnly != b.BaseOnly {
		return !a.BaseOnly
	}
	if a.OverlapsOpenPR != b.OverlapsOpenPR {
		return !a.OverlapsOpenPR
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
		ra := unclaimedRank{EndUser: a.EndUser, PriorityTier: a.PriorityTier, PriorityRank: a.PriorityRank, BaseOnly: a.BaseOnly, OverlapsOpenPR: a.OverlapsOpenPR, AgeMinutes: a.AgeMinutes}
		rb := unclaimedRank{EndUser: b.EndUser, PriorityTier: b.PriorityTier, PriorityRank: b.PriorityRank, BaseOnly: b.BaseOnly, OverlapsOpenPR: b.OverlapsOpenPR, AgeMinutes: b.AgeMinutes}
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
