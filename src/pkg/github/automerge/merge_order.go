package automerge

import (
	"slices"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// The one order in which ready pull requests merge (hivecommons/hive#28277),
// the owner's:
//
//	a) pull requests in no merge train before train members,
//	b) then end users' items,
//	c) then age, oldest first.
//
// Everything that picks the next ready pull request sorts with
// mergeOrder.compare: the base-refresh slots (preparationTicketLess), the
// seats of a train and so the members of a train pull request
// (mergeTrainSeatLess), the stack (stackTicketLess), the lanes' pass over a
// repository (orderLanePass) and the turns of stranded pull requests
// (addStrandedQueueTurns).
//
// Ahead of the three stands only a person's word on one item: a star or a
// high-priority label (hub.priority_items). What the callers check before
// they ask, such as a head in conflict or a slot just given up, is about
// whether a pull request can merge now, not about its priority.
type mergeOrder struct {
	// Class is mergeTrainClassPriority for a starred or high-priority item.
	Class int
	// Outside: in no merge train.
	Outside bool
	// EndUser: raised by an end user, as Customers records it.
	EndUser bool
	// Opened is when the oldest open issue the pull request closes was
	// opened, or the pull request itself when it closes none.
	Opened time.Time
	// Ready breaks a tie: ready longest first. Zero is not known yet, and
	// waits behind every known one.
	Ready  time.Time
	Number int
}

// compare is negative when a merges before b.
func (a mergeOrder) compare(b mergeOrder) int {
	if c := a.compareClass(b); c != 0 {
		return c
	}
	if a.Opened.IsZero() != b.Opened.IsZero() {
		return before(a.Opened.IsZero()) // saved before the age was kept: it was here first
	}
	if c := a.Opened.Compare(b.Opened); c != 0 {
		return c
	}
	if a.Ready.IsZero() != b.Ready.IsZero() {
		// Ready longest first, so one whose ready time is not known — a
		// member on its first seat — waits behind one whose is. Skipping the
		// key instead would order the same pair differently depending on
		// which other member it is compared with.
		return before(!a.Ready.IsZero())
	}
	if c := a.Ready.Compare(b.Ready); c != 0 {
		return c
	}
	return a.Number - b.Number
}

// compareClass is compare without the age.
func (a mergeOrder) compareClass(b mergeOrder) int {
	switch {
	case a.Class != b.Class:
		return a.Class - b.Class
	case a.Outside != b.Outside:
		return before(a.Outside)
	case a.EndUser != b.EndUser:
		return before(a.EndUser)
	}
	return 0
}

func before(first bool) int {
	if first {
		return -1
	}
	return 1
}

// mergeOrderOf reads pr's place in the order from the hive's one priority
// classifier (Options.PriorityItems). Outside and Ready are the caller's: only
// it knows the trains. An end user is a person Customers tags `end-user`
// (github.EndUserAuthor); the item is theirs when they opened an issue the
// pull request closes, or the pull request itself. With no classifier, or
// hub.priority_items off, only the age is left.
//
// The tracker stores what a pull request takes from its issues under its
// row's spelling of the repository, so the lookup asks with both.
func (c *Engine) mergeOrderOf(owner, repo string, pr *gh.PullRequest) mergeOrder {
	if pr == nil {
		return mergeOrder{}
	}
	o := mergeOrder{Number: pr.GetNumber(), Opened: pr.GetCreatedAt().Time}
	if c == nil || c.priorityItems == nil {
		return o
	}
	classifier, full := c.priorityItems(), owner+"/"+repo
	if opened := classifier.IssueOpened(o.Number, full, repo); !opened.IsZero() {
		o.Opened = opened
	}
	for _, reason := range classifier.Reasons(o.Number, labelNames(pr.Labels), hgithub.EndUserAuthor(hgithub.SafeGetLogin(pr.GetUser())), full, repo) {
		if reason == hgithub.PriorityReasonEndUser {
			o.EndUser = true
		} else {
			o.Class = mergeTrainClassPriority
		}
	}
	return o
}

// orderLanePass is the order a lane evaluates, and so merges, a repository's
// open pull requests in. One in no train of the pass's plan is outside.
func (c *Engine) orderLanePass(owner, repo string, prs []*gh.PullRequest, plan *mergeTrainPlan) []*gh.PullRequest {
	if c == nil || len(prs) < 2 {
		return prs
	}
	outsideFirst := c.outsideTrainsFirst()
	order := make(map[*gh.PullRequest]mergeOrder, len(prs))
	for _, pr := range prs {
		o := c.mergeOrderOf(owner, repo, pr)
		if plan != nil && outsideFirst {
			// A candidate shares a train's files without a seat yet
			// (hivecommons/hive#15825): it stands in that train's line, not
			// outside it, as the ticket-level rule (preparationMarkOutside)
			// already reads it.
			_, rides := plan.group(o.Number)
			_, shares := plan.candidates[o.Number]
			o.Outside = !rides && !shares
		}
		order[pr] = o
	}
	out := slices.Clone(prs)
	slices.SortStableFunc(out, func(a, b *gh.PullRequest) int { return order[a].compare(order[b]) })
	return out
}

// outsideTrainsFirst is auto_merge.pr_overlap.outside_trains_first.
func (c *Engine) outsideTrainsFirst() bool { return c.mergeTrainPolicyNow().Handout.Enabled }

// mergeDisturbs reports whether merging a pull request that changes mine
// makes one that changes theirs stale: they share a file. A build or
// dependency file (mergeDisturbsAll) makes everybody stale.
func mergeDisturbs(mine, theirs []string) bool {
	return slices.ContainsFunc(theirs, func(f string) bool { return slices.Contains(mine, f) })
}

// mergeDisturbsAll reports whether merging a pull request that changes mine
// makes every other one stale. An empty list means its files are not known,
// which counts as yes.
func mergeDisturbsAll(mine []string) bool {
	return len(mine) == 0 || slices.ContainsFunc(mine, isBuildOrDependencyPath)
}
