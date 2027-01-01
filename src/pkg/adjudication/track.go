package adjudication

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/filelock"
)

// The track record: every recommendation beside what was then decided, so
// agreement can be measured (hivecommons/hive#28793). It decides nothing. In
// shadow mode it is the only effect a recommendation has.

const (
	// maxCases and maxCaseAge bound the stored history.
	maxCases   = 5000
	maxCaseAge = 90 * 24 * time.Hour
	// reversalWindow is how long after a decision a different one on the same
	// item counts as taking the first back.
	reversalWindow = 7 * 24 * time.Hour
	// MaxHandOuts is how many turns one revision of an item gets. The second
	// is for a turn that ended without an answer.
	MaxHandOuts = 2
	// handOutReset forgets turns that ended without an answer, so an outage
	// does not leave an item unjudged for good.
	handOutReset = 6 * time.Hour
	// DefaultReportDays and MaxReportDays bound the report's window.
	DefaultReportDays = 14
	MaxReportDays     = 90
	// TargetWait is how soon after it starts asking an item should have a
	// recommendation. A person's median answer was 13 minutes, the
	// adjudicator's 28.
	TargetWait = 5 * time.Minute

	trackFileMode = 0o600
	dayLayout     = "2006-01-02"
	// trackLockWait bounds how long a mutation waits for the record's file
	// lock: the claim ledger beside it waits the same for its own.
	trackLockWait = 2 * time.Second
)

// What an item that stopped asking without a recorded decision did.
const (
	DecisionStoppedAsking = "stopped asking"
	DecisionMerged        = "merged"
	DecisionClosed        = "closed"
)

// Kind groups similar items. Every value is one the hive set itself or read as
// a fact, never text taken from the item.
type Kind struct {
	Type string `json:"type"`
	// Ask is why the board asks a person, one of its fixed sentences.
	Ask  string `json:"ask,omitempty"`
	Repo string `json:"repo,omitempty"`
	// Author is "trusted" or "untrusted", "" when it was not read.
	Author string `json:"author,omitempty"`
	// AuthorLogin is the item author's login as the board read it, "" when
	// the record predates it. The self-tuning layers' per-author caps read
	// it (hivecommons/hive#28821, #28823).
	AuthorLogin string `json:"author_login,omitempty"`
	Size        string `json:"size,omitempty"`
	// Area is "docs", "tests", "code" or "mixed", "" when the files were not
	// read.
	Area string `json:"area,omitempty"`
}

// Outcome is what was then decided on an item.
type Outcome struct {
	// By is the person who decided, "" when no decision was recorded.
	By       string `json:"by,omitempty"`
	Decision string `json:"decision"`
	// Means is the recommendation the decision amounts to, "" when it is none
	// of them.
	Means Recommendation `json:"means,omitempty"`
	Note  string         `json:"note,omitempty"`
	At    time.Time      `json:"at"`
}

// Case is one recommendation and its outcome.
type Case struct {
	Record
	Kind    Kind      `json:"kind"`
	AskedAt time.Time `json:"asked_at,omitzero"`
	Outcome *Outcome  `json:"outcome,omitempty"`
	// ReversedAt is when a different decision replaced the outcome.
	ReversedAt time.Time `json:"reversed_at,omitzero"`
}

// Ask is one item the board says asks a person.
type Ask struct {
	Repo, ID, Revision string
}

// waiting is an item that asks now.
type waiting struct {
	Since    time.Time `json:"since"`
	Revision string    `json:"revision"`
	// HandOuts counts the turns this revision was given.
	HandOuts int       `json:"hand_outs,omitempty"`
	LastAt   time.Time `json:"last_at,omitzero"`
}

type trackState struct {
	Cases []Case `json:"cases,omitempty"`
	// Asking is what asks now, by item.
	Asking map[string]waiting `json:"asking,omitempty"`
	// Unanswered counts, per day, the decisions made with no recommendation.
	Unanswered map[string]int `json:"unanswered,omitempty"`
}

// Track is the stored track record. The zero path keeps it in memory. A
// record with a path is shared the way the claim ledger beside it is: every
// mutation takes the record's cross-process file lock and re-reads the file
// under it, so two processes writing counts keep both.
type Track struct {
	mu    sync.Mutex
	path  string
	state trackState
	// lockHeld is set while this process holds the file lock, and is the only
	// state under which saveLocked writes.
	lockHeld bool
	// fresh is closed when an item starts asking, and then replaced.
	fresh chan struct{}
}

// OpenTrack reads the track record at path. A missing file is an empty record.
// An unreadable one is an error, and the caller must not write over it.
func OpenTrack(path string) (*Track, error) {
	t := &Track{path: path, fresh: make(chan struct{})}
	if path == "" {
		return t, nil
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return t, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the adjudicator's track record: %w", err)
	}
	if err := json.Unmarshal(data, &t.state); err != nil {
		return nil, fmt.Errorf("parsing the adjudicator's track record: %w", err)
	}
	return t, nil
}

// lockLocked takes the record's cross-process file lock and re-reads the file
// under it, so a mutation sees every count another process wrote and the
// read-modify-persist step is serialized against every other writer — the same
// rule the claim ledger in the same directory follows (lockLedgerLocked). The
// returned func releases the lock; nil means the record has no file, the lock
// could not be taken within trackLockWait, or the file could not be re-read:
// the mutation then runs on the state already held and stays process-local,
// because writing a stale view would erase a peer's counts from the shared
// file, and a record that cannot be read is never written over. Callers hold
// t.mu.
func (t *Track) lockLocked() func() {
	if t == nil || t.path == "" {
		return nil
	}
	f, err := os.OpenFile(t.path+".lock", os.O_CREATE|os.O_RDWR, trackFileMode)
	if err != nil {
		return nil
	}
	if err := filelock.LockExclusive(f, trackLockWait); err != nil {
		_ = f.Close()
		return nil
	}
	if err := t.reloadLocked(); err != nil {
		filelock.Unlock(f)
		_ = f.Close()
		return nil
	}
	t.lockHeld = true
	return func() {
		t.lockHeld = false
		filelock.Unlock(f)
		_ = f.Close()
	}
}

// reloadLocked re-reads the file into t.state. A missing file is an empty
// record. Callers hold t.mu.
func (t *Track) reloadLocked() error {
	data, err := os.ReadFile(t.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &t.state); err != nil {
		return fmt.Errorf("parsing the adjudicator's track record: %w", err)
	}
	return nil
}

// saveLocked writes the record atomically: temp file in the same directory,
// rename over the old one. It writes only while the record's file lock is
// held, so it never writes a view that misses a peer's counts; a mutation
// whose lock could not be taken stays process-local and reports no error, the
// claim ledger's rule. Callers hold t.mu (and, on a mutation, the file lock).
func (t *Track) saveLocked() error {
	if t.path == "" || !t.lockHeld {
		return nil
	}
	data, err := json.Marshal(t.state)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(t.path, data, trackFileMode)
}

func trackKey(repo, id string) string { return strings.ToLower(strings.TrimSpace(repo)) + "#" + id }

// Fresh is closed the next time an item starts asking, or asks about a new
// revision.
func (t *Track) Fresh() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.fresh
}

// Observe takes the full set of items that ask now. One that is new starts its
// clock. One that is gone ends its case, with what ended says became of it, ""
// when that is not known.
func (t *Track) Observe(asks []Ask, now time.Time, ended func(repo, id string) string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if unlock := t.lockLocked(); unlock != nil {
		defer unlock()
	}
	next, changed, started := make(map[string]waiting, len(asks)), false, false
	for _, a := range asks {
		key := trackKey(a.Repo, a.ID)
		w, known := t.state.Asking[key]
		if !known {
			w.Since = now
		}
		if !known || w.Revision != a.Revision {
			w.Revision, w.HandOuts = a.Revision, 0
			changed, started = true, true
		}
		next[key] = w
	}
	for i := len(t.state.Cases) - 1; i >= 0; i-- {
		c := &t.state.Cases[i]
		if c.Outcome != nil {
			continue
		}
		if _, asks := next[trackKey(c.Repo, c.ID)]; asks {
			continue
		}
		c.Outcome = &Outcome{Decision: DecisionStoppedAsking, At: now}
		if how := ended(c.Repo, c.ID); how != "" {
			c.Outcome.Decision = how
		}
		changed = true
	}
	changed = changed || len(next) != len(t.state.Asking)
	t.state.Asking = next
	if started {
		close(t.fresh)
		t.fresh = make(chan struct{})
	}
	if !changed {
		return nil
	}
	return t.saveLocked()
}

// HandOut counts one turn on an item's current revision.
func (t *Track) HandOut(repo, id string, now time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if unlock := t.lockLocked(); unlock != nil {
		defer unlock()
	}
	key := trackKey(repo, id)
	w, ok := t.state.Asking[key]
	if !ok {
		return nil
	}
	if now.Sub(w.LastAt) >= handOutReset {
		w.HandOuts = 0
	}
	w.HandOuts, w.LastAt = w.HandOuts+1, now
	t.state.Asking[key] = w
	return t.saveLocked()
}

// Asked returns since when an item asks, and whether its revision has had all
// its turns for now.
func (t *Track) Asked(repo, id string, now time.Time) (since time.Time, spent bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.state.Asking[trackKey(repo, id)]
	return w.Since, w.HandOuts >= MaxHandOuts && now.Sub(w.LastAt) < handOutReset
}

// Recommended adds a recommendation. It replaces one on the same revision
// that nobody has decided yet.
func (t *Track) Recommended(rec Record, kind Kind) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if unlock := t.lockLocked(); unlock != nil {
		defer unlock()
	}
	key := trackKey(rec.Repo, rec.ID)
	t.state.Cases = slices.DeleteFunc(t.state.Cases, func(c Case) bool {
		return rec.At.Sub(c.At) > maxCaseAge || c.Outcome == nil && trackKey(c.Repo, c.ID) == key && c.Revision == rec.Revision
	})
	t.state.Cases = append(t.state.Cases, Case{Record: rec, Kind: kind, AskedAt: t.state.Asking[key].Since})
	if over := len(t.state.Cases) - maxCases; over > 0 {
		t.state.Cases = slices.Delete(t.state.Cases, 0, over)
	}
	return t.saveLocked()
}

// Decided records a person's decision against the item's newest
// recommendation. A decision that differs from the first one, made within
// reversalWindow, takes that one back.
func (t *Track) Decided(repo, id string, o Outcome) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if unlock := t.lockLocked(); unlock != nil {
		defer unlock()
	}
	return t.decidedLocked(repo, id, o)
}

// DecidedKnown records a decision read from the forge, where whole
// repositories merge and close every hour: it counts only on an item the
// record knows — one that asks now, or one with a case held — and is
// silently dropped on anything else, so the unanswered count stays about
// items the adjudicator was offered and the file is not written for a
// decision that changes nothing (hivecommons/hive#28820).
func (t *Track) DecidedKnown(repo, id string, o Outcome) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if unlock := t.lockLocked(); unlock != nil {
		defer unlock()
	}
	key := trackKey(repo, id)
	if _, asks := t.state.Asking[key]; !asks {
		known := false
		for i := len(t.state.Cases) - 1; i >= 0; i-- {
			if trackKey(t.state.Cases[i].Repo, t.state.Cases[i].ID) == key {
				known = true
				break
			}
		}
		if !known {
			return nil
		}
	}
	return t.decidedLocked(repo, id, o)
}

// decidedLocked is Decided with the lock held.
func (t *Track) decidedLocked(repo, id string, o Outcome) error {
	o.Note = clip(o.Note, MaxTextRunes)
	key := trackKey(repo, id)
	for i := len(t.state.Cases) - 1; i >= 0; i-- {
		c := &t.state.Cases[i]
		if trackKey(c.Repo, c.ID) != key {
			continue
		}
		switch {
		case c.Outcome == nil || c.Outcome.By == "" && o.At.Sub(c.Outcome.At) <= reversalWindow:
			c.Outcome = &o
		case o.Means != "" && c.Outcome.Means != "" && o.Means != c.Outcome.Means && c.ReversedAt.IsZero() && o.At.Sub(c.Outcome.At) <= reversalWindow:
			c.ReversedAt = o.At
		default:
			return nil
		}
		return t.saveLocked()
	}
	if t.state.Unanswered == nil {
		t.state.Unanswered = map[string]int{}
	}
	t.state.Unanswered[o.At.UTC().Format(dayLayout)]++
	for day := range t.state.Unanswered {
		if at, err := time.Parse(dayLayout, day); err != nil || o.At.Sub(at) > maxCaseAge {
			delete(t.state.Unanswered, day)
		}
	}
	return t.saveLocked()
}

// Reverted marks the item's newest case as taken back at at: a merged change
// a later revert undid. A revert counts within reversalWindow of the
// decision it took back, the same window a changed decision counts in, and
// only once; an item the record holds no case for, or a revert outside the
// window, changes nothing (hivecommons/hive#28820).
func (t *Track) Reverted(repo, id string, at time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if unlock := t.lockLocked(); unlock != nil {
		defer unlock()
	}
	if at.IsZero() {
		return nil
	}
	key := trackKey(repo, id)
	for i := len(t.state.Cases) - 1; i >= 0; i-- {
		c := &t.state.Cases[i]
		if trackKey(c.Repo, c.ID) != key {
			continue
		}
		if c.ReversedAt.IsZero() {
			from := c.At
			if c.Outcome != nil && !c.Outcome.At.IsZero() {
				from = c.Outcome.At
			}
			if at.After(from) && at.Sub(from) <= reversalWindow {
				c.ReversedAt = at
				return t.saveLocked()
			}
		}
		return nil
	}
	return nil
}

// DecidedCases returns the cases a person decided since, newest last, as a
// copy: the kind, the recommendation, the outcome with its note, and the
// reversal, which is everything the self-tuning layers read
// (hivecommons/hive#28821, #28823). It decides nothing and writes nothing.
func (t *Track) DecidedCases(since time.Time) []Case {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Case
	for _, c := range t.state.Cases {
		if c.Outcome == nil || c.Outcome.At.Before(since) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// Tally counts what became of a set of recommendations.
type Tally struct {
	Made int `json:"made"`
	// Accepted: a person decided what was recommended. Overridden: something
	// else. Agreement is accepted out of both, absent without either.
	Accepted   int      `json:"accepted"`
	Overridden int      `json:"overridden"`
	Agreement  *float64 `json:"agreement,omitempty"`
	// LeftToOwner: the record says "needs the owner", so there is nothing to
	// agree with.
	LeftToOwner int `json:"left_to_owner"`
	// NoDecision: the item stopped asking with no decision that compares.
	NoDecision int `json:"no_decision"`
	Pending    int `json:"pending"`
	// Reversed: a different decision followed within a week, or the merged
	// change was reverted within it.
	Reversed int `json:"reversed"`
	// Refused: approvals the fact check refused, with why, and how many of
	// those a person approved all the same.
	Refused         int          `json:"refused"`
	RefusedFacts    map[Fact]int `json:"refused_facts,omitempty"`
	RefusedApproved int          `json:"refused_then_approved"`
	// MedianWaitMinutes is from the start of the ask to the recommendation.
	MedianWaitMinutes *float64 `json:"median_wait_minutes,omitempty"`

	waits []time.Duration
}

func (t *Tally) add(c Case) {
	t.Made++
	if !c.AskedAt.IsZero() && !c.At.Before(c.AskedAt) {
		t.waits = append(t.waits, c.At.Sub(c.AskedAt))
	}
	if !c.ReversedAt.IsZero() {
		t.Reversed++
	}
	refused := c.Requested == Approve
	if refused {
		t.Refused++
		if t.RefusedFacts == nil {
			t.RefusedFacts = map[Fact]int{}
		}
		for _, r := range c.Refusals {
			t.RefusedFacts[r.Fact]++
		}
	}
	switch {
	case c.Outcome == nil:
		t.Pending++
	case c.Recommendation == NeedsOwner:
		t.LeftToOwner++
		if refused && c.Outcome.Means == Approve {
			t.RefusedApproved++
		}
	case c.Outcome.Means == "":
		t.NoDecision++
	case c.Outcome.Means == c.Recommendation:
		t.Accepted++
	default:
		t.Overridden++
	}
}

func (t *Tally) finish() {
	if n := t.Accepted + t.Overridden; n > 0 {
		rate := float64(t.Accepted) / float64(n)
		t.Agreement = &rate
	}
	if n := len(t.waits); n > 0 {
		slices.Sort(t.waits)
		median := (t.waits[(n-1)/2] + t.waits[n/2]).Minutes() / 2
		t.MedianWaitMinutes = &median
	}
}

// KindTally is the tally of one kind of item: its type and why it asked.
type KindTally struct {
	Type string `json:"type"`
	Ask  string `json:"ask"`
	Tally
}

// DayTally is one day (UTC) of recommendations.
type DayTally struct {
	Day string `json:"day"`
	Tally
	// Unanswered is how many decisions were made that day on items that had
	// no recommendation.
	Unanswered int         `json:"unanswered"`
	Kinds      []KindTally `json:"kinds,omitempty"`
}

// Signal is what a worker platform sizes the adjudicator by.
type Signal struct {
	// Waiting is how many items wait for a recommendation, OldestWaitSeconds
	// for how long the first of them has, and TargetWaitSeconds how long it
	// should be at most.
	Waiting           int   `json:"waiting"`
	OldestWaitSeconds int64 `json:"oldest_wait_s"`
	TargetWaitSeconds int64 `json:"target_wait_s"`
}

// Report is the track record over a window, newest day first.
type Report struct {
	Days  []DayTally  `json:"days"`
	Total Tally       `json:"total"`
	Kinds []KindTally `json:"kinds"`
}

// Report counts the recommendations made in the last days days.
func (t *Track) Report(now time.Time, days int) Report {
	if days <= 0 {
		days = DefaultReportDays
	}
	days = min(days, MaxReportDays)
	first := now.UTC().AddDate(0, 0, 1-days).Format(dayLayout)
	t.mu.Lock()
	defer t.mu.Unlock()
	byDay, total, kinds := map[string]*DayTally{}, Tally{}, map[[2]string]*KindTally{}
	dayKinds := map[string]map[[2]string]*KindTally{}
	day := func(name string) *DayTally {
		if byDay[name] == nil {
			byDay[name], dayKinds[name] = &DayTally{Day: name}, map[[2]string]*KindTally{}
		}
		return byDay[name]
	}
	count := func(in map[[2]string]*KindTally, c Case) {
		key := [2]string{c.Kind.Type, c.Kind.Ask}
		if in[key] == nil {
			in[key] = &KindTally{Type: key[0], Ask: key[1]}
		}
		in[key].add(c)
	}
	for _, c := range t.state.Cases {
		name := c.At.UTC().Format(dayLayout)
		if name < first {
			continue
		}
		day(name).add(c)
		total.add(c)
		count(kinds, c)
		count(dayKinds[name], c)
	}
	for name, n := range t.state.Unanswered {
		if name >= first {
			day(name).Unanswered = n
		}
	}
	total.finish()
	out := Report{Days: []DayTally{}, Total: total, Kinds: sortedKinds(kinds)}
	for name, d := range byDay {
		d.finish()
		d.Kinds = sortedKinds(dayKinds[name])
		out.Days = append(out.Days, *d)
	}
	slices.SortFunc(out.Days, func(a, b DayTally) int { return strings.Compare(b.Day, a.Day) })
	return out
}

func sortedKinds(in map[[2]string]*KindTally) []KindTally {
	out := make([]KindTally, 0, len(in))
	for _, k := range in {
		k.finish()
		out = append(out, *k)
	}
	slices.SortFunc(out, func(a, b KindTally) int {
		if a.Made != b.Made {
			return b.Made - a.Made
		}
		return strings.Compare(a.Type+a.Ask, b.Type+b.Ask)
	})
	return out
}
