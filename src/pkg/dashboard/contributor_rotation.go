package dashboard

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// Contributor round-robin (hivecommons/hive#26265).
//
// New work used to go to whichever worker asked first. Both hand-out paths are
// pulls (a relay's `ready`, a lane worker's claim), so the contributor with
// the most workers asked most often and took nearly all of it: measured live
// (2026-12-22), one login's 50 scanner workers were busy while a second
// login's 2 scanners sat idle for hours.
//
// This file is the turn-keeper both paths ask. It decides WHO gets an item,
// never WHICH item is next: callers walk their own priority order and ask
// about each item in that order, so the items are dealt to the contributors
// in turn, highest priority first.
//
//   - The unit of rotation is the contributor (GitHub login), per role lane.
//     A login with 50 workers and a login with 2 are two contributors.
//   - A contributor is "waiting" while one of its workers asked for work
//     within the turn bound, passed every worker-level gate (role grant, tier
//     limits, holds) and was given nothing. Nothing else makes a contributor
//     count: a login with no idle eligible worker never holds a turn.
//   - When a worker asks about an item and a waiting contributor was served
//     less recently than the asker's, the item is that contributor's turn: it
//     is RESERVED for it, the turn is spent, and the asker goes on to its next
//     candidate. A contributor is reserved at most one item per idle worker,
//     so nobody is ever kept from the rest of the queue.
//   - A reservation is bounded twice. It is released at once when a worker of
//     that contributor asks and takes nothing (it declined what it could
//     see), and it lapses at the turn bound whoever is waiting. Either way
//     the turn passed on and the item is anybody's.
//   - An urgent item (one the hive's shared priority rank puts ahead of every
//     ordinary item) is never reserved: the first eligible worker takes it.
//   - Continuity: rework on a PR is kept for the contributor who opened it or
//     last worked it, for the continuity window from the moment it came back
//     and only while that contributor is waiting. That contributor takes it
//     without spending a turn. After the window it is shared like new work.
//
// Durable state is small: per lane, the hand-out sequence, each contributor's
// place in it and counts, and who last worked each PR. It is written beside
// the lane claim ledger and read back at start, so a restart resumes the
// rotation where it stopped. Who is waiting and what is reserved is not
// stored: every idle worker says so again on its next ask, and a reservation
// is rebuilt by the next ask about the item.

// Filter and withheld-reason names. They ride task_unavailable.filtered on the
// relay path and withheld_reason on the lane claim answer.
const (
	// rotationWithheldTurn: the item is reserved for another contributor,
	// whose turn it is.
	rotationWithheldTurn = "contributor_turn"
	// rotationWithheldContinuity: the rework is still kept for the contributor
	// who opened the PR or last worked it.
	rotationWithheldContinuity = "contributor_continuity"
	// rotationWithheldModel: the item is reserved for a worker on a model
	// hub.contribute_model_preference puts ahead of the asker's.
	rotationWithheldModel = "model_preference"
)

const (
	// rotationLastWorkedRetention is how long "who last worked this PR" is
	// kept for the continuity preference.
	rotationLastWorkedRetention = 14 * 24 * time.Hour
	// rotationActiveBounds is how many turn bounds after the last hand-out a
	// lane still counts as active (see Active).
	rotationActiveBounds = 10
	// rotationPreferenceRest is how long an item a preferred worker left
	// untaken is not reserved for a preferred model again, so a worker that
	// cannot take it never keeps it from the others.
	rotationPreferenceRest = 10 * time.Minute
	// rotationStateVersion is the on-disk shape's version.
	rotationStateVersion = 1
	// rotationStateFileName is the state file, in the contributors data
	// directory beside the lane claim ledger.
	rotationStateFileName = "contributor-rotation.json"
)

// rotationSettings are the two named bounds, read from the live config on
// every decision so a hive.yaml reload applies without a restart.
type rotationSettings struct {
	// TurnPassAfter is contribute.round_robin_turn_pass_after.
	TurnPassAfter time.Duration
	// ContinuityWindow is contribute.round_robin_continuity_window.
	ContinuityWindow time.Duration
	// ModelPreference is hub.contribute_model_preference; empty = off.
	ModelPreference []string
	// PreferenceOnly: the round-robin is off, so only the model preference
	// reserves an item. There is no turn among equals and no continuity.
	PreferenceOnly bool
	// AskerRank is the asking worker's place in ModelPreference
	// (config.ModelPreferenceRank); 0 is the most preferred.
	AskerRank int
}

// rotationItem is one piece of work a caller asks about.
type rotationItem struct {
	// Key is the item's canonical key (owner/repo#number).
	Key string
	// Repo is the canonical repository.
	Repo string
	// Source is the lane source: clankerLaneSourceIssue for an issue,
	// rotationSourceRework for a PR.
	Source string
	// Urgent marks an item the hive's priority rank puts ahead of every
	// ordinary item. It is never kept for a turn: the first eligible worker
	// takes it, and the hand-out still counts as that contributor's turn.
	Urgent bool
	// Preferred are the contributors continuity favours for a PR: its author
	// and whoever worked it last. Empty for an issue.
	Preferred []string
	// Since is when the PR came back for rework: the start of the continuity
	// window. Zero means no window.
	Since time.Time
	// OtherRoles are the other roles whose waiting workers could take the
	// item too, for the model preference. Empty for a review.
	OtherRoles []string
	// OtherWorkers names the workers of OtherRoles that could push to the
	// pull request; the item is kept for no other. nil (an issue) = any.
	OtherWorkers map[string]bool
}

// rotationAsk is one worker saying "I am idle and eligible; give me work".
type rotationAsk struct {
	Role   string
	Worker string
	Login  string
	// Sources are the lane sources the worker takes; nil means all of them.
	Sources []string
	// Repo reports whether the worker may be handed work in a repository;
	// nil means every repository.
	Repo func(repo string) bool
	// Polls marks a worker that lists and then claims (a lane worker): the
	// hive never learns that it took nothing, so each new ask says it took
	// none of what was reserved for its contributor before its previous ask.
	Polls bool
	// Rank is the worker's place in the model preference, Model what it runs.
	Rank  int
	Model string
}

// rotationVerdict is the answer for one (asker, item).
type rotationVerdict struct {
	// Withheld: the item is reserved for another contributor.
	Withheld bool
	// Reason is rotationWithheldTurn or rotationWithheldContinuity.
	Reason string
	// For is the contributor the item is reserved for.
	For string
	// Until is when the reservation lapses at the latest.
	Until time.Time
	// Continuity: the asker takes the item as the PR's own contributor,
	// without spending a turn.
	Continuity bool
}

// rotationReservation is one item kept for one contributor. Not stored.
type rotationReservation struct {
	item rotationItem
	// login is the contributor it is kept for; at and until bound it.
	login     string
	at, until time.Time
	// continuity marks a PR kept for its own contributor (no turn spent);
	// windowEnd is when that preference ends for the item.
	continuity bool
	windowEnd  time.Time
	// rank is the preference rank of the waiting worker it is kept for;
	// preferred marks one that kept the item from a less preferred asker.
	rank      int
	preferred bool
	// spent and prevServed are the turn the reservation spent: the sequence
	// number it gave the contributor and the one it replaced.
	spent, prevServed uint64
}

// rotationGrant undoes one Grant whose hand-out did not reach the worker.
type rotationGrant struct {
	role, login, worker, itemKey string
	continuity                   bool
	// assigned is the sequence number the grant gave the contributor (0
	// when the turn had been spent by a reservation); prevServed is the one
	// it replaced.
	assigned, prevServed uint64
	prevLastGivenAt      time.Time
	prevWorked           rotationWorked
	hadWorked            bool
	stamp                *rotationWorker
	// consumed is the reservation of the granted item; released is another
	// item's reservation the grant gave up, under releasedKey.
	consumed, released *rotationReservation
	releasedKey        string
	// dropped are the keeps other roles held on the granted item, keyed by
	// role, that the grant ended; Undo puts back the ones still worth
	// keeping when the hand-out does not reach the worker.
	dropped map[string]*rotationReservation
	valid   bool
}

// rotationContributor is one contributor's durable place in a lane's rotation.
type rotationContributor struct {
	// Served is the hand-out sequence number of the contributor's last turn;
	// the lowest among the waiting contributors is next.
	Served uint64 `json:"served"`
	// Given counts new items handed to the contributor in turn.
	Given int `json:"given"`
	// Continued counts rework handed to it as the PR's own contributor.
	Continued int `json:"continued,omitempty"`
	// Passed counts turns it did not take: a reserved item it declined, or
	// one that lapsed at the turn bound.
	Passed      int       `json:"passed,omitempty"`
	LastGivenAt time.Time `json:"last_given_at,omitzero"`
}

// rotationWorked records who last worked a PR.
type rotationWorked struct {
	Login string    `json:"login"`
	At    time.Time `json:"at"`
}

// rotationWorker is one waiting worker. Not stored.
type rotationWorker struct {
	login   string
	at      time.Time
	sources map[string]bool
	repo    func(string) bool
	rank    int
	model   string
}

func (w *rotationWorker) covers(item rotationItem) bool {
	if w.sources != nil && !w.sources[item.Source] {
		return false
	}
	return w.repo == nil || w.repo(item.Repo)
}

// rotationLane is one role lane's rotation.
type rotationLane struct {
	Seq          uint64                          `json:"seq"`
	Contributors map[string]*rotationContributor `json:"contributors"`
	LastWorked   map[string]rotationWorked       `json:"last_worked,omitempty"`

	workers  map[string]*rotationWorker
	reserved map[string]*rotationReservation
	// continuityDone holds PRs whose own contributor declined them or let the
	// reservation lapse, until the continuity window ends: the preference was
	// offered once and is not offered again.
	continuityDone map[string]time.Time
	// preferenceDone holds items a preferred worker left untaken, until
	// rotationPreferenceRest is over.
	preferenceDone map[string]time.Time
}

// rotationFile is the on-disk state.
type rotationFile struct {
	Version int                      `json:"version"`
	Lanes   map[string]*rotationLane `json:"lanes"`
}

// contributorRotation is the per-server turn-keeper.
type contributorRotation struct {
	mu    sync.Mutex
	lanes map[string]*rotationLane
	// recent is the last hand-outs made while a model preference was set,
	// oldest first; in memory only.
	recent []modelPreferenceHandOut
	// path is the state file; "" keeps the rotation in memory only.
	path string
}

// newContributorRotation builds a rotation backed by path ("" = memory only)
// and reads back what a previous run stored. A missing or unreadable file is
// an empty rotation: the worst case is one round in which the order starts
// over.
func newContributorRotation(path string) *contributorRotation {
	r := &contributorRotation{lanes: map[string]*rotationLane{}, path: path}
	if path == "" {
		return r
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return r
	}
	var f rotationFile
	if json.Unmarshal(raw, &f) != nil || f.Version != rotationStateVersion {
		return r
	}
	for role, lane := range f.Lanes {
		if lane == nil {
			continue
		}
		if lane.Contributors == nil {
			lane.Contributors = map[string]*rotationContributor{}
		}
		for login, c := range lane.Contributors {
			if c == nil {
				delete(lane.Contributors, login)
			}
		}
		r.lanes[role] = lane
	}
	return r
}

func rotationLogin(login string) string {
	return strings.ToLower(strings.TrimSpace(login))
}

func (r *contributorRotation) laneLocked(role string) *rotationLane {
	lane := r.lanes[role]
	if lane == nil {
		lane = &rotationLane{}
		r.lanes[role] = lane
	}
	if lane.Contributors == nil {
		lane.Contributors = map[string]*rotationContributor{}
	}
	if lane.workers == nil {
		lane.workers = map[string]*rotationWorker{}
	}
	if lane.reserved == nil {
		lane.reserved = map[string]*rotationReservation{}
	}
	if lane.continuityDone == nil {
		lane.continuityDone = map[string]time.Time{}
	}
	if lane.preferenceDone == nil {
		lane.preferenceDone = map[string]time.Time{}
	}
	return lane
}

func (l *rotationLane) served(login string) uint64 {
	if c := l.Contributors[login]; c != nil {
		return c.Served
	}
	return 0
}

func (l *rotationLane) contributor(login string) *rotationContributor {
	c := l.Contributors[login]
	if c == nil {
		c = &rotationContributor{}
		l.Contributors[login] = c
	}
	return c
}

// releaseLocked ends a reservation its contributor did not take: the turn
// passed on, and a PR's continuity preference is not offered a second time.
func (l *rotationLane) releaseLocked(key string, res *rotationReservation) {
	delete(l.reserved, key)
	l.contributor(res.login).Passed++
	if res.continuity {
		l.continuityDone[key] = res.windowEnd
	}
	if res.preferred {
		l.preferenceDone[key] = res.at.Add(rotationPreferenceRest)
	}
}

// Unkeep ends what every role keeps of an item that cannot be handed to
// anybody now, gives those turns back, and forgets that a preferred model left
// it untaken: it was never on offer.
func (r *contributorRotation) Unkeep(key string) {
	if r == nil || key == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, lane := range r.lanes {
		delete(lane.preferenceDone, key)
		res := lane.reserved[key]
		if res == nil {
			continue
		}
		delete(lane.reserved, key)
		if c := lane.contributor(res.login); res.spent != 0 && c.Served == res.spent {
			c.Served = res.prevServed
			r.changedLocked()
		}
	}
}

// expireLocked drops workers that have not asked within the bound, lapses the
// reservations past theirs and forgets finished continuity windows. It
// reports whether durable state changed.
func (l *rotationLane) expireLocked(bound time.Duration, now time.Time) bool {
	for key, w := range l.workers {
		if now.Sub(w.at) > bound {
			delete(l.workers, key)
		}
	}
	changed := false
	for key, res := range l.reserved {
		if !now.Before(res.until) {
			l.releaseLocked(key, res)
			changed = true
		}
	}
	for key, end := range l.continuityDone {
		if !now.Before(end) {
			delete(l.continuityDone, key)
		}
	}
	for key, end := range l.preferenceDone {
		if !now.Before(end) {
			delete(l.preferenceDone, key)
		}
	}
	return changed
}

// declineLocked releases what is reserved for login that a worker saw at or
// before seenAt and could have taken, and reports whether anything was.
func (l *rotationLane) declineLocked(w *rotationWorker, seenAt time.Time) bool {
	changed := false
	for key, res := range l.reserved {
		if res.login == w.login && res.openTo(w.rank) && !res.at.After(seenAt) && w.covers(res.item) {
			l.releaseLocked(key, res)
			changed = true
		}
	}
	return changed
}

// Ask records that a worker is idle, eligible and asking. Call it only after
// the worker-level gates passed, and Forget the worker when one refuses it.
func (r *contributorRotation) Ask(ask rotationAsk, now time.Time) {
	login := rotationLogin(ask.Login)
	if r == nil || login == "" || ask.Worker == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	lane := r.laneLocked(ask.Role)
	w := &rotationWorker{login: login, at: now, repo: ask.Repo, rank: ask.Rank, model: ask.Model}
	if ask.Sources != nil {
		w.sources = map[string]bool{}
		for _, s := range ask.Sources {
			w.sources[s] = true
		}
	}
	if prev := lane.workers[ask.Worker]; ask.Polls && prev != nil && prev.login == login {
		// It listed at prev.at, saw what was reserved for its contributor
		// by then, and is back without having claimed it.
		if lane.declineLocked(w, prev.at) {
			r.changedLocked()
		}
	}
	lane.workers[ask.Worker] = w
}

// Declined records that a worker's ask ended with nothing to take: whatever
// was reserved for its contributor when it asked, it could not or would not
// take, so those turns pass on.
func (r *contributorRotation) Declined(role, worker string) {
	if r == nil || worker == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	lane := r.laneLocked(role)
	if w := lane.workers[worker]; w != nil && lane.declineLocked(w, w.at) {
		r.changedLocked()
	}
}

// Forget drops a worker that is no longer idle and eligible.
func (r *contributorRotation) Forget(role, worker string) {
	if r == nil || worker == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if lane := r.lanes[role]; lane != nil {
		delete(lane.workers, worker)
	}
}

// spareWorkersLocked counts login's waiting workers that could take item and
// are not already spoken for by a reservation: a contributor is reserved at
// most one item per idle worker.
func (l *rotationLane) spareWorkersLocked(login string, item rotationItem, bound time.Duration, now time.Time) int {
	n := 0
	for _, w := range l.workers {
		if w.login == login && now.Sub(w.at) <= bound && w.covers(item) {
			n++
		}
	}
	for _, res := range l.reserved {
		if res.login == login {
			n--
		}
	}
	return n
}

// spareAtRankLocked is spareWorkersLocked for login's workers at one
// preference rank. With no model preference every worker has rank 0 and the
// two agree.
func (l *rotationLane) spareAtRankLocked(login string, rank int, item rotationItem, bound time.Duration, now time.Time) int {
	n := 0
	for _, w := range l.workers {
		if w.login == login && w.rank == rank && now.Sub(w.at) <= bound && w.covers(item) {
			n++
		}
	}
	for _, res := range l.reserved {
		if res.login == login && (res.continuity || res.rank == rank) {
			n--
		}
	}
	return n
}

// openTo reports whether a worker of the reservation's own contributor at rank
// may take the item: any of its workers for continuity, else one on a model at
// least as preferred as the one it is kept for.
func (res *rotationReservation) openTo(rank int) bool {
	return res.continuity || rank <= res.rank
}

func (res *rotationReservation) verdict() rotationVerdict {
	reason := rotationWithheldTurn
	switch {
	case res.continuity:
		reason = rotationWithheldContinuity
	case res.preferred:
		reason = rotationWithheldModel
	}
	return rotationVerdict{Withheld: true, Reason: reason, For: res.login, Until: res.until}
}

// Decide says whether login may take item now. When the item is another
// waiting contributor's turn it reserves the item for that contributor and
// spends the turn; Grant books a hand-out.
func (r *contributorRotation) Decide(role, login string, item rotationItem, cfg rotationSettings, now time.Time) rotationVerdict {
	login = rotationLogin(login)
	if r == nil || login == "" || item.Key == "" {
		return rotationVerdict{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rank := cfg.AskerRank
	if item.Source == rotationSourceReview {
		// The preference is for tasks and rework, not for reviews.
		if cfg.PreferenceOnly {
			return rotationVerdict{}
		}
		rank = 0
	}
	lane := r.laneLocked(role)
	if lane.expireLocked(cfg.TurnPassAfter, now) {
		r.changedLocked()
	}
	res := lane.reserved[item.Key]

	// Continuity: the PR's own contributor first, inside the window.
	if !cfg.PreferenceOnly && len(item.Preferred) > 0 && !item.Since.IsZero() && now.Sub(item.Since) < cfg.ContinuityWindow {
		for _, p := range item.Preferred {
			if rotationLogin(p) == login {
				return rotationVerdict{Continuity: true}
			}
		}
		if _, offered := lane.continuityDone[item.Key]; !offered && res == nil {
			windowEnd := item.Since.Add(cfg.ContinuityWindow)
			for _, p := range item.Preferred {
				p = rotationLogin(p)
				if p == "" || lane.spareWorkersLocked(p, item, cfg.TurnPassAfter, now) <= 0 {
					continue
				}
				until := now.Add(cfg.TurnPassAfter)
				if windowEnd.Before(until) {
					until = windowEnd
				}
				res = &rotationReservation{item: item, login: p, at: now, until: until, continuity: true, windowEnd: windowEnd}
				lane.reserved[item.Key] = res
				break
			}
		}
	}
	if res != nil {
		if res.login == login && res.openTo(rank) {
			return rotationVerdict{Continuity: res.continuity}
		}
		if !res.continuity && rank < res.rank {
			// A more preferred model asks: it goes first. Grant gives the
			// other contributor its turn back.
			return rotationVerdict{}
		}
		if !res.continuity && cfg.PreferenceOnly && rank == res.rank {
			// The round-robin is off: among equally preferred models the
			// first to ask wins, so the kept item is not withheld from them.
			// Grant gives the other contributor its turn back.
			return rotationVerdict{}
		}
		if !res.continuity && rank > res.rank {
			// A less preferred model waited on it, so a lapse must not let
			// a preferred one have the item kept again.
			res.preferred = true
		}
		return res.verdict()
	}
	if item.Urgent {
		return rotationVerdict{}
	}
	if kept := r.keptInOtherRoleLocked(item, rank, cfg.TurnPassAfter, now); kept != nil {
		return kept.verdict()
	}

	// Rotation: a waiting worker on a more preferred model is next, the
	// asker's own contributor included; among equally preferred ones, the
	// waiting contributor served least recently.
	mine := lane.served(login)
	rested := r.preferenceRestsLocked(item.Key, now)
	type waiting struct {
		login string
		rank  int
	}
	seen := map[waiting]bool{}
	next := waiting{}
	for _, w := range lane.workers {
		other := waiting{w.login, w.rank}
		if seen[other] || other.rank > rank {
			continue
		}
		seen[other] = true
		if other.rank < rank {
			if rested {
				continue
			}
		} else if cfg.PreferenceOnly || other.login == login || lane.served(other.login) >= mine {
			continue
		}
		if lane.spareAtRankLocked(other.login, other.rank, item, cfg.TurnPassAfter, now) <= 0 {
			continue
		}
		if next.login == "" || other.rank < next.rank || (other.rank == next.rank &&
			(lane.served(other.login) < lane.served(next.login) ||
				(lane.served(other.login) == lane.served(next.login) && other.login < next.login))) {
			next = other
		}
	}
	// A waiting worker of another role goes first only on a better model than
	// the asker's and than this role's own next: roles share no turns.
	if !rested {
		for _, name := range item.OtherRoles {
			other := r.lanes[name]
			if other == nil {
				continue
			}
			for key, w := range other.workers {
				if item.OtherWorkers != nil && !item.OtherWorkers[key] {
					continue
				}
				if w.rank >= rank || (next.login != "" && (w.rank > next.rank ||
					(w.rank == next.rank && (lane != other || w.login >= next.login)))) {
					continue
				}
				if other.spareAtRankLocked(w.login, w.rank, item, cfg.TurnPassAfter, now) > 0 {
					next, lane = waiting{w.login, w.rank}, other
				}
			}
		}
	}
	if next.login == "" {
		return rotationVerdict{}
	}
	// It is next's turn and this is the item: reserve it, and spend the turn
	// now so the asker, and everyone after it, is dealt the following items.
	c := lane.contributor(next.login)
	res = &rotationReservation{
		item: item, login: next.login, at: now, until: now.Add(cfg.TurnPassAfter), prevServed: c.Served,
		rank: next.rank, preferred: next.rank < rank,
	}
	lane.Seq++
	c.Served = lane.Seq
	res.spent = lane.Seq
	lane.reserved[item.Key] = res
	r.changedLocked()
	return res.verdict()
}

// rolesAhead lists, in order, the roles other than role that have a waiting
// worker, or an item kept for one, on a more preferred model than rank.
func (r *contributorRotation) rolesAhead(role string, rank int) []string {
	if r == nil || rank == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for name, lane := range r.lanes {
		if name == role {
			continue
		}
		ahead := false
		for _, w := range lane.workers {
			ahead = ahead || w.rank < rank
		}
		for _, res := range lane.reserved {
			ahead = ahead || res.rank < rank
		}
		if ahead {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// keptInOtherRoleLocked returns the reservation that keeps item for a worker
// of another role on a more preferred model than rank, or nil.
func (r *contributorRotation) keptInOtherRoleLocked(item rotationItem, rank int, bound time.Duration, now time.Time) *rotationReservation {
	for _, name := range item.OtherRoles {
		lane := r.lanes[name]
		if lane == nil {
			continue
		}
		if lane.expireLocked(bound, now) {
			r.changedLocked()
		}
		if res := lane.reserved[item.Key]; res != nil && !res.continuity && res.rank < rank {
			if !keptWorkerCouldTake(lane, res.login, item.OtherWorkers) {
				// A rework is kept for a relay that could push the fix. The
				// reservation kept it for a contributor none of whose workers
				// in that role the probe counted able to: it withholds
				// nothing here, and the asker may have the item.
				continue
			}
			// A less preferred model waited on it: see Decide.
			res.preferred = true
			return res
		}
	}
	return nil
}

// keptWorkerCouldTake reports whether login still has a worker in lane that
// could take the item: one the across-roles probe counted able to push, when
// it ran (a rework; an empty count means no relay could, so nothing is
// kept); any worker when it did not (an issue, or a rework with no other
// role to compare — a nil map).
func keptWorkerCouldTake(lane *rotationLane, login string, canPush map[string]bool) bool {
	if canPush == nil {
		return true
	}
	for key, w := range lane.workers {
		if canPush[key] && w.login == login {
			return true
		}
	}
	return false
}

// preferenceRestsLocked reports whether a preferred worker of any role left
// the item untaken within rotationPreferenceRest: an item waits for a
// preferred model once, not once per role.
func (r *contributorRotation) preferenceRestsLocked(key string, now time.Time) bool {
	for _, lane := range r.lanes {
		if end, ok := lane.preferenceDone[key]; ok && now.Before(end) {
			return true
		}
	}
	return false
}

// dropInOtherRolesLocked ends what other roles keep of an item role just
// took, gives those turns back, and returns what it ended, keyed by role, so
// a grant whose hand-out does not reach the worker can put the keeps back. A
// review of the same pull request is other work and stays kept.
func (r *contributorRotation) dropInOtherRolesLocked(role string, item rotationItem) map[string]*rotationReservation {
	dropped := map[string]*rotationReservation{}
	for name, lane := range r.lanes {
		res := lane.reserved[item.Key]
		if name == role || res == nil || res.item.Source != item.Source {
			continue
		}
		delete(lane.reserved, item.Key)
		dropped[name] = res
		if c := lane.contributor(res.login); res.spent != 0 && c.Served == res.spent {
			c.Served = res.prevServed
		}
	}
	return dropped
}

// Grant books one hand-out: the contributor's turn is spent (unless a
// reservation already spent it, or this is continuity), the worker stops
// waiting, and a PR remembers who works it. The returned grant undoes it when
// the hand-out does not reach the worker.
func (r *contributorRotation) Grant(role, worker, login string, item rotationItem, continuity bool, now time.Time) rotationGrant {
	login = rotationLogin(login)
	if r == nil || login == "" {
		return rotationGrant{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	lane := r.laneLocked(role)
	c := lane.contributor(login)
	g := rotationGrant{
		role: role, login: login, worker: worker, itemKey: item.Key, continuity: continuity,
		prevServed: c.Served, prevLastGivenAt: c.LastGivenAt, stamp: lane.workers[worker], valid: true,
	}
	if item.Source != rotationSourceReview {
		g.dropped = r.dropInOtherRolesLocked(role, item)
	}
	res := lane.reserved[item.Key]
	if res != nil {
		g.consumed = res
		delete(lane.reserved, item.Key)
		if res.login != login && res.spent != 0 {
			// Somebody else took the item a turn was spent on (the PR's
			// own contributor, inside its window): that turn is given back.
			if other := lane.contributor(res.login); other.Served == res.spent {
				other.Served = res.prevServed
			}
		}
	}
	switch {
	case continuity:
		c.Continued++
	case res != nil && res.login == login && res.spent != 0:
		// The reservation spent the turn.
		c.Given++
		c.LastGivenAt = now
	default:
		c.Given++
		c.LastGivenAt = now
		if key, mine := lane.oldestTurnReservationLocked(login, g.stamp); mine != nil {
			// It took another item on the turn an item was reserved for:
			// that reservation is given up, not a second turn spent.
			g.released, g.releasedKey = mine, key
			delete(lane.reserved, key)
		} else {
			lane.Seq++
			c.Served = lane.Seq
			g.assigned = lane.Seq
		}
	}
	if item.Key != "" && item.Source != "" && item.Source != clankerLaneSourceIssue {
		if lane.LastWorked == nil {
			lane.LastWorked = map[string]rotationWorked{}
		}
		g.prevWorked, g.hadWorked = lane.LastWorked[item.Key]
		lane.LastWorked[item.Key] = rotationWorked{Login: login, At: now}
	}
	delete(lane.workers, worker)
	r.changedLocked()
	return g
}

// oldestTurnReservationLocked returns the longest-standing turn reservation
// kept for login, if any. One kept for a more preferred model than worker runs
// is not this worker's to give up; a nil worker gives up any.
func (l *rotationLane) oldestTurnReservationLocked(login string, worker *rotationWorker) (string, *rotationReservation) {
	key, oldest := "", (*rotationReservation)(nil)
	for k, res := range l.reserved {
		if res.login != login || res.continuity || (worker != nil && !res.openTo(worker.rank)) {
			continue
		}
		if oldest == nil || res.at.Before(oldest.at) || (res.at.Equal(oldest.at) && k < key) {
			key, oldest = k, res
		}
	}
	return key, oldest
}

// Undo reverses a Grant whose hand-out never reached the worker: the
// contributor gets its count back, its place too unless a later hand-out
// moved it since, the reservations the grant used up stand again for what is
// left of their bound — the keeps other roles held on the item included —
// and the worker waits again.
func (r *contributorRotation) Undo(g rotationGrant) {
	if r == nil || !g.valid {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	lane := r.laneLocked(g.role)
	c := lane.contributor(g.login)
	if g.continuity {
		if c.Continued > 0 {
			c.Continued--
		}
	} else {
		if c.Given > 0 {
			c.Given--
		}
		c.LastGivenAt = g.prevLastGivenAt
		if g.assigned != 0 && c.Served == g.assigned {
			c.Served = g.prevServed
		}
	}
	if g.consumed != nil && g.consumed.login == g.login {
		if _, taken := lane.reserved[g.itemKey]; !taken {
			lane.reserved[g.itemKey] = g.consumed
		}
	}
	if g.released != nil {
		if _, taken := lane.reserved[g.releasedKey]; !taken {
			lane.reserved[g.releasedKey] = g.released
		}
	}
	// The keeps the grant ended in other roles stand again for what is left
	// of their bound, unless somebody else's keep replaced them meanwhile.
	for name, res := range g.dropped {
		other := r.laneLocked(name)
		if _, taken := other.reserved[g.itemKey]; !taken {
			other.reserved[g.itemKey] = res
		}
	}
	if lane.LastWorked != nil && g.itemKey != "" {
		if cur, ok := lane.LastWorked[g.itemKey]; ok && cur.Login == g.login {
			if g.hadWorked {
				lane.LastWorked[g.itemKey] = g.prevWorked
			} else {
				delete(lane.LastWorked, g.itemKey)
			}
		}
	}
	if g.stamp != nil && g.worker != "" {
		if _, replaced := lane.workers[g.worker]; !replaced {
			lane.workers[g.worker] = g.stamp
		}
	}
	r.changedLocked()
}

// LastWorker names the contributor that last worked a PR on this lane.
func (r *contributorRotation) LastWorker(role, itemKey string) (string, bool) {
	if r == nil || itemKey == "" {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	lane := r.lanes[role]
	if lane == nil {
		return "", false
	}
	w, ok := lane.LastWorked[itemKey]
	return w.Login, ok && w.Login != ""
}

// ShouldAskSoon reports whether an idle worker of login should ask again
// inside the turn bound instead of backing off: an item is reserved for its
// contributor right now, or another contributor is waiting on a lane that
// handed out work within the last rotationActiveBounds bounds. On a quiet
// lane nobody is asked to hurry.
func (r *contributorRotation) ShouldAskSoon(role, login string, bound time.Duration, now time.Time) bool {
	login = rotationLogin(login)
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	lane := r.lanes[role]
	if lane == nil {
		return false
	}
	for _, res := range lane.reserved {
		if res.login == login && now.Before(res.until) {
			return true
		}
	}
	others := false
	for _, w := range lane.workers {
		if w.login != login && now.Sub(w.at) <= bound {
			others = true
			break
		}
	}
	if !others {
		return false
	}
	active := time.Duration(rotationActiveBounds) * bound
	for _, c := range lane.Contributors {
		if !c.LastGivenAt.IsZero() && now.Sub(c.LastGivenAt) <= active {
			return true
		}
	}
	return false
}

// rotationLaneView and rotationContributorView are the read-only picture the
// status payload carries.
type rotationContributorView struct {
	Login       string
	Given       int
	Continued   int
	Passed      int
	IdleWorkers int
	Reserved    int
	LastGivenAt time.Time
}

type rotationLaneView struct {
	Role         string
	Turn         string
	Contributors []rotationContributorView
}

// Snapshot lists every lane's contributors with their counts, how many of
// their workers are waiting, how many items are reserved for them, and whose
// turn it is: among those with a waiting worker no reservation speaks for, the
// contributor with the most preferred model, then the one served least
// recently, or "" when there is none.
func (r *contributorRotation) Snapshot(bound time.Duration, now time.Time) []rotationLaneView {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]rotationLaneView, 0, len(r.lanes))
	for role, lane := range r.lanes {
		idle, rank := map[string]int{}, map[string]int{}
		for _, w := range lane.workers {
			if now.Sub(w.at) <= bound {
				if idle[w.login] == 0 || w.rank < rank[w.login] {
					rank[w.login] = w.rank
				}
				idle[w.login]++
			}
		}
		reserved := map[string]int{}
		for _, res := range lane.reserved {
			if now.Before(res.until) {
				reserved[res.login]++
			}
		}
		view := rotationLaneView{Role: role}
		logins := map[string]bool{}
		for login := range lane.Contributors {
			logins[login] = true
		}
		for login := range idle {
			logins[login] = true
		}
		for login := range logins {
			row := rotationContributorView{Login: login, IdleWorkers: idle[login], Reserved: reserved[login]}
			if c := lane.Contributors[login]; c != nil {
				row.Given, row.Continued, row.Passed, row.LastGivenAt = c.Given, c.Continued, c.Passed, c.LastGivenAt
			}
			view.Contributors = append(view.Contributors, row)
			if idle[login] > reserved[login] && (view.Turn == "" || rank[login] < rank[view.Turn] ||
				(rank[login] == rank[view.Turn] && (lane.served(login) < lane.served(view.Turn) ||
					(lane.served(login) == lane.served(view.Turn) && login < view.Turn)))) {
				view.Turn = login
			}
		}
		if len(view.Contributors) == 0 {
			continue
		}
		sort.Slice(view.Contributors, func(i, j int) bool { return view.Contributors[i].Login < view.Contributors[j].Login })
		out = append(out, view)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Role < out[j].Role })
	return out
}

// changedLocked writes the durable state. Caller holds mu. The write is one
// small file replaced atomically, with no file lock, at the same points the
// lease registry and the lane claim ledger already write theirs. A failed
// write costs only the stored order: the rotation in memory is unaffected and
// the next change writes again.
func (r *contributorRotation) changedLocked() {
	if r.path == "" {
		return
	}
	_ = writeFileAtomicUnique(r.path, r.encodeLocked(time.Now()))
}

// encodeLocked renders the durable state, dropping PR memory past its
// retention. Caller holds mu.
func (r *contributorRotation) encodeLocked(now time.Time) []byte {
	for _, lane := range r.lanes {
		for key, w := range lane.LastWorked {
			if now.Sub(w.At) > rotationLastWorkedRetention {
				delete(lane.LastWorked, key)
			}
		}
	}
	raw, err := json.Marshal(rotationFile{Version: rotationStateVersion, Lanes: r.lanes})
	if err != nil {
		return []byte("{}")
	}
	return raw
}
