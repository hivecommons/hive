package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Nothing shown may be out of date (hivecommons/hive#27710).
//
// A row's outcome is computed from facts read at different times: the
// enumeration's listing of open items, a webhook re-read that patched one
// item, the head's CI and review readings, the claim ledger. Each carries
// when it was observed, and each kind has a named maximum age
// (dashboard.stage_tracker.freshness.open_state_m,
// dashboard.stage_tracker.freshness.ci_state_m,
// dashboard.stage_tracker.freshness.review_state_m and
// dashboard.stage_tracker.freshness.claim_state_m; defaults 15, 10, 60 and
// 30 minutes, negative never marks that kind). A reading that comes with the
// listing is never limited to less than the time the next one needs to replace
// it (stageTrackerListingFloor).
// A fact past its limit that this build could not re-read — a rate-limited
// cycle, a refused webhook read — leaves the row not current. The lit chevron
// reads "<Stage> · checking" and the row offers no buttons or decision because
// the question could rely on information that is no longer true.
//
// After a restart no row of the snapshot restored from disk is current until
// this process has read it, and none offers anything. That is one fact about
// the board, so it is said once (StageTrackerResponse.Restart) and not as a
// "checking" word on every row (hivecommons/hive#27873). The page shows such a
// row as the previous process last showed it while the facts of that row are
// within these limits (stage_tracker_saved_board.go).
//
// The same layer drops a listed pull request a fresher record already
// terminalled: the merged ledger is durable, so a pull request merged after
// the snapshot's knowledge of it is dropped at the first cheap state check
// instead of waiting for the first full enumeration — the closed item the
// owner saw still listed sixteen minutes after it closed, across a restart.

// The consistency rules of this layer (StageTrackerConsistency.ByRule),
// counted and expected to be zero beside wait-deadline-in-the-past
// (hivecommons/hive#27691).
const (
	// conflictRuleRowStaleFact: a row was built from a fact past its named
	// maximum age that this build could not re-read.
	conflictRuleRowStaleFact = "row-built-from-stale-fact"
	// conflictRuleClosedStillListed: a pull request the merged ledger reports
	// merged after the snapshot's knowledge of it was still listed as open
	// work. Dropped at once.
	conflictRuleClosedStillListed = "closed-item-still-listed"
	// conflictRuleAskOnStaleRow: a row built from a fact past its limit was
	// about to ask a person for a decision. The ask is withdrawn.
	conflictRuleAskOnStaleRow = "ask-on-stale-row"
)

// The fact kinds, as the row's not-current reason names them.
const (
	freshnessKindOpen   = "open-state"
	freshnessKindCI     = "ci-state"
	freshnessKindReview = "review-state"
	freshnessKindClaim  = "claim-state"
)

// freshnessKinds is every fact kind, in the order they are judged.
var freshnessKinds = []string{freshnessKindOpen, freshnessKindCI, freshnessKindReview, freshnessKindClaim}

// simpleWhyChecking is the one sentence a not-current row carries.
const simpleWhyChecking = "The hive is reading this row's facts again"

// simpleWhyUnread is the hover of a row not read since the hive restarted.
const simpleWhyUnread = "As it was before the hive restarted. The hive is reading the board again."

// The bounds of stageTrackerListingFloor.
const (
	// stageTrackerListingRun is how long a listing may take from its start
	// until the board shows it.
	stageTrackerListingRun = 15 * time.Minute
	// stageTrackerListingPaceMax caps the measured pace, so a wedged governor
	// loop does not keep old readings current for hours.
	stageTrackerListingPaceMax = 30 * time.Minute
)

// stageTrackerListingFloor is the least age at which a reading that came with
// the listing is out of date, whatever its named limit; zero when the loop's
// pace is unknown. The age runs from the start of a listing. The next one
// starts when its interval has passed and the running cycle has ended, and
// takes minutes more to reach the board. A limit inside that time marked every
// row no webhook had touched for some minutes of each listing
// (hivecommons/hive#27873).
func stageTrackerListingFloor(loop EvalLoopStatus, now time.Time) time.Duration {
	measured := loop.ListingGap
	if !loop.ListingStartedAt.IsZero() {
		// The cycle that is running may already be longer than the last one.
		measured = max(measured, now.Sub(loop.ListingStartedAt))
	}
	pace := max(time.Duration(loop.IntervalS)*time.Second, min(measured, stageTrackerListingPaceMax))
	if pace <= 0 {
		return 0
	}
	return pace + stageTrackerListingRun
}

// StageTrackerRestart is set while the board shows the snapshot this process
// restored from disk: the one notice that takes the place of a word per row.
type StageTrackerRestart struct {
	// At is when this process restored the snapshot.
	At time.Time `json:"at"`
	// Unread is how many rows it has not read again yet.
	Unread int `json:"unread"`
}

// trackerFreshness is the freshness context of one build: when each fact was
// observed and how old each kind may be.
type trackerFreshness struct {
	now time.Time
	// listedAt is when the enumeration behind the item lists ran
	// (StatusPayload.ListedAt); the open state, labels and head of every row
	// no webhook re-read patched were read then.
	listedAt time.Time
	// restoredAt is non-zero while the published snapshot is the one this
	// process restored from disk (StatusPayload.RestartRefresh): nothing in
	// it has been verified by this process.
	restoredAt time.Time
	// patchedAt is when a webhook re-read last patched one item, keyed by
	// github.ItemPatchKey; a row with a patch was read from GitHub then.
	patchedAt map[string]time.Time
	// limits are the named maximum ages per fact kind
	// (dashboard.stage_tracker.freshness); a zero limit never marks that
	// kind stale.
	limits trackerFreshnessLimits
	// listingFloor is stageTrackerListingFloor for this build.
	listingFloor time.Duration
}

// trackerFreshnessLimits is dashboard.stage_tracker.freshness as durations;
// zero disables that kind.
type trackerFreshnessLimits struct {
	openState, ciState, reviewState, claimState time.Duration
}

// stageTrackerFreshnessOf reads the freshness context of one build: the
// snapshot's own timestamps plus the webhook re-reads this process applied.
func (s *Server) stageTrackerFreshnessOf(status *StatusPayload, now time.Time) trackerFreshness {
	var cfg *config.Config
	if s != nil && s.deps != nil {
		cfg = s.deps.Config
	}
	f := trackerFreshness{now: now, patchedAt: map[string]time.Time{}, limits: stageTrackerFreshnessLimitsFor(cfg)}
	if status != nil {
		f.listedAt = status.ListedAt
		if rr := status.RestartRefresh; rr != nil {
			if at, err := time.Parse(time.RFC3339, rr.RestoredAt); err == nil {
				f.restoredAt = at
			}
		}
	}
	if s != nil {
		if s.deps != nil && s.deps.EvalLoop != nil {
			f.listingFloor = stageTrackerListingFloor(s.deps.EvalLoop(), now)
		}
		s.statusMu.RLock()
		for key, entry := range s.webhookPatches {
			f.patchedAt[key] = entry.appliedAt
		}
		s.statusMu.RUnlock()
	}
	return f
}

// patchKey is the webhook-patch key of an item; the patch store keys the
// repo the way the snapshot's item lists do (bare or owner-qualified), so
// both spellings are looked up.
func (f trackerFreshness) patchKey(repo string, number int, isPR bool) (string, bool) {
	key := github.ItemPatchKey(repo, number, isPR)
	if _, ok := f.patchedAt[key]; ok {
		return key, true
	}
	if _, name, qualified := strings.Cut(repo, "/"); qualified {
		if bare := github.ItemPatchKey(name, number, isPR); bare != key {
			if _, ok := f.patchedAt[bare]; ok {
				return bare, true
			}
		}
	}
	return "", false
}

// observedAt is when the row's open state, labels and head were last read
// from GitHub: the later of the webhook re-read that patched the item and the
// enumeration's listing. A patch is remembered past the listings that follow
// it, and the row's age must not run from the older reading
// (hivecommons/hive#27873). Zero when neither says.
func (f trackerFreshness) observedAt(repo string, number int, isPR bool) time.Time {
	if key, ok := f.patchKey(repo, number, isPR); ok && f.patchedAt[key].After(f.listedAt) {
		return f.patchedAt[key]
	}
	return f.listedAt
}

// verifiedAfter reports whether one of the row's own facts was observed
// after at: a webhook re-read of the item, a CI / review / code reading on
// the head, or a live holder this process has seen.
func (f trackerFreshness) verifiedAfter(it StageTrackerItem, at time.Time) bool {
	if at.IsZero() {
		return false
	}
	if observed := f.observedAt(it.Repo, it.Number, it.Kind == "pr"); observed.After(at) {
		return true
	}
	for _, a := range []*StageTrackerActivity{it.CIActivity, it.ReviewActivity, it.CodeActivity} {
		if a != nil && a.ObservedAt != nil && a.ObservedAt.After(at) {
			return true
		}
	}
	return it.LiveHolder != nil
}

// reliedOnFacts is the kinds of fact the row's outcome relies on that can
// silently go out of date: a reading that claims something in motion. Every
// row relies on the open-state reading that lists it — the enumeration
// re-reads it each cycle. A settled fact (a review that finished, a check
// that concluded) is pinned by the head it was observed on and by the
// webhook stream, and never marks the row; only a reading that says a
// process is still running (CI in motion, a review owed, a claim being
// worked) can be stale when nothing has re-observed it — the same doctrine
// as the CI re-list guard (github.CIActivityClaimsMotion).
func reliedOnFacts(it StageTrackerItem) map[string]bool {
	kinds := map[string]bool{freshnessKindOpen: true}
	s := it.Simple
	worked := it.CodeActivity != nil && slices.Contains(simpleCodeWorked, it.CodeActivity.State)
	if it.Kind != "pr" {
		if (s != nil && s.Stage == simpleStageClaimed && worked) || (it.Work != nil && it.Work.Active) {
			kinds[freshnessKindClaim] = true
		}
		return kinds
	}
	if s == nil {
		return kinds
	}
	if s.Stage == simpleStageCI || s.Fact == simpleFactRerunning || it.ciChecking {
		kinds[freshnessKindCI] = true
	}
	if it.ReviewActivity != nil && slices.Contains(simpleReviewOwed, it.ReviewActivity.State) {
		kinds[freshnessKindReview] = true
	}
	if worked || (it.Work != nil && it.Work.Active) {
		kinds[freshnessKindClaim] = true
	}
	return kinds
}

// observedAtOfKind is when one relied-on fact kind was observed. A track
// that says nothing was read with the item itself (withItem), as the open
// state always is, so only the next listing or webhook re-read of the item
// renews it; a live holder is this process's own reading, always current.
func (f trackerFreshness) observedAtOfKind(it StageTrackerItem, kind string) (at time.Time, withItem bool) {
	var track *StageTrackerActivity
	switch kind {
	case freshnessKindOpen:
	case freshnessKindCI:
		track = it.CIActivity
	case freshnessKindReview:
		track = it.ReviewActivity
	case freshnessKindClaim:
		if it.LiveHolder != nil {
			return f.now, false
		}
		track = it.CodeActivity
	default:
		return time.Time{}, false
	}
	if track != nil && track.ObservedAt != nil && !track.ObservedAt.IsZero() {
		return *track.ObservedAt, false
	}
	return f.observedAt(it.Repo, it.Number, it.Kind == "pr"), true
}

// limitOfKind is the named maximum age of one fact kind.
func (f trackerFreshness) limitOfKind(kind string) time.Duration {
	switch kind {
	case freshnessKindOpen:
		return f.limits.openState
	case freshnessKindCI:
		return f.limits.ciState
	case freshnessKindReview:
		return f.limits.reviewState
	case freshnessKindClaim:
		return f.limits.claimState
	}
	return 0
}

// staleFact is the first relied-on fact past its limit; "" when every
// relied-on fact is within its limit or carries no observation time to
// judge. The fact kinds are read in a fixed order so the reason is stable.
func (f trackerFreshness) staleFact(it StageTrackerItem) (string, time.Time) {
	for _, kind := range freshnessKinds {
		if !reliedOnFacts(it)[kind] {
			continue
		}
		limit := f.limitOfKind(kind)
		if limit <= 0 {
			continue
		}
		at, withItem := f.observedAtOfKind(it, kind)
		if withItem {
			// The next listing re-reads it, so that is what it waits for. A
			// CI, review or claim reading of its own keeps its named limit.
			limit = max(limit, f.listingFloor)
		}
		if !at.IsZero() && f.now.Sub(at) > limit {
			return kind, at
		}
	}
	return "", time.Time{}
}

// checkingKind is the fact that leaves a row not current: the first
// relied-on fact past its limit, or the restored snapshot's open state when
// the row is one this process restored from disk and has not verified since.
func (f trackerFreshness) checkingKind(it StageTrackerItem) (string, time.Time) {
	if kind, at := f.staleFact(it); kind != "" {
		return kind, at
	}
	if !f.restoredAt.IsZero() && !f.verifiedAfter(it, f.restoredAt) {
		// The post-restart window: the snapshot is a previous process's
		// read, served until the first enumeration replaces it.
		return freshnessKindOpen, f.observedAt(it.Repo, it.Number, it.Kind == "pr")
	}
	return "", time.Time{}
}

// shownByReadPRs is, by index in items, the issues this process has not read
// since it restarted whose row may still show a status: the row is drawn from
// the issue's open pull requests, this process has read every one of them, and
// the issue's own facts are within their limits. Check webhooks renew the pull
// request only, so without this the row stayed empty until the first listing
// (hivecommons/hive#28250). An issue with a question of its own is left out:
// nothing is asked about an issue that was not read.
func (f trackerFreshness) shownByReadPRs(items []StageTrackerItem) map[int]bool {
	shown := map[int]bool{}
	if f.restoredAt.IsZero() {
		return shown
	}
	read := map[string]bool{}
	for _, it := range items {
		if it.Kind == "pr" && it.Simple != nil {
			kind, _ := f.checkingKind(it)
			read[stageTrackerItemKey(it.Repo, it.Number)] = kind == ""
		}
	}
	for i, it := range items {
		if it.Kind != "issue" || it.Simple == nil || it.Simple.NeedsDecision {
			continue
		}
		if kind, _ := f.staleFact(it); kind != "" {
			continue
		}
		open, unread := 0, false
		for _, lp := range it.LinkedPRs {
			if !stageTrackerHumanGateOpenLinkedPR(lp) {
				continue
			}
			open++
			drawnElsewhere := lp.DrawnUnder != 0 && lp.DrawnUnder != it.Number
			unread = unread || drawnElsewhere || !read[stageTrackerItemKey(it.Repo, lp.Number)]
		}
		shown[i] = open > 0 && !unread
	}
	return shown
}

// stageTrackerMarkChecking sets the chevron to "<Stage> · checking" and
// clears the decision and its buttons. It reports whether
// the row was about to ask (conflictRuleAskOnStaleRow).
func stageTrackerMarkChecking(it *StageTrackerItem) bool {
	s := it.Simple
	if s == nil {
		return false
	}
	asked := s.NeedsDecision
	s.Checking = true
	s.Fact = simpleFactChecking
	s.NeedsDecision, s.Approve, s.SendBack, s.WaitsFor, s.Security = false, "", false, "", false
	s.Answer, s.Actions, s.Wait, s.WaitUntil, s.WaitOverdue = "", nil, "", nil, false
	s.Why, s.WhyFull = simpleWhyChecking, ""
	return asked
}

// The settled blockers a not-current pull request row says instead of
// "checking" (hivecommons/hive#28997).
const (
	simpleWhyConflictsNoChecks = "It conflicts with its base branch, so its checks do not run until it is rebased."
	simpleWhyRedOnHead         = "A check failed on its current head."
)

// stageTrackerCheckingStuckAfter is how long a row may read "checking" before
// it reads stuck: the hive could not read it again in that time, and nothing
// on the row says when it will (hivecommons/hive#28997).
const stageTrackerCheckingStuckAfter = 2 * time.Hour

// stageTrackerSettledBlocker is what stands in a pull request's way that no
// stale reading can change: "conflicts" when it conflicts with its base, "red"
// when a check on its current head failed; "" otherwise. A stale open-state
// reading is the one the conflict and the head were read with, so it settles
// nothing.
func stageTrackerSettledBlocker(it StageTrackerItem, kind string) string {
	if it.Kind != "pr" || kind == freshnessKindOpen || it.Simple == nil || stageTrackerIsDraft(it) {
		return ""
	}
	if stageTrackerBaseConflict(it) || it.ConflictsWithBase {
		return simpleFactConflicts
	}
	if stageTrackerListingRed(it) || stageTrackerHumanGateOnHead(it.CIActivity, it.Head) && stageTrackerActivityRed(*it.CIActivity) {
		return simpleFactRed
	}
	return ""
}

// stageTrackerMarkBlocked makes a not-current pull request row say what blocks
// it: "PR in progress" with the blocker as its fact, so the row's word names
// it and who acts. Like a checking row it offers no decision. It reports
// whether the row was about to ask.
func stageTrackerMarkBlocked(it *StageTrackerItem, blocker string) bool {
	s := it.Simple
	asked := s.NeedsDecision
	s.Stage, s.Fact = simpleStagePR, blocker
	s.NeedsDecision, s.Approve, s.SendBack, s.WaitsFor, s.Security = false, "", false, "", false
	s.Answer, s.Actions, s.Wait, s.WaitUntil, s.WaitOverdue = "", nil, "", nil, false
	s.Why, s.WhyFull = simpleWhyRedOnHead, ""
	if blocker == simpleFactConflicts {
		s.Why = simpleWhyConflictsNoChecks
	}
	return asked
}

// stageTrackerFreshnessKindWords names a fact kind in a stuck row's line.
var stageTrackerFreshnessKindWords = map[string]string{
	freshnessKindOpen:   "state on GitHub",
	freshnessKindCI:     "checks",
	freshnessKindReview: "review",
	freshnessKindClaim:  "claim",
}

// stageTrackerSayStuckChecking turns a row that has read "checking" for longer
// than stageTrackerCheckingStuckAfter into a stuck one: the hive could not read
// it again, and the row says so instead of waiting without end
// (hivecommons/hive#28997). It runs after the one rule, which gives checking
// rows no outcome, and before the words are settled. A row restored after a
// restart is left to the restart notice.
func stageTrackerSayStuckChecking(resp *StageTrackerResponse) {
	if !resp.freshness.restoredAt.IsZero() {
		return
	}
	now := resp.freshness.now
	if now.IsZero() {
		now = time.Now()
	}
	for i := range resp.Items {
		it := &resp.Items[i]
		s := it.Simple
		if s == nil || !s.Checking || s.checkingSince.IsZero() || now.Sub(s.checkingSince) <= stageTrackerCheckingStuckAfter {
			continue
		}
		what := stageTrackerFreshnessKindWords[s.checkingOn]
		if what == "" {
			what = "facts"
		}
		stuck := askpolicy.Stuck{Obstacle: "the hive has not read this row's " + what + " again for " + mergeTrainShortDuration(now.Sub(s.checkingSince)), Tried: []string{}}
		s.Checking, s.Fact = false, simpleFactStuckHive
		s.Why, s.WhyFull, s.NoDelegate = stuck.Line(), "", true
		s.Outcome = &StageTrackerOutcome{State: string(askpolicy.StateStuck), Line: stuck.Line(), Tried: stuck.Tried}
	}
}

// stageTrackerApplyFreshness marks the rows whose relied-on facts are past
// their named maximum age, or that the restored post-restart snapshot lists
// without this process having verified them (shownByReadPRs names the
// exception), and returns, per item index, the rules they broke. It runs after the rows are resolved and before the
// one rule has its final word, so nothing downstream offers a decision on a
// not-current row. In the restored window a row not read yet broke no rule:
// the restart is why, and resp.Restart says so.
func stageTrackerApplyFreshness(resp *StageTrackerResponse) map[int][]string {
	f := resp.freshness
	if f.now.IsZero() {
		f.now = time.Now()
	}
	broke := map[int][]string{}
	shown := f.shownByReadPRs(resp.Items)
	for i := range resp.Items {
		it := &resp.Items[i]
		if it.Simple == nil {
			continue
		}
		kind, at := f.checkingKind(*it)
		if kind == "" || shown[i] {
			continue
		}
		var asked bool
		if blocker := stageTrackerSettledBlocker(*it, kind); blocker != "" {
			// A conflict or a red check on the head is settled: no stale
			// reading of a check still running changes it, and nothing runs
			// on a branch that cannot merge (hivecommons/hive#28997).
			asked = stageTrackerMarkBlocked(it, blocker)
		} else {
			asked = stageTrackerMarkChecking(it)
			if f.restoredAt.IsZero() {
				it.Simple.checkingSince, it.Simple.checkingOn = at, kind
			}
		}
		if !f.restoredAt.IsZero() {
			continue
		}
		if asked {
			broke[i] = append(broke[i], conflictRuleAskOnStaleRow)
		}
		broke[i] = append(broke[i], conflictRuleRowStaleFact)
	}
	return broke
}

// stageTrackerSayRestart turns the "checking" word of the rows still unread
// after a restart into the one notice (resp.Restart). It runs last: until then
// Checking keeps every pass from offering a decision on them, and they still
// offer none.
func stageTrackerSayRestart(resp *StageTrackerResponse) {
	if resp.freshness.restoredAt.IsZero() {
		return
	}
	resp.Restart = &StageTrackerRestart{At: resp.freshness.restoredAt}
	for i := range resp.Items {
		if row := resp.Items[i].Simple; row != nil && row.Checking {
			row.Checking, row.Unread, row.Fact, row.Why = false, true, "", simpleWhyUnread
		}
	}
	for _, i := range stageTrackerRowIndices(resp.Items) {
		if row := resp.Items[i].Simple; row != nil && row.Unread {
			resp.Restart.Unread++
		}
	}
}

// stageTrackerDropClosedRows removes the listed pull requests the merged
// ledger reports merged after the snapshot's knowledge of them and
// records them in resp.droppedClosed (conflictRuleClosedStillListed, one per
// row). It runs before the build counts or links anything. The
// ledger is durable, so this is the cheap state check that drops a row a
// restart would otherwise serve until the first full enumeration. A row
// whose knowledge time is unknown is left to the webhook path and the
// closed sweep — a snapshot that does not say when it listed an item does
// not say the ledger's merge is newer — and a webhook re-read newer than
// the merge is a reopen GitHub has since reported, which stays.
func (s *Server) stageTrackerDropClosedRows(resp *StageTrackerResponse) {
	f := resp.freshness
	ledger := s.mergedLedger()
	if ledger == nil || len(resp.Items) == 0 {
		return
	}
	qualify := s.mergedRepoQualifier()
	kept := resp.Items[:0]
	dropped := map[string]bool{}
	for _, it := range resp.Items {
		if it.Kind == "pr" && it.Number > 0 {
			known := f.observedAt(it.Repo, it.Number, true)
			if !known.IsZero() {
				if entry, ok := ledger.Entry(qualify(it.Repo), it.Number); ok && entry.MergedAt.After(known) {
					dropped[stageTrackerItemKey(it.Repo, it.Number)] = true
					continue
				}
			}
		}
		kept = append(kept, it)
	}
	resp.Items, resp.droppedClosed = kept, dropped
}

// stageTrackerItemKey keys one item, whatever the case of its repository.
func stageTrackerItemKey(repo string, number int) string {
	return strings.ToLower(repo) + "#" + strconv.Itoa(number)
}

// stageTrackerAsksUnderChecking is the pull requests, by index in items, whose
// question has no row to be drawn on while the hive is checking: the pull
// request is nested, and the one issue row that speaks for it reads
// "checking". The question comes back with the row. Two or more issues on one
// pull request are drawn under a heading that is the pull request's own state,
// so its question stays.
func stageTrackerAsksUnderChecking(items []StageTrackerItem) map[int]bool {
	drawn := map[int]bool{}
	riders := map[string][]*StageTrackerItem{}
	for _, i := range stageTrackerRowIndices(items) {
		drawn[i] = true
		if it := &items[i]; it.Kind == "issue" && it.Simple != nil && it.Simple.PR != 0 {
			key := stageTrackerItemKey(it.Repo, it.Simple.PR)
			riders[key] = append(riders[key], it)
		}
	}
	out := map[int]bool{}
	for i := range items {
		pr := &items[i]
		if pr.Kind != "pr" || drawn[i] || pr.Simple == nil || !pr.Simple.NeedsDecision {
			continue
		}
		if on := riders[stageTrackerItemKey(pr.Repo, pr.Number)]; len(on) > 0 && len(on) < stageTrackerPRGroupMin && on[0].Simple.Checking {
			out[i] = true
		}
	}
	return out
}

// stageTrackerFreshnessLimitsFor is the effective limits for a server. The
// config methods are nil-safe: a server with no configuration (a test
// server) reads the defaults.
func stageTrackerFreshnessLimitsFor(cfg *config.Config) trackerFreshnessLimits {
	return trackerFreshnessLimits{
		openState:   cfg.StageTrackerFreshnessOpenState(),
		ciState:     cfg.StageTrackerFreshnessCIState(),
		reviewState: cfg.StageTrackerFreshnessReviewState(),
		claimState:  cfg.StageTrackerFreshnessClaimState(),
	}
}
