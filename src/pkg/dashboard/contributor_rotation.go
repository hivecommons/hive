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
// This file is the turn-keeper both paths ask. It decides WHO may take an
// item, never WHICH item is next: callers walk their own priority order and
// ask about each item in that order.
//
//   - The unit of rotation is the contributor (GitHub login), per role lane.
//     A login with 50 workers and a login with 2 are two contributors.
//   - A contributor is "waiting" while one of its workers asked for work
//     within the turn bound, passed every worker-level gate (role grant, tier
//     limits, holds) and was given nothing. Nothing else makes a contributor
//     count: a login with no idle eligible worker never holds a turn.
//   - An item is withheld from the asker when a waiting contributor was
//     served LESS recently than the asker. That contributor's next ask takes
//     the item, and the asker is next after it.
//   - A turn is bounded twice. A waiting worker that asks again and takes
//     nothing has declined everything it could see, so the items first asked
//     for before that ask are free at once. And an item is never withheld for
//     longer than the turn bound after it was first asked for, whoever is
//     waiting.
//   - Continuity: rework on a PR is kept for the contributor who opened it or
//     last worked it, for the continuity window from the moment it came back
//     and only while that contributor is waiting. That contributor takes it
//     without spending a turn. After the window it is shared like new work.
//
// Durable state is small: per lane, the hand-out sequence, each contributor's
// place in it and counts, and who last worked each PR. It is written beside
// the lane claim ledger and read back at start, so a restart resumes the
// rotation where it stopped. Who is waiting is not stored: every idle worker
// says so again on its next ask.

// Filter and withheld-reason names. They ride task_unavailable.filtered on the
// relay path and withheld_reason on the lane claim answer.
const (
	// rotationWithheldTurn: another contributor is waiting and was served
	// less recently than the asker.
	rotationWithheldTurn = "contributor_turn"
	// rotationWithheldContinuity: the rework is still kept for the contributor
	// who opened the PR or last worked it.
	rotationWithheldContinuity = "contributor_continuity"
)

const (
	// rotationSeenKeepBounds is how many turn bounds an item's first-asked
	// time is remembered for. Past it the item is forgotten and its next ask
	// starts a fresh bound.
	rotationSeenKeepBounds = 10
	// rotationLastWorkedRetention is how long "who last worked this PR" is
	// kept for the continuity preference.
	rotationLastWorkedRetention = 14 * 24 * time.Hour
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
}

// rotationItem is one piece of work a caller asks about.
type rotationItem struct {
	// Key is the item's canonical key (owner/repo#number).
	Key string
	// Repo is the canonical repository.
	Repo string
	// Source is the lane source: clankerLaneSourceIssue for an issue, one of
	// the fix or rework sources for a PR.
	Source string
	// Preferred are the contributors continuity favours for a PR: its author
	// and whoever worked it last. Empty for an issue.
	Preferred []string
	// Since is when the PR came back for rework: the start of the continuity
	// window. Zero means no window.
	Since time.Time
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
	// hive never learns that it took nothing, so each new ask says it saw
	// everything offered before its previous ask and took none of it.
	Polls bool
}

// rotationVerdict is the answer for one (asker, item).
type rotationVerdict struct {
	// Withheld: the asker may not take the item now.
	Withheld bool
	// Reason is rotationWithheldTurn or rotationWithheldContinuity.
	Reason string
	// For is the contributor the item is kept for.
	For string
	// Until is when the item stops being kept for them at the latest.
	Until time.Time
	// Continuity: the asker takes the item as the PR's own contributor,
	// without spending a turn.
	Continuity bool
}

// rotationGrant undoes one Grant whose hand-out did not reach the worker.
type rotationGrant struct {
	role, login, worker, itemKey string
	continuity                   bool
	prevServed                   uint64
	prevLastGivenAt              time.Time
	prevWorked                   rotationWorked
	hadWorked                    bool
	stamp                        *rotationWorker
	valid                        bool
}

// rotationContributor is one contributor's durable place in a lane's rotation.
type rotationContributor struct {
	// Served is the hand-out sequence number of the last new item this
	// contributor was given; the lowest among the waiting contributors is
	// next.
	Served uint64 `json:"served"`
	// Given counts new items handed to the contributor in turn.
	Given int `json:"given"`
	// Continued counts rework handed to it as the PR's own contributor.
	Continued int `json:"continued,omitempty"`
	// Passed counts turns that lapsed untaken at the turn bound.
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
	// sawUntil: the worker asked at this time or later and took nothing it
	// could see, so it has no call on items first asked for up to then.
	sawUntil time.Time
}

func (w *rotationWorker) covers(item rotationItem) bool {
	if w.sources != nil && !w.sources[item.Source] {
		return false
	}
	return w.repo == nil || w.repo(item.Repo)
}

// rotationSeen is when an item was first asked about, and whose turn on it
// already lapsed. Not stored.
type rotationSeen struct {
	first  time.Time
	passed map[string]bool
}

// rotationLane is one role lane's rotation.
type rotationLane struct {
	Seq          uint64                          `json:"seq"`
	Contributors map[string]*rotationContributor `json:"contributors"`
	LastWorked   map[string]rotationWorked       `json:"last_worked,omitempty"`

	workers map[string]*rotationWorker
	seen    map[string]*rotationSeen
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
	if lane.seen == nil {
		lane.seen = map[string]*rotationSeen{}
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
	w := &rotationWorker{login: login, at: now, repo: ask.Repo}
	if ask.Sources != nil {
		w.sources = map[string]bool{}
		for _, s := range ask.Sources {
			w.sources[s] = true
		}
	}
	if prev := lane.workers[ask.Worker]; prev != nil && prev.login == login {
		w.sawUntil = prev.sawUntil
		if ask.Polls && prev.at.After(w.sawUntil) {
			w.sawUntil = prev.at
		}
	}
	lane.workers[ask.Worker] = w
}

// Declined records that a worker's ask ended with nothing taken although
// nothing was kept from it for another contributor: it has no call on the
// items first asked for up to now.
func (r *contributorRotation) Declined(role, worker string, now time.Time) {
	if r == nil || worker == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if w := r.laneLocked(role).workers[worker]; w != nil && now.After(w.sawUntil) {
		w.sawUntil = now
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

// waitingLocked reports whether login has a worker waiting that has a call on
// item: it asked within the bound, takes the item's source and repository,
// and has not asked and left empty-handed since the item was first asked for.
func (l *rotationLane) waitingLocked(login string, item rotationItem, seen *rotationSeen, bound time.Duration, now time.Time) bool {
	for _, w := range l.workers {
		if w.login != login || now.Sub(w.at) > bound || !w.covers(item) {
			continue
		}
		if w.sawUntil.Before(seen.first) {
			return true
		}
	}
	return false
}

func (l *rotationLane) pruneLocked(bound time.Duration, now time.Time) {
	for key, w := range l.workers {
		if now.Sub(w.at) > bound {
			delete(l.workers, key)
		}
	}
	keep := time.Duration(rotationSeenKeepBounds) * bound
	for key, s := range l.seen {
		if now.Sub(s.first) > keep {
			delete(l.seen, key)
		}
	}
}

// Decide says whether login may take item now. It books nothing but the
// item's first-asked time and a lapsed turn; Grant books the hand-out.
func (r *contributorRotation) Decide(role, login string, item rotationItem, cfg rotationSettings, now time.Time) rotationVerdict {
	login = rotationLogin(login)
	if r == nil || login == "" || item.Key == "" {
		return rotationVerdict{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	lane := r.laneLocked(role)
	lane.pruneLocked(cfg.TurnPassAfter, now)
	seen := lane.seen[item.Key]
	if seen == nil {
		seen = &rotationSeen{first: now}
		lane.seen[item.Key] = seen
	}
	turnEnds := seen.first.Add(cfg.TurnPassAfter)
	lapsed := !now.Before(turnEnds)

	// Continuity: the PR's own contributor first, inside the window.
	if len(item.Preferred) > 0 && !item.Since.IsZero() && now.Sub(item.Since) < cfg.ContinuityWindow {
		for _, p := range item.Preferred {
			if rotationLogin(p) == login {
				return rotationVerdict{Continuity: true}
			}
		}
		if !lapsed {
			for _, p := range item.Preferred {
				p = rotationLogin(p)
				if p != "" && lane.waitingLocked(p, item, seen, cfg.TurnPassAfter, now) {
					until := item.Since.Add(cfg.ContinuityWindow)
					if turnEnds.Before(until) {
						until = turnEnds
					}
					return rotationVerdict{Withheld: true, Reason: rotationWithheldContinuity, For: p, Until: until}
				}
			}
		}
	}

	// Rotation: the waiting contributor served least recently goes first.
	mine := lane.served(login)
	next := ""
	logins := map[string]bool{}
	for _, w := range lane.workers {
		logins[w.login] = true
	}
	for other := range logins {
		if other == login || lane.served(other) >= mine || !lane.waitingLocked(other, item, seen, cfg.TurnPassAfter, now) {
			continue
		}
		if next == "" || lane.served(other) < lane.served(next) || (lane.served(other) == lane.served(next) && other < next) {
			next = other
		}
	}
	if next == "" {
		return rotationVerdict{}
	}
	if lapsed {
		// The turn went untaken for the whole bound: it passes on.
		if !seen.passed[next] {
			if seen.passed == nil {
				seen.passed = map[string]bool{}
			}
			seen.passed[next] = true
			lane.contributor(next).Passed++
			r.changedLocked()
		}
		return rotationVerdict{}
	}
	return rotationVerdict{Withheld: true, Reason: rotationWithheldTurn, For: next, Until: turnEnds}
}

// Grant books one hand-out: the contributor moves to the back of the rotation
// (or, for continuity, keeps its place), the worker stops waiting, and a PR
// remembers who works it. The returned grant undoes it when the hand-out does
// not reach the worker.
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
	if continuity {
		c.Continued++
	} else {
		lane.Seq++
		c.Served = lane.Seq
		c.Given++
		c.LastGivenAt = now
	}
	if item.Key != "" && item.Source != "" && item.Source != clankerLaneSourceIssue {
		if lane.LastWorked == nil {
			lane.LastWorked = map[string]rotationWorked{}
		}
		g.prevWorked, g.hadWorked = lane.LastWorked[item.Key]
		lane.LastWorked[item.Key] = rotationWorked{Login: login, At: now}
	}
	delete(lane.workers, worker)
	delete(lane.seen, item.Key)
	r.changedLocked()
	return g
}

// Undo reverses a Grant whose hand-out never reached the worker: the
// contributor gets its place and its count back and the worker waits again.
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
		c.Served = g.prevServed
		c.LastGivenAt = g.prevLastGivenAt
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

// OthersWaiting reports whether a contributor other than login has a worker
// waiting on the lane: the case in which an idle worker should ask again
// within the turn bound instead of backing off.
func (r *contributorRotation) OthersWaiting(role, login string, bound time.Duration, now time.Time) bool {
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
	for _, w := range lane.workers {
		if w.login != login && now.Sub(w.at) <= bound {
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
	LastGivenAt time.Time
}

type rotationLaneView struct {
	Role         string
	Turn         string
	Contributors []rotationContributorView
}

// Snapshot lists every lane's contributors with their counts, how many of
// their workers are waiting now, and whose turn it is: the waiting
// contributor served least recently, or "" when nobody is waiting.
func (r *contributorRotation) Snapshot(bound time.Duration, now time.Time) []rotationLaneView {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]rotationLaneView, 0, len(r.lanes))
	for role, lane := range r.lanes {
		idle := map[string]int{}
		for _, w := range lane.workers {
			if now.Sub(w.at) <= bound {
				idle[w.login]++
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
			row := rotationContributorView{Login: login, IdleWorkers: idle[login]}
			if c := lane.Contributors[login]; c != nil {
				row.Given, row.Continued, row.Passed, row.LastGivenAt = c.Given, c.Continued, c.Passed, c.LastGivenAt
			}
			view.Contributors = append(view.Contributors, row)
			if idle[login] > 0 && (view.Turn == "" || lane.served(login) < lane.served(view.Turn) ||
				(lane.served(login) == lane.served(view.Turn) && login < view.Turn)) {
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
