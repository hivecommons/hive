package automerge

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The front of a merge train yields (hivecommons/hive#26258).
//
// A base under the current-base rule lets one pull request at a time bring
// its branch up to date: the front of the merge train. The slot used to be
// sticky. Its holder kept it through anything short of being closed, held by
// a label or an hour old, so a front parked for a person's decision, or one
// whose author pushed again, kept every ready pull request behind it waiting
// (38 of them for up to 127 minutes, and 18 for up to 216, on the hive that
// reported the issue).
//
// The rules here are the same for the pull request that holds the slot and
// for one that waits ahead of the caller:
//
//   - The slot is held only by a pull request that can use it now. A front
//     gives it up on the next evaluation of any pull request on the base when
//     it is parked at a repair or decision stage, when a lane found its head
//     red or a person's to merge, when its head moved by anything other than
//     the hive's own base refresh, or when it has not merged within
//     auto_merge.merge_train.front_green_within of taking the slot or of its
//     last refresh.
//   - A waiting pull request in one of those states is passed over: it keeps
//     its ticket and blocks nobody.
//   - A front that yielded rejoins behind the other ready members while the
//     yield is recent and its head is the one it yielded at, so a pull
//     request that cannot use the slot does not take it back from one that
//     can. A new head clears that.
//   - A front the hive has not brought up to date yet, whose checks run again,
//     gives the slot up too, and a waiting pull request back in CI or review is
//     passed over: neither can merge now (hivecommons/hive#27841). The one
//     front that keeps the slot while its checks run is the one the hive just
//     brought up to date with the base: it was ready first, and those checks
//     are the last step of its merge.
//   - Order among ready members is the one order (mergeOrder).
//   - Where GitHub itself does not require up-to-date branches, fronts of
//     trains whose files are disjoint may refresh side by side, at most
//     auto_merge.merge_train.max_concurrent_refreshes per base.

const (
	// DefaultMergeTrainFrontGreenWithin mirrors
	// config.DefaultMergeTrainFrontGreenWithin: a full CI run on the hives
	// that reported hivecommons/hive#26258 took 30 to 44 minutes, so a front
	// that has not merged 45 minutes after its last refresh has stalled past
	// one run.
	DefaultMergeTrainFrontGreenWithin = 45 * time.Minute
	// DefaultMergeTrainMaxConcurrentRefreshes mirrors
	// config.DefaultMergeTrainMaxConcurrentRefreshes: one refresh per base
	// at a time.
	DefaultMergeTrainMaxConcurrentRefreshes = 1
	// DefaultMergeTrainFrontMaxPasses mirrors
	// config.DefaultMergeTrainFrontMaxPasses: how many pull requests outside
	// a front's train may merge past it in a row before it merges first.
	DefaultMergeTrainFrontMaxPasses = 3
	// DefaultMergeTrainSkipDisjointMaxBaseCommits mirrors
	// config.DefaultMergeTrainSkipDisjointMaxBaseCommits: a base further
	// ahead than this is not shown harmless by disjoint files alone.
	DefaultMergeTrainSkipDisjointMaxBaseCommits = 10
	// DefaultMergeTrainRefreshedSeatWindow mirrors
	// config.DefaultMergeTrainRefreshedSeatWindow: how long a train seat
	// follows a head the hive refreshed (hivecommons/hive#26252).
	DefaultMergeTrainRefreshedSeatWindow = 30 * time.Minute
	// mergeTrainFrontSettle is how long after a pull request takes the
	// refresh slot, or joins the line, its stage record and stage label are
	// not read as a reason to pass it over. The lane that admitted it writes
	// both at the end of the same evaluation, so until then they describe
	// the pass before: a pull request that just left 070 would be read as
	// still under repair.
	mergeTrainFrontSettle = 2 * time.Minute
)

// MergeTrainPolicy is the live auto_merge.merge_train.* policy.
type MergeTrainPolicy struct {
	Enabled           bool
	MaxRebaseAttempts int
	// FrontGreenWithin is auto_merge.merge_train.front_green_within: how
	// long a front may hold a base's refresh slot without merging, from
	// taking it or from its latest refresh. 0 or less means the default.
	FrontGreenWithin time.Duration
	// MaxConcurrentRefreshes is
	// auto_merge.merge_train.max_concurrent_refreshes: fronts of disjoint
	// trains refreshing side by side per base. 0 or less means the default.
	MaxConcurrentRefreshes int
	// RefreshedSeatWindow is auto_merge.merge_train.refreshed_seat_window:
	// how long a seat follows a head the hive refreshed. 0 or less means
	// the default.
	RefreshedSeatWindow time.Duration
	// SkipDisjointRefresh is auto_merge.merge_train.skip_disjoint_refresh.
	SkipDisjointRefresh bool
	// SkipDisjointMaxBaseCommits is
	// auto_merge.merge_train.skip_disjoint_max_base_commits: how far ahead
	// the base may be for that skip. 0 or less means the default.
	SkipDisjointMaxBaseCommits int
	// FrontMaxPasses is auto_merge.merge_train.front_max_passes: how many
	// pull requests outside a front's train may merge past it in a row
	// while it is green on its refresh. 0 or less means no limit.
	FrontMaxPasses int
	// Stack resolves auto_merge.merge_train.stack for a repository
	// (owner/repo); nil means off everywhere.
	Stack MergeTrainStackSource
	// Handout is the merge-train hand-out mode the engine's own hand-out
	// paths follow (hivecommons/hive#26263, #26363): auto_merge.pr_overlap
	// (outside_trains_first and its bounds), resolved by cmd/hive's
	// mergeTrainPolicyFrom. The zero value is off; the default policy
	// carries the setting's own default (on).
	Handout hgithub.MergeTrainHandoutPolicy
}

// DefaultMergeTrainPolicy is the policy without an Options.MergeTrain hook:
// on, two rebase attempts per PR per front (config.DefaultMergeTrainMaxRebaseAttempts),
// and the config package's defaults for the front and its refresh.
var DefaultMergeTrainPolicy = MergeTrainPolicy{
	Enabled:                    true,
	MaxRebaseAttempts:          2,
	FrontGreenWithin:           DefaultMergeTrainFrontGreenWithin,
	MaxConcurrentRefreshes:     DefaultMergeTrainMaxConcurrentRefreshes,
	RefreshedSeatWindow:        DefaultMergeTrainRefreshedSeatWindow,
	FrontMaxPasses:             DefaultMergeTrainFrontMaxPasses,
	SkipDisjointMaxBaseCommits: DefaultMergeTrainSkipDisjointMaxBaseCommits,
	Handout:                    hgithub.MergeTrainHandoutPolicy{Enabled: true},
}

// Why a front gave up the refresh slot, or a waiting member was passed over.
// They appear in the yield log line and, mapped by mergeTrainFrontYieldEject,
// on the row of the pull request that yielded.
const (
	mergeTrainYieldHeadChanged = "head-changed"
	mergeTrainYieldCheckRed    = "check-failing"
	mergeTrainYieldCannotMerge = "cannot-merge-as-it-is"
	mergeTrainYieldSlotExpired = "slot-held-past-the-review-dwell"
	mergeTrainYieldOverCap     = "over-max-concurrent-refreshes"
	mergeTrainYieldHumanMerge  = "human-merge"
	mergeTrainYieldNotMerged   = "not-merged-within-front-green-window"
	mergeTrainYieldParkedAt    = "parked-at-"
	mergeTrainYieldNotReady    = "not-ready-to-merge"
)

// mergeTrainSkipDisjointMaxBaseCommits is the live
// auto_merge.merge_train.skip_disjoint_max_base_commits.
func (c *Engine) mergeTrainSkipDisjointMaxBaseCommits() int {
	if n := c.mergeTrainPolicyNow().SkipDisjointMaxBaseCommits; n > 0 {
		return n
	}
	return DefaultMergeTrainSkipDisjointMaxBaseCommits
}

// mergeTrainFrontGreenWithin is the live
// auto_merge.merge_train.front_green_within.
func (c *Engine) mergeTrainFrontGreenWithin() time.Duration {
	if d := c.mergeTrainPolicyNow().FrontGreenWithin; d > 0 {
		return d
	}
	return DefaultMergeTrainFrontGreenWithin
}

// mergeTrainMaxConcurrentRefreshes is the live
// auto_merge.merge_train.max_concurrent_refreshes for repo (owner/repo). It
// is 1 wherever GitHub requires up-to-date branches: only one head can merge
// per tip of such a base, so a second refresh is a CI run paid again.
func (c *Engine) mergeTrainMaxConcurrentRefreshes(repo string) int {
	if c.strictBaseObserved(repo) {
		return DefaultMergeTrainMaxConcurrentRefreshes
	}
	if n := c.mergeTrainPolicyNow().MaxConcurrentRefreshes; n > 0 {
		return n
	}
	return DefaultMergeTrainMaxConcurrentRefreshes
}

// The classes of the one train order; lower leads. Ordinary is zero, so a
// ticket saved before the classes existed, and an engine with no classifier,
// read as ordinary.
const (
	mergeTrainClassPriority = -1
	mergeTrainClassOrdinary = 0
)

// preparationTicketLess is the line for a refresh slot: a member whose refresh
// already ran and that stepped aside for an independent one (Yielded) keeps
// its place, a member that did not recently give the slot up leads one that
// did, and the rest is the one order (mergeOrder).
func preparationTicketLess(a, b preparationCandidate, cooling func(preparationCandidate) bool) bool {
	if a.Yielded != b.Yielded {
		return a.Yielded
	}
	if ca, cb := cooling(a), cooling(b); ca != cb {
		return !ca
	}
	return a.order().compare(b.order()) < 0
}

// order is the ticket's place in the one order. A ticket saved before the
// ready clock existed counts from its arrival.
func (p preparationCandidate) order() mergeOrder {
	ready := p.Ready
	if ready.IsZero() {
		ready = p.Since
	}
	return mergeOrder{Class: p.Priority, Outside: p.Outside, EndUser: p.EndUser, Opened: p.Created, Ready: ready, Number: p.Number}
}

// preparationCooling reports whether cand gave the refresh slot up at its
// current head within the front-green window: it rejoins behind the other
// ready members.
func (c *Engine) preparationCooling(st *basePreparation, now time.Time) func(preparationCandidate) bool {
	window := c.mergeTrainFrontGreenWithin()
	return func(cand preparationCandidate) bool {
		y, ok := st.Yields[cand.Number]
		return ok && y.Head == cand.Head && now.Sub(y.At) < window
	}
}

// preparationYieldMemory is how long a yield is remembered. It only bounds the
// store: a yield also goes when its pull request merges or leaves the base.
const preparationYieldMemory = 24 * time.Hour

// preparationTurn is cand as the train order reads it. One that gave the slot
// up at its current head stands in line as if it had been opened at that
// moment: every member opened before that has its turn first, and none opened
// later passes it. Without it the two oldest members that cannot merge in time
// took turns with the slot, and nobody behind them ever had it. Its priority
// class has had its turn too: the class is compared before the opening time, so
// two priority members would still take turns ahead of every ordinary one
// (hivecommons/hive#27404).
func preparationTurn(st *basePreparation, cand preparationCandidate) preparationCandidate {
	if cand.Ready.IsZero() {
		cand.Ready = cand.Since // a ticket saved before the clock existed
	}
	if y, ok := st.Yields[cand.Number]; ok && y.Head == cand.Head && y.At.After(cand.Created) {
		cand.Created = y.At
		if y.At.After(cand.Ready) {
			cand.Ready = y.At
		}
		cand.Priority, cand.Outside, cand.EndUser = mergeTrainClassOrdinary, false, false
	}
	return cand
}

// outsideMergeIsHarmless reports whether a merge that shares no file with
// another head leaves that head as tested on this repository:
// auto_merge.merge_train.skip_disjoint_refresh is on and nothing requires
// up-to-date branches.
func (c *Engine) outsideMergeIsHarmless(owner, repo string) bool {
	full := owner + "/" + repo
	return c.mergeTrainPolicyNow().SkipDisjointRefresh && !c.strictBaseObserved(full) && !c.requireCurrentBaseStrictFor(full)
}

// preparationDisturbs reports whether merging cand makes any of others stale,
// by the two things behindOnlyByDisjointBaseDelta refuses: a shared file, or a
// build or dependency file. What cannot be read disturbs.
func (c *Engine) preparationDisturbs(ctx context.Context, owner, repo string, cand preparationCandidate, others []preparationCandidate) bool {
	mine, err := c.mergeTrainHeadFiles(ctx, owner, repo, cand.Number, cand.Head)
	if err != nil || mine.truncated || mergeDisturbsAll(mine.files) {
		return true
	}
	for _, other := range others {
		if other.Number == cand.Number {
			continue
		}
		theirs, err := c.mergeTrainHeadFiles(ctx, owner, repo, other.Number, other.Head)
		if err != nil || theirs.truncated || mergeDisturbs(mine.files, theirs.files) {
			return true
		}
	}
	return false
}

// preparationMarkOutside works out which waiting tickets are outside every
// train. The file lists are the train planner's, read once per head. A train
// member that has been ready for auto_merge.merge_train.front_green_within is
// marked too: from then on it competes with the ones outside on equal terms,
// so newcomers outside the trains cannot keep it waiting for ever.
func (c *Engine) preparationMarkOutside(ctx context.Context, owner, repo string, st *basePreparation, now time.Time) {
	// A line of one needs no order, and no file list read for it.
	first := c.outsideTrainsFirst() && len(st.Waiting) > 1
	line := append(st.fronts(), st.Waiting...)
	for i := range st.Waiting {
		w := &st.Waiting[i]
		w.Outside = first && ((!w.Ready.IsZero() && now.Sub(w.Ready) >= c.mergeTrainFrontGreenWithin()) ||
			(!w.Repair && !c.preparationDisturbs(ctx, owner, repo, *w, line)))
	}
}

// preparationOrderWaiting puts the waiting tickets in the one train order.
// The sort is stable, so tickets the order does not tell apart stay as they
// arrived.
func (c *Engine) preparationOrderWaiting(st *basePreparation, now time.Time) {
	cooling := c.preparationCooling(st, now)
	slices.SortStableFunc(st.Waiting, func(a, b preparationCandidate) int {
		a, b = preparationTurn(st, a), preparationTurn(st, b)
		switch {
		case preparationTicketLess(a, b, cooling):
			return -1
		case preparationTicketLess(b, a, cooling):
			return 1
		}
		return 0
	})
}

// preparationNoteYield records that number gave the slot up at head, and
// drops the records older than preparationYieldMemory.
func (c *Engine) preparationNoteYield(st *basePreparation, number int, head, reason string, now time.Time) {
	for n, y := range st.Yields {
		if now.Sub(y.At) >= preparationYieldMemory {
			delete(st.Yields, n)
		}
	}
	if st.Yields == nil {
		st.Yields = map[int]preparationYield{}
	}
	st.Yields[number] = preparationYield{Head: head, Reason: reason, At: now}
}

// preparationParkedStage names the repair or decision stage pr is parked at
// (070 fixing, 071 needs-author, 072 returned, 085 needs-decision), from its
// stage label or the stage store, or "" when it is at none. since is when the
// pull request took its slot or ticket: inside mergeTrainFrontSettle of it
// nothing is read.
func (c *Engine) preparationParkedStage(owner, repo string, pr *gh.PullRequest, since, now time.Time) string {
	if now.Sub(since) < mergeTrainFrontSettle {
		return ""
	}
	return c.mergeTrainUnderRepair(owner, repo, pr)
}

// mergeTrainRefreshMergeParents is how many parents the hive's base refresh
// has: the head it updated and the base tip it merged in.
const mergeTrainRefreshMergeParents = 2

// preparationHeadIsHiveRefresh reports whether pr's live head, which differs
// from the head cand took the slot at, is explained by the refresh the hive
// claimed for it. It is not when no refresh was claimed, when the claimed
// head and base are not in the live head's history (preparationCompleted),
// or when the live head is a commit somebody put on top of the refresh: a
// commit with one parent, or a merge that does not have the claimed head as
// a parent. A refresh claimed before the base was recorded with authority,
// and a commit GitHub does not return, cannot be judged: the front keeps the
// slot, and the front-green window still bounds it.
func (c *Engine) preparationHeadIsHiveRefresh(ctx context.Context, owner, repo string, pr *gh.PullRequest, cand preparationCandidate, attempt preparationAttempt) bool {
	if attempt.Head == "" || attempt.Base == "" {
		return false
	}
	live := pr.GetHead().GetSHA()
	if live == attempt.Head || !attempt.AuthoritativeBase {
		return true // claimed and not landed yet, or not judgeable
	}
	// Both answers are facts about two commits, so they are read once.
	key := "merge-train-front-head|" + c.evaluatedHeadKey(owner, repo, cand.Number) + "|" + attempt.Head + "|" + attempt.Base + "|" + live
	if c.memory().hasOnce(key+"|refresh", c.clock()) {
		return true
	}
	if c.memory().hasOnce(key+"|push", c.clock()) {
		return false
	}
	if !c.preparationCompleted(ctx, owner, repo, pr, attempt) {
		return false
	}
	commit, _, err := c.gh.Repositories.GetCommit(hgithub.WithRESTCaller(ctx, "hive:base_preparation"), owner, repo, live, nil)
	if err != nil || commit == nil || len(commit.Parents) == 0 {
		return true
	}
	refresh := len(commit.Parents) == mergeTrainRefreshMergeParents &&
		slices.ContainsFunc(commit.Parents, func(p *gh.Commit) bool { return p.GetSHA() == attempt.Head })
	if refresh {
		c.memory().markOnce(key+"|refresh", c.clock())
	} else {
		c.memory().markOnce(key+"|push", c.clock())
	}
	return refresh
}

// mergeTrainFrontYieldWhy is the one rule for whether a pull request may
// hold, or wait in line for, a base's refresh slot: "" while it can use the
// slot, else why it cannot. pr is the live pull request, cand its slot or
// ticket, attempt its last recorded refresh, holding whether it has the slot
// now. The caller has already applied the terminal gates of
// preparationInvalidPR (closed, retargeted, draft, conflicting, held by a
// label, a person's merge by title or label).
//
// A repair owner (cand.Repair: the merge-forward of a conflicting head) is
// exempt from the stage and head rules while its repair runs: being at 070
// with a moving head is what a repair is.
func (c *Engine) mergeTrainFrontYieldWhy(ctx context.Context, owner, repo, base string, pr *gh.PullRequest, cand preparationCandidate, attempt preparationAttempt, holding bool, now time.Time) string {
	repairing := cand.Repair && now.Sub(cand.Since) < effects.DefaultUnresolvedTTL
	live := pr.GetHead().GetSHA()
	// The window runs from the slot's last step: taking it, or the latest
	// refresh the hive claimed for it.
	progress := cand.Since
	if attempt.Head != "" && attempt.At.After(progress) {
		progress = attempt.At
	}
	if cand.PassedAt.After(progress) {
		// A pull request outside its train merged first and moved the base:
		// the front starts over, and that is not time it wasted.
		progress = cand.PassedAt
	}
	if holding && attempt.Head != "" && attempt.Head == live && now.Sub(attempt.At) < effects.DefaultUnresolvedTTL {
		// The refresh is claimed and not visible yet. Work in flight is not
		// yanked: what the lanes know describes the head it replaces.
		return ""
	}
	if !repairing {
		refreshed := holding && live != "" && live != cand.Head
		if refreshed && !c.preparationHeadIsHiveRefresh(ctx, owner, repo, pr, cand, attempt) {
			return mergeTrainYieldHeadChanged
		}
		// A front whose refresh landed and that still reads 070 fixing is
		// waiting for CI on the refresh (the adopted stale-red recovery
		// admits such a head on purpose); the window below bounds it.
		if stage := c.preparationParkedStage(owner, repo, pr, progress, now); stage != "" && !(refreshed && stage == stagelabels.Fixing.Slug()) {
			return mergeTrainYieldParkedAt + stage
		}
	}
	if holding && !repairing && attempt.Head == "" && live == cand.Head && now.Sub(cand.Since) >= mergeTrainFrontSettle && c.preparationNotReady(ctx, owner, repo, pr, cand.Lane) {
		// Its checks run again and the hive has not updated it: the slot serves
		// nobody. A front the hive did update is being re-checked to merge.
		return mergeTrainYieldNotReady
	}
	// A verdict the front's own lane keeps the slot through (CI running,
	// review awaited on the refresh) is not a reason to take it away.
	if v, ok := c.mergeTrainVerdictFor(cand.Lane, owner, repo, cand.Number, live); ok && !preparationKeepsOwner(v.reason, nil) {
		switch {
		case v.humanMerge:
			return mergeTrainYieldHumanMerge
		case classifyCIReason(v.reason) == ciReasonRed:
			return mergeTrainYieldCheckRed
		case v.blocked:
			return mergeTrainYieldCannotMerge
		}
	}
	// A front that is green and current merges on its own evaluation
	// whether or not it holds the slot, so giving the slot up past the
	// window costs it nothing.
	if (holding || cand.Yielded) && now.Sub(progress) >= c.mergeTrainFrontGreenWithin() {
		return mergeTrainYieldNotMerged
	}
	return ""
}

// preparationNotReady reports a pull request known to be short of ready: its
// required checks have not finished, or its review has not approved it. What
// cannot be read is not "not ready".
func (c *Engine) preparationNotReady(ctx context.Context, owner, repo string, pr *gh.PullRequest, lane string) bool {
	if c.preparationRefreshCIInFlight(ctx, owner, repo, pr) {
		return true
	}
	ready, known := c.preparationReadiness(ctx, owner, repo, pr, lane)
	return known && !ready
}

// mergeTrainFrontYieldEject maps a yield reason to the ejection the stage
// store already records for a train member that lost its seat, so the row
// of the pull request that yielded says why in the words the board has.
func mergeTrainFrontYieldEject(why string) string {
	switch why {
	case mergeTrainYieldHeadChanged:
		return mergeTrainEjectHeadMoved
	case mergeTrainYieldCheckRed:
		return mergeTrainEjectCIRed
	case mergeTrainYieldHumanMerge:
		return mergeTrainEjectHumanMerge
	case mergeTrainYieldNotMerged, mergeTrainYieldSlotExpired, mergeTrainYieldNotReady:
		return mergeTrainEjectCIPending
	case mergeTrainYieldCannotMerge, mergeTrainYieldOverCap:
		return mergeTrainEjectHeld
	}
	return mergeTrainEjectUnderRepair
}

// mergeTrainFrontYielded is the outcome of one front giving up its slot.
type mergeTrainFrontYielded struct {
	number int
	head   string
	why    string
}

// reportMergeTrainFrontYields logs one INFO line per yield with the pull
// request, the reason and who has the slot now, and notes the reason on the
// yielding pull request's stage record. Called outside the store's lock.
func (c *Engine) reportMergeTrainFrontYields(owner, repo, base string, yields []mergeTrainFrontYielded, tookOver, waiting int) {
	if len(yields) == 0 {
		return
	}
	store := c.stageStoreOrShared()
	for _, y := range yields {
		c.info("merge train front yielded", "repo", owner+"/"+repo, "base", base, "pr", y.number, "head", y.head,
			"reason", y.why, "took_over", tookOver, "waiting", waiting)
		if store != nil {
			store.NoteTrainEjected(stagelabels.Key(owner+"/"+repo, y.number), y.head, mergeTrainFrontYieldEject(y.why), c.now())
		}
	}
}

// preparationYieldFronts applies mergeTrainFrontYieldWhy and the terminal
// gates to every pull request holding a refresh slot and releases the ones
// that cannot use it. A yield for a reason that passes (anything but closed,
// gone or retargeted) is remembered so the member rejoins behind the others.
func (c *Engine) preparationYieldFronts(ctx context.Context, owner, repo, base string, st *basePreparation, now time.Time) ([]mergeTrainFrontYielded, error) {
	var yields []mergeTrainFrontYielded
	for _, front := range st.fronts() {
		pr, why, err := c.preparationFrontLive(ctx, owner, repo, base, front, front.Repair && now.Sub(front.Since) < effects.DefaultUnresolvedTTL)
		if err != nil {
			return yields, err
		}
		head := front.Head
		if why == "" {
			why = c.mergeTrainFrontYieldWhy(ctx, owner, repo, base, pr, front, st.Attempts[front.Number], true, now)
			head = pr.GetHead().GetSHA()
			if at := st.Attempts[front.Number]; why == "" && head != "" && head != front.Head && at.AuthoritativeBase && at.Head != "" && at.Head != head && at.Landed != head {
				at.Landed = head // the rule above verified it is the hive's own refresh
				st.Attempts[front.Number] = at
			}
			held := front.Since
			if front.PassedAt.After(held) {
				held = front.PassedAt
			}
			if why == "" && now.Sub(held) >= c.preparationWindow() {
				why = mergeTrainYieldSlotExpired
			}
		} else if pr != nil {
			head = pr.GetHead().GetSHA()
		}
		if why == "" {
			continue
		}
		st.releaseFront(front.Number)
		if pr == nil || why == "closed" || why == "retargeted" {
			delete(st.Attempts, front.Number) // it does not come back to this base
		} else if why != mergeTrainYieldHeadChanged {
			// A new head is a new pull request as far as the slot goes: it
			// rejoins in the train order once its lane finds it ready.
			c.preparationNoteYield(st, front.Number, head, why, now)
		}
		yields = append(yields, mergeTrainFrontYielded{number: front.Number, head: head, why: why})
	}
	// A cap that came down (the setting, or GitHub now requiring up-to-date
	// branches) applies to the fronts already refreshing: the latest ones
	// go back in line in their place, with nothing held against them.
	for limit := c.mergeTrainMaxConcurrentRefreshes(owner + "/" + repo); len(st.fronts()) > limit && len(st.Parallel) > 0; {
		last := st.Parallel[len(st.Parallel)-1]
		st.releaseFront(last.Number)
		st.Waiting = append(st.Waiting, last)
		yields = append(yields, mergeTrainFrontYielded{number: last.Number, head: last.Head, why: mergeTrainYieldOverCap})
	}
	return yields, nil
}

// preparationFrontLive reads a front's live pull request and applies the
// terminal gates; relaxConflict lets a conflicting head through, for a repair
// in progress. A pull request GitHub no longer has is "gone" with a nil
// payload.
func (c *Engine) preparationFrontLive(ctx context.Context, owner, repo, base string, front preparationCandidate, relaxConflict bool) (*gh.PullRequest, string, error) {
	pr, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:base_preparation"), owner, repo, front.Number)
	if isGitHubStatus(err, http.StatusNotFound) {
		return nil, "gone", nil
	}
	if err != nil {
		return nil, "", err
	}
	return pr, c.preparationInvalidPR(pr, base, relaxConflict), nil
}

// preparationParallelSlot reports whether candidate may take a refresh slot
// beside the fronts that hold one: the base's cap leaves room, neither side
// is a repair, and candidate's train is disjoint from every front's
// (preparationIndependent: no shared build-affecting file, no shared or
// blocked claimed issue, diverged heads). An unreadable front refuses.
func (c *Engine) preparationParallelSlot(ctx context.Context, owner, repo string, st *basePreparation, candidate *gh.PullRequest, repair bool) bool {
	fronts := st.fronts()
	if repair || len(fronts) == 0 || len(fronts) >= c.mergeTrainMaxConcurrentRefreshes(owner+"/"+repo) {
		return false
	}
	for _, front := range fronts {
		if front.Repair {
			return false
		}
		other, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:base_preparation"), owner, repo, front.Number)
		if err != nil || !c.preparationIndependent(ctx, owner, repo, candidate, other) {
			return false
		}
	}
	return true
}

// preparationParallelTurn reports the waiting pull request that has the
// prior claim on a free parallel slot, or 0 when it is number's turn: a
// usable member ahead of number in the train order whose own train is also
// disjoint from every front. A member ahead that shares a front's train
// waits for that front and is passed. At most preparationMaxPredecessors
// usable members are examined; the next one keeps its place.
func (c *Engine) preparationParallelTurn(ctx context.Context, owner, repo, base string, st *basePreparation, number int, now time.Time) (int, error) {
	passed := 0
	for _, next := range st.Waiting {
		if next.Number == number {
			return 0, nil
		}
		pr, why, err := c.preparationFrontLive(ctx, owner, repo, base, next, next.Repair)
		if err != nil {
			return 0, err
		}
		if why != "" || pr.GetHead().GetSHA() != next.Head ||
			c.mergeTrainFrontYieldWhy(ctx, owner, repo, base, pr, next, st.Attempts[next.Number], false, now) != "" {
			continue // cannot use a slot now: it blocks nobody
		}
		if passed >= preparationMaxPredecessors || c.preparationParallelSlot(ctx, owner, repo, st, pr, next.Repair) {
			return next.Number, nil
		}
		passed++
	}
	return 0, nil
}

// Wait reasons of a pull request that is in no train with the pull request
// ahead of it (hivecommons/hive#26258). They keep the base-refresh: prefix
// the stage engine and the lanes read, and name the limit rather than a pull
// request the waiting one has nothing to do with.
const (
	// basePreparationSlotsInUse: every refresh slot of the base
	// (auto_merge.merge_train.max_concurrent_refreshes) is taken by other
	// merge trains.
	basePreparationSlotsInUse = basePreparationPrefix + "refresh-slots-in-use"
	// basePreparationMergeGuard: another lane or relay held the destination
	// guard, so this pass evaluated nothing on the pull request.
	basePreparationMergeGuard = basePreparationPrefix + "merge-guard"
	// basePreparationGitHubCurrent: GitHub requires up-to-date branches on
	// this base, so one pull request refreshes per base tip whatever its
	// files.
	basePreparationGitHubCurrent = basePreparationPrefix + "github-requires-current-branch"
)

// preparationUnrelated reports whether candidate shares no path that can
// affect a build or test with any of others: it is in none of their merge
// trains. The file lists are the train planner's, read once per head. An
// unreadable or empty list answers false: without the files the pull
// requests are treated as one train.
func (c *Engine) preparationUnrelated(ctx context.Context, owner, repo string, candidate *gh.PullRequest, others []preparationCandidate) bool {
	if candidate == nil || len(others) == 0 {
		return false
	}
	mine, err := c.mergeTrainFiles(ctx, owner, repo, candidate.GetNumber(), candidate.GetHead().GetSHA())
	if err != nil || len(mine) == 0 {
		return false
	}
	for _, other := range others {
		theirs, err := c.mergeTrainFiles(ctx, owner, repo, other.Number, other.Head)
		if err != nil || len(theirs) == 0 {
			return false
		}
		for _, f := range mine {
			if !isDocsOnlyPath(f) && slices.Contains(theirs, f) {
				return false
			}
		}
	}
	return true
}

// preparationWaitingBehind is the reason candidate waits for a refresh slot
// while ahead holds or precedes it: queued behind ahead when the two are in
// one train (or that cannot be told), else the limit that makes it wait.
func (c *Engine) preparationWaitingBehind(ctx context.Context, owner, repo string, st *basePreparation, candidate *gh.PullRequest, ahead int) string {
	others := st.fronts()
	if len(others) == 0 {
		for _, w := range st.Waiting {
			if w.Number == ahead {
				others = []preparationCandidate{w}
			}
		}
	}
	if !c.preparationUnrelated(ctx, owner, repo, candidate, others) {
		return preparationQueued(ahead)
	}
	if c.strictBaseObserved(owner + "/" + repo) {
		return basePreparationGitHubCurrent
	}
	return basePreparationSlotsInUse
}

// basePreparationPassedPrefix starts the reason of a front that is being
// refreshed again because pull requests outside its train merged first:
// base-refresh:preparing:passed#<times>/<limit>, limit 0 for no limit.
const basePreparationPassedPrefix = basePreparationReady + ":passed#"

// preparationFrontReason is the reason a front's row carries while it
// refreshes: reason itself, or, when pull requests outside its train have
// merged past it, the same wait with the count.
func (c *Engine) preparationFrontReason(owner, repo, base string, number int, reason string) string {
	if reason != basePreparationReady {
		return reason
	}
	snapshot, err := c.preparationStore().ownerSnapshot(preparationKey(owner, repo, base))
	if err != nil || snapshot.Owner.Number != number || snapshot.Owner.Passed <= 0 {
		return reason
	}
	limit := c.mergeTrainPolicyNow().FrontMaxPasses
	if limit < 0 {
		limit = 0
	}
	return basePreparationPassedPrefix + strconv.Itoa(snapshot.Owner.Passed) + "/" + strconv.Itoa(limit)
}

// mergeTrainAfterFrontMerge runs right after a train's front merged: every
// sibling is read back and, as GitHub now reports it, sent for a rebase
// (dirty, within the loop guard); of the behind siblings only the incoming
// front, the next seat in the order, is updated, so a member gets one new
// head when it fronts instead of one per merge ahead of it. A sibling GitHub has
// not re-evaluated yet (unknown) is left to the next pass, which replans,
// and a dependency bot's branch is left to the bot.
func (c *Engine) mergeTrainAfterFrontMerge(ctx context.Context, plan *mergeTrainPlan, front int) {
	if plan == nil {
		return
	}
	g, ok := plan.group(front)
	if !ok || g.Front() != front {
		return
	}
	c.noteMergeTrainFrontMerged(plan.owner, plan.repo, g.Base, front)
	policy := c.mergeTrainPolicyNow()
	for i, n := range g.Siblings() {
		live, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:automerge_merge_train"), plan.owner, plan.repo, n)
		if err != nil {
			if !isGitHubStatus(err, http.StatusNotFound) {
				c.warn("merge train: could not read sibling after the front merged", "repo", plan.displayRepo, "pr", n, "front", front, "error", err)
			}
			continue
		}
		if !strings.EqualFold(live.GetState(), "open") {
			continue
		}
		state := strings.ToLower(strings.TrimSpace(live.GetMergeableState()))
		head := live.GetHead().GetSHA()
		if (state == "behind" || mergeTrainDirty(state)) && c.leaveBaseSyncToDependencyBot(plan.displayRepo, plan.owner, plan.repo, live, "merge-train") {
			continue
		}
		switch {
		case state == "behind":
			if c.requireCurrentBaseFor(plan.owner + "/" + plan.repo) {
				continue // the next admitted preparation front owns its refresh
			}
			if i > 0 {
				// Only the front gets a new head (hivecommons/hive#26258,
				// from hivecommons/hive#26295): this sibling is not the
				// incoming front, so it is updated when it fronts and not
				// once per merge ahead of it. A conflicting sibling below
				// still gets its bounded rebase request: without it the
				// member could never merge.
				continue
			}
			// Queue-aware base sync (#22646): on a queue-gated base the
			// merge queue re-tests on the current base, so the sibling's
			// base sync would only restart its CI.
			if d, skip := c.skipBaseSyncForPR(ctx, plan.owner, plan.repo, n, g.Base, state); skip {
				c.info("merge train: sibling base sync skipped; "+d.Reason, "repo", plan.displayRepo, "pr", n, "front", front)
				continue
			}
			if err := c.executeUpdateBranchEffect(ctx, plan.owner, plan.repo, n, head, "merge-train:front-merged#"+strconv.Itoa(front)); err != nil {
				switch classifyUpdateBranchError(err, c.isForkPR(live)) {
				case updateBranchUpToDate:
				case updateBranchConflict:
					c.mergeTrainRequestSiblingRebase(ctx, plan, g, live, front, policy)
				default:
					c.warn("merge train: update-branch failed on sibling", "repo", plan.displayRepo, "pr", n, "front", front, "error", err)
				}
				continue
			}
			c.info("merge train: sibling branch updated after the front merged", "repo", plan.displayRepo, "pr", n, "front", front)
		case mergeTrainDirty(state):
			c.mergeTrainRequestSiblingRebase(ctx, plan, g, live, front, policy)
		}
	}
}

func (c *Engine) mergeTrainRequestSiblingRebase(ctx context.Context, plan *mergeTrainPlan, g *mergeTrainGroup, live *gh.PullRequest, front int, policy MergeTrainPolicy) {
	n := live.GetNumber()
	if c.rebaseResolver == nil {
		return
	}
	if c.mergeTrainAttempts(plan.owner, plan.repo, n, front) >= policy.MaxRebaseAttempts {
		return
	}
	attempt := c.bumpMergeTrainAttempts(plan.owner, plan.repo, n, front)
	if c.hotspotRecorder != nil {
		c.hotspotRecorder.RecordConflict(plan.owner+"/"+plan.repo, n, mergeTrainSharedFiles(g, n))
	}
	req := RebaseRequest{Repo: plan.owner + "/" + plan.repo, Number: n, Base: g.Base, Head: live.GetHead().GetRef(), HeadSHA: live.GetHead().GetSHA(), Front: front, Attempt: attempt, MaxAttempts: policy.MaxRebaseAttempts, Lane: plan.lane}
	if err := c.rebaseResolver.RequestRebase(ctx, req); err != nil {
		c.warn("merge train: rebase request failed on sibling", "repo", plan.displayRepo, "pr", n, "front", front, "attempt", attempt, "error", err)
		return
	}
	c.info("merge train: rebase requested for sibling after the front merged", "repo", plan.displayRepo, "pr", n, "front", front, "attempt", attempt, "max_attempts", policy.MaxRebaseAttempts)
}
