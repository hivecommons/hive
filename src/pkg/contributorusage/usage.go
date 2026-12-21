// Package contributorusage is the usage half of the contributor MCP
// (hivecommons/hive#25283): what an external agent's model quota looks like
// right now, and whether a claim it holds may be taken over because of it.
//
// # States
//
// An agent's usage is one of four states:
//
//   - ok: the agent can work.
//   - limited: the agent can work, but its quota is nearly spent.
//   - frozen: the agent cannot work until ResetsAt (or, with no ResetsAt,
//     until its quota is topped up). Any frozen reading stands for at most
//     MaxFrozenAge after it was received unless it is repeated.
//   - unknown: nothing trustworthy is known. Unknown never makes a claim
//     expire early: a missing or stale reading must not reap someone's work.
//
// # Sources
//
// A reading comes from ccleft where the hive can measure the agent's account
// (Ledger.RecordCCLeft), and from the agent's own report_usage call otherwise
// (Ledger.RecordSelf). The source is fixed by which method records the
// reading, never by a field of the reading, so a Report (however it was
// built, FromCCLeft included) is always a self-report. Neither method takes
// the identity from the reading either: the caller passes it, and must derive
// it from something the hive trusts (the authenticated caller of report_usage,
// or the account the hive itself probed), never from a request argument.
// A current ccleft reading outranks
// a self-report; a self-report is used only when ccleft has nothing current
// for that identity. A failed ccleft measurement (unknown) does not count as
// "nothing current": the last ccleft verdict still stands until it ages out,
// because a probe failure can be caused by the measured agent itself.
//
// # Takeover
//
// A frozen agent's task is takeover-eligible when it is high priority and the
// agent has been frozen for multiple days, when it is due before the agent's
// quota resets, or when it has any due date and the agent is frozen with no
// ResetsAt (only a top-up brings it back). EffectiveClaim applies that predicate to an
// issueclaim.Claim; an ok report restores the claim, because eligibility is
// computed from the latest status every time, never stored.
//
// This package is the usage model and the takeover predicate only. The
// contributor queue (pkg/contributorqueue) records report_usage into a
// Ledger, shows the Summary in whoami and list_tasks, and applies
// EffectiveClaim in its reaper (#25288).
package contributorusage

import (
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	ccleft "github.com/tuna-os/ccleft"

	"github.com/hivecommons/hive/pkg/issueclaim"
)

// State is an agent's usage state.
type State string

const (
	// StateOK means the agent can work.
	StateOK State = "ok"
	// StateLimited means the agent can work but its quota is nearly spent.
	StateLimited State = "limited"
	// StateFrozen means the agent cannot work until ResetsAt or a top-up.
	StateFrozen State = "frozen"
	// StateUnknown means nothing trustworthy is known; it never reaps a claim.
	StateUnknown State = "unknown"
)

// Source names where a usage reading came from.
type Source string

const (
	// SourceCCLeft is a reading the hive measured with ccleft (RecordCCLeft).
	SourceCCLeft Source = "ccleft"
	// SourceSelf is the agent's own report_usage call.
	SourceSelf Source = "self"
)

const (
	// DefaultStaleAfter is how long an ok or limited reading stands before it
	// reads as unknown. A frozen reading is exempt: it stands until its
	// ResetsAt, or for MaxFrozenAge if that comes first, because a frozen
	// agent may not be able to report again.
	DefaultStaleAfter = 6 * time.Hour
	// MaxFrozenAge is how long any frozen reading stands after it was
	// received before it reads as unknown, unless a newer frozen reading
	// repeats it: a ResetsAt further out, or none at all, does not keep it
	// standing longer. It is longer than FrozenMultipleDays, so the
	// high-priority rule can still apply, and it lets every frozen entry age
	// out and be evicted.
	MaxFrozenAge = 7 * 24 * time.Hour
	// FrozenMultipleDays is how long an agent must have been frozen before a
	// high-priority task it holds becomes takeover-eligible.
	FrozenMultipleDays = 48 * time.Hour
	// LimitedRemainingPct is the remaining share of a binding ccleft window
	// at or below which an otherwise ok account reads as limited.
	LimitedRemainingPct = 15
	// MaxIdentityLen bounds an identity's length in bytes.
	MaxIdentityLen = 200
	// MaxIdentities bounds how many identities a ledger holds. When it is
	// full, identities with nothing current are evicted to make room; if none
	// can be, a report for a new identity is refused.
	MaxIdentities = 4096
	// MaxClockSkew is how far in the future a report's time may be. A report
	// further ahead is refused: it would never go stale and no later report
	// could replace it.
	MaxClockSkew = 5 * time.Minute
)

// ParseState parses a report_usage state argument. Matching ignores case and
// surrounding space; an empty state is unknown.
func ParseState(s string) (State, error) {
	switch State(strings.ToLower(strings.TrimSpace(s))) {
	case StateOK:
		return StateOK, nil
	case StateLimited:
		return StateLimited, nil
	case StateFrozen:
		return StateFrozen, nil
	case StateUnknown, "":
		return StateUnknown, nil
	}
	return StateUnknown, fmt.Errorf("contributorusage: unknown state %q (want ok, limited, frozen or unknown)", s)
}

// Report is one usage reading. It carries neither an identity nor a source:
// the Ledger method that records it supplies both (see RecordSelf and
// RecordCCLeft), so nothing in a Report can claim hive-measured provenance or
// speak for another identity.
type Report struct {
	State      State
	ResetsAt   time.Time
	ReportedAt time.Time
}

// Status is an agent's effective usage at a moment.
type Status struct {
	Identity   string
	State      State
	ResetsAt   time.Time
	Source     Source
	ReportedAt time.Time
	// FrozenSince is when the ledger first received a frozen reading of the
	// current freeze run from Source; zero unless State is frozen. The run
	// survives unknown readings and ends on an ok or limited reading, or when
	// its last frozen reading lapses (see Ledger).
	FrozenSince time.Time
	// receivedAt is when the ledger received the reading, which bounds how
	// long a frozen reading stands (MaxFrozenAge).
	receivedAt time.Time
}

// Summary is the JSON shape usage takes in the contributor MCP's whoami and
// list_tasks results.
type Summary struct {
	State       State      `json:"state"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
	Source      Source     `json:"source,omitempty"`
	ReportedAt  *time.Time `json:"reported_at,omitempty"`
	FrozenSince *time.Time `json:"frozen_since,omitempty"`
}

// Summary renders the status as a Summary.
func (s Status) Summary() Summary {
	return Summary{
		State:       s.State,
		ResetsAt:    timePtr(s.ResetsAt),
		Source:      s.Source,
		ReportedAt:  timePtr(s.ReportedAt),
		FrozenSince: timePtr(s.FrozenSince),
	}
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// FromCCLeft maps a ccleft reading to a report, for display or inspection.
// A stale reading, or one that says nothing about the account's quota
// (rate-limited endpoint, missing credentials, unsupported login, measurement
// error), is unknown. Recording the result with RecordSelf files it as a
// self-report; only RecordCCLeft records a ccleft reading.
func FromCCLeft(r ccleft.Reading, now time.Time) Report {
	rep := Report{State: StateUnknown, ReportedAt: r.FetchedAt}
	if rep.ReportedAt.IsZero() {
		rep.ReportedAt = now
	}
	if r.Stale {
		return rep
	}
	switch r.State {
	case ccleft.StateOK:
		rep.State = StateOK
		for _, w := range r.Windows {
			if w.Binding && w.RemainingPct != nil && *w.RemainingPct <= LimitedRemainingPct {
				rep.State = StateLimited
				if w.ResetsAt != nil && w.ResetsAt.After(rep.ResetsAt) {
					rep.ResetsAt = *w.ResetsAt
				}
			}
		}
	case ccleft.StateLimited:
		// A resetting window is used up: no work until the last depleted
		// binding window resets. A provider can report limited while every
		// percentage window still has headroom (codex's limit_reached flag);
		// then the earliest binding reset is the best bound. A depleted
		// binding window whose reset is not known means the restore time is
		// not known: the reading is unknown rather than borrowing another
		// window's reset. With no reset at all the reading is unknown too,
		// never a top-up-only freeze: that would make any task with a due
		// date takeover-eligible at once.
		rep.State = StateFrozen
		var earliest time.Time
		depletedNoReset := false
		for _, w := range r.Windows {
			if !w.Binding {
				continue
			}
			if w.ResetsAt == nil {
				if w.Depleted() {
					depletedNoReset = true
				}
				continue
			}
			if w.Depleted() && w.ResetsAt.After(rep.ResetsAt) {
				rep.ResetsAt = *w.ResetsAt
			}
			if earliest.IsZero() || w.ResetsAt.Before(earliest) {
				earliest = *w.ResetsAt
			}
		}
		if depletedNoReset {
			rep.ResetsAt = time.Time{}
		} else if rep.ResetsAt.IsZero() {
			rep.ResetsAt = earliest
		}
		if rep.ResetsAt.IsZero() {
			rep.State = StateUnknown
		}
	case ccleft.StateExhausted:
		// A non-resetting pool is used up: only a top-up brings it back, so
		// there is no ResetsAt.
		rep.State = StateFrozen
	}
	return rep
}

// Ledger holds the latest usage reading per identity and source. It is safe
// for concurrent use.
type Ledger struct {
	mu         sync.Mutex
	staleAfter time.Duration
	now        func() time.Time
	entries    map[string]map[Source]*entry
}

// entry is one source's readings for an identity: the latest reading, and the
// latest reading that said something about the quota (not unknown). An
// unknown reading (a ccleft blip or a failed probe) does not replace known,
// so the last verdict keeps standing until it ages out, and a freeze run
// survives it. The run ends on an ok or limited reading or when its last
// frozen reading lapses.
type entry struct {
	latest Status
	known  Status
}

// NewLedger returns an empty ledger. staleAfter <= 0 means DefaultStaleAfter.
func NewLedger(staleAfter time.Duration) *Ledger {
	return NewLedgerAt(staleAfter, nil)
}

// NewLedgerAt is NewLedger with now as the ledger's clock: the time it
// stamps a reading's receipt with, which dates a freeze run and bounds how
// long a frozen reading stands. A caller with its own clock (the contributor
// queue's Options.Now) passes it so receipt and Status agree on the time.
// A nil now means time.Now.
func NewLedgerAt(staleAfter time.Duration, now func() time.Time) *Ledger {
	if staleAfter <= 0 {
		staleAfter = DefaultStaleAfter
	}
	if now == nil {
		now = time.Now
	}
	return &Ledger{staleAfter: staleAfter, now: now, entries: map[string]map[Source]*entry{}}
}

func validIdentity(id string) error {
	if id == "" {
		return fmt.Errorf("contributorusage: report has no identity")
	}
	if len(id) > MaxIdentityLen {
		return fmt.Errorf("contributorusage: identity longer than %d bytes", MaxIdentityLen)
	}
	if !utf8.ValidString(id) {
		return fmt.Errorf("contributorusage: identity is not valid UTF-8")
	}
	for _, r := range id {
		if unicode.IsSpace(r) || !unicode.IsPrint(r) {
			return fmt.Errorf("contributorusage: identity %q has a space or control character", id)
		}
	}
	return nil
}

// frozenAt reports whether a frozen reading is still in force at t: for
// MaxFrozenAge after it was received, and, if it has a ResetsAt, only until
// then.
func frozenAt(st Status, t time.Time) bool {
	if st.State != StateFrozen {
		return false
	}
	if t.Sub(st.receivedAt) > MaxFrozenAge {
		return false
	}
	return st.ResetsAt.IsZero() || t.Before(st.ResetsAt)
}

// evictLocked drops identities with nothing current at now, so a full ledger
// can take a new identity.
func (l *Ledger) evictLocked(now time.Time) {
	for id := range l.entries {
		if l.statusLocked(id, now).State == StateUnknown {
			delete(l.entries, id)
		}
	}
}

// RecordSelf stores an agent's own usage report and returns its effective
// status at receipt. reporter is the identity the report speaks for, and must
// be the authenticated identity of whoever made the report_usage call, never
// an argument of that call: an agent can only report its own usage. The
// report is filed as a self-report whatever produced it.
func (l *Ledger) RecordSelf(reporter string, r Report) (Status, error) {
	return l.record(reporter, SourceSelf, r)
}

// RecordCCLeft stores a reading the hive measured with ccleft for identity
// and returns its effective status at receipt. identity must be the identity
// whose account the hive probed to get r, and r must come from the hive's own
// probe, never from a request.
func (l *Ledger) RecordCCLeft(identity string, r ccleft.Reading) (Status, error) {
	return l.record(identity, SourceCCLeft, FromCCLeft(r, l.now()))
}

// record stores a reading from src. A reading older than the one already
// held for the same source is ignored. Every freeze run is dated from when
// the ledger received its first reading, never from the reading's own time,
// so neither a backdated report nor a ccleft FetchedAt (which a stale probe
// carries over from its last good fetch) can start the FrozenMultipleDays
// clock early, and FrozenSince is never later than the receipt it belongs to.
func (l *Ledger) record(identity string, src Source, r Report) (Status, error) {
	identity = strings.TrimSpace(identity)
	if err := validIdentity(identity); err != nil {
		return Status{}, err
	}
	state, err := ParseState(string(r.State))
	if err != nil {
		return Status{}, err
	}
	r.State = state
	if r.ReportedAt.IsZero() {
		return Status{}, fmt.Errorf("contributorusage: report has no time")
	}
	now := l.now()
	if r.ReportedAt.After(now.Add(MaxClockSkew)) {
		return Status{}, fmt.Errorf("contributorusage: report time %s is in the future", r.ReportedAt.UTC().Format(time.RFC3339))
	}
	if r.State != StateFrozen && r.State != StateLimited {
		r.ResetsAt = time.Time{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	bySource := l.entries[identity]
	if bySource == nil {
		if len(l.entries) >= MaxIdentities {
			l.evictLocked(now)
		}
		if len(l.entries) >= MaxIdentities {
			return Status{}, fmt.Errorf("contributorusage: ledger full (%d identities)", MaxIdentities)
		}
		bySource = map[Source]*entry{}
		l.entries[identity] = bySource
	}
	e := bySource[src]
	if e == nil || !r.ReportedAt.Before(e.latest.ReportedAt) {
		if e == nil {
			e = &entry{}
			bySource[src] = e
		}
		next := Status{Identity: identity, State: r.State, ResetsAt: r.ResetsAt, Source: src, ReportedAt: r.ReportedAt, receivedAt: now}
		if r.State == StateFrozen {
			// Continue the run only while its last frozen reading is still
			// in force: a freeze that lapsed has ended, and a new one starts
			// its own clock at receipt.
			next.FrozenSince = now
			if frozenAt(e.known, now) && !e.known.FrozenSince.IsZero() {
				next.FrozenSince = e.known.FrozenSince
			}
		}
		if r.State != StateUnknown {
			e.known = next
		}
		e.latest = next
	}
	return l.statusLocked(identity, now), nil
}

// Status returns the identity's effective usage at now: the current ccleft
// verdict if there is one, else the current self-report, else unknown. A
// source's verdict is its latest reading, or, when that is unknown, the last
// reading that was not, aged as usual.
func (l *Ledger) Status(identity string, now time.Time) Status {
	identity = strings.TrimSpace(identity)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.statusLocked(identity, now)
}

func (l *Ledger) statusLocked(identity string, now time.Time) Status {
	bySource := l.entries[identity]
	for _, src := range []Source{SourceCCLeft, SourceSelf} {
		e, ok := bySource[src]
		if !ok {
			continue
		}
		if eff := l.effective(e.latest, now); eff.State != StateUnknown {
			return eff
		}
		if eff := l.effective(e.known, now); eff.State != StateUnknown {
			return eff
		}
	}
	return Status{Identity: identity, State: StateUnknown}
}

// effective ages a stored reading: an ok or limited reading past staleAfter
// is unknown, and a frozen reading that is no longer in force (its ResetsAt
// passed, or MaxFrozenAge elapsed since it was received) is unknown until
// a fresh reading says otherwise.
func (l *Ledger) effective(st Status, now time.Time) Status {
	switch st.State {
	case StateFrozen:
		if !frozenAt(st, now) {
			return Status{Identity: st.Identity, State: StateUnknown}
		}
		return st
	case StateOK, StateLimited:
		if now.Sub(st.ReportedAt) > l.staleAfter {
			return Status{Identity: st.Identity, State: StateUnknown}
		}
		return st
	}
	return Status{Identity: st.Identity, State: StateUnknown}
}

// Task is what the takeover rule needs to know about the claimed task.
type Task struct {
	// HighPriority is true for a High (or higher) priority task.
	HighPriority bool
	// DueAt is the task's due date; zero when it has none.
	DueAt time.Time
}

// TakeoverEligible reports whether a claim held by an agent with status s may
// be taken over at now, and why. Only a frozen agent's claim is ever
// eligible: High priority and frozen for FrozenMultipleDays, or a due date
// before the quota resets (a frozen agent with no ResetsAt only comes back on
// a top-up, so any due date counts).
func TakeoverEligible(s Status, t Task, now time.Time) (bool, string) {
	if s.State != StateFrozen {
		return false, ""
	}
	if t.HighPriority && !s.FrozenSince.IsZero() && now.Sub(s.FrozenSince) >= FrozenMultipleDays {
		return true, fmt.Sprintf("high priority and holder frozen since %s", s.FrozenSince.UTC().Format(time.RFC3339))
	}
	if !t.DueAt.IsZero() {
		if s.ResetsAt.IsZero() {
			return true, fmt.Sprintf("due %s and holder frozen with no reset", t.DueAt.UTC().Format(time.RFC3339))
		}
		if t.DueAt.Before(s.ResetsAt) {
			return true, fmt.Sprintf("due %s before holder's usage resets at %s", t.DueAt.UTC().Format(time.RFC3339), s.ResetsAt.UTC().Format(time.RFC3339))
		}
	}
	return false, ""
}

// EffectiveClaim returns the claim as it stands once the holder's usage is
// taken into account, and why it changed: a live claim whose holder makes the
// task takeover-eligible expires at now, so Claim.Live reports it released.
// Any other claim is returned unchanged with an empty reason, including one
// whose holder is not s.Identity (compared ignoring case and surrounding
// space, as GitHub logins are): another agent's usage never releases it.
// s should be Ledger.Status for the claim's holder; the ledger, not this
// function, is where an identity is bound to the readings filed for it.
func EffectiveClaim(c issueclaim.Claim, s Status, t Task, now time.Time) (issueclaim.Claim, string) {
	if !c.Live(now) {
		return c, ""
	}
	if !strings.EqualFold(strings.TrimSpace(c.Identity), strings.TrimSpace(s.Identity)) {
		return c, ""
	}
	ok, why := TakeoverEligible(s, t, now)
	if ok {
		c.ExpiresAt = now
	}
	return c, why
}
