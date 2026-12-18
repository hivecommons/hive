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
//     until its quota is topped up).
//   - unknown: nothing trustworthy is known. Unknown never makes a claim
//     expire early: a missing or stale reading must not reap someone's work.
//
// # Sources
//
// A reading comes from ccleft where the hive can measure the agent's account
// (FromCCLeft), and from the agent's own report_usage call otherwise. A
// current ccleft reading outranks a self-report; a self-report is used only
// when ccleft has nothing current for that identity.
//
// # Takeover
//
// A frozen agent's claim expires early once the task is takeover-eligible
// under the Life Hub rule: the task is high priority and the agent has been
// frozen for multiple days, or the task is due before the agent's quota
// resets. EffectiveClaim applies that to an issueclaim.Claim so the existing
// claim reader releases the issue; an ok report restores the claim, because
// eligibility is computed from the latest status every time, never stored.
package contributorusage

import (
	"fmt"
	"strings"
	"sync"
	"time"

	ccleft "github.com/tuna-os/ccleft"

	"github.com/hivecommons/hive/pkg/issueclaim"
)

// State is an agent's usage state.
type State string

const (
	StateOK      State = "ok"
	StateLimited State = "limited"
	StateFrozen  State = "frozen"
	StateUnknown State = "unknown"
)

// Source names where a usage reading came from.
type Source string

const (
	SourceCCLeft Source = "ccleft"
	SourceSelf   Source = "self"
)

const (
	// DefaultStaleAfter is how long an ok or limited reading stands before it
	// reads as unknown. A frozen reading with a ResetsAt stands until then
	// instead, because a frozen agent may not be able to report again.
	DefaultStaleAfter = 6 * time.Hour
	// FrozenMultipleDays is how long an agent must have been frozen before a
	// high-priority task it holds becomes takeover-eligible.
	FrozenMultipleDays = 48 * time.Hour
	// LimitedRemainingPct is the remaining share of a binding ccleft window
	// at or below which an otherwise ok account reads as limited.
	LimitedRemainingPct = 15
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

// Report is one usage reading for an agent identity.
type Report struct {
	Identity   string
	State      State
	ResetsAt   time.Time
	Source     Source
	ReportedAt time.Time
}

// Status is an agent's effective usage at a moment.
type Status struct {
	Identity   string
	State      State
	ResetsAt   time.Time
	Source     Source
	ReportedAt time.Time
	// FrozenSince is when the current unbroken run of frozen readings from
	// Source began; zero unless State is frozen.
	FrozenSince time.Time
}

// Summary is the JSON shape usage takes in whoami and list results.
type Summary struct {
	State       State      `json:"state"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
	Source      Source     `json:"source,omitempty"`
	ReportedAt  *time.Time `json:"reported_at,omitempty"`
	FrozenSince *time.Time `json:"frozen_since,omitempty"`
}

// Summary renders the status for whoami and list results.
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

// FromCCLeft maps a ccleft reading to a report. A stale reading, or one that
// says nothing about the account's quota (rate-limited endpoint, missing
// credentials, unsupported login, measurement error), is unknown.
func FromCCLeft(identity string, r ccleft.Reading, now time.Time) Report {
	rep := Report{Identity: identity, State: StateUnknown, Source: SourceCCLeft, ReportedAt: r.FetchedAt}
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
		// binding window resets.
		rep.State = StateFrozen
		for _, w := range r.Windows {
			if w.Binding && w.Depleted() && w.ResetsAt != nil && w.ResetsAt.After(rep.ResetsAt) {
				rep.ResetsAt = *w.ResetsAt
			}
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
	entries    map[string]map[Source]Status
}

// NewLedger returns an empty ledger. staleAfter <= 0 means DefaultStaleAfter.
func NewLedger(staleAfter time.Duration) *Ledger {
	if staleAfter <= 0 {
		staleAfter = DefaultStaleAfter
	}
	return &Ledger{staleAfter: staleAfter, entries: map[string]map[Source]Status{}}
}

// Record stores a reading and returns the identity's effective status at the
// reading's time. A reading older than the one already held for the same
// source is ignored.
func (l *Ledger) Record(r Report) (Status, error) {
	r.Identity = strings.TrimSpace(r.Identity)
	if r.Identity == "" {
		return Status{}, fmt.Errorf("contributorusage: report has no identity")
	}
	if _, err := ParseState(string(r.State)); err != nil {
		return Status{}, err
	}
	if r.State == "" {
		r.State = StateUnknown
	}
	if r.Source != SourceCCLeft {
		r.Source = SourceSelf
	}
	if r.ReportedAt.IsZero() {
		return Status{}, fmt.Errorf("contributorusage: report has no time")
	}
	if r.State != StateFrozen && r.State != StateLimited {
		r.ResetsAt = time.Time{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	bySource := l.entries[r.Identity]
	if bySource == nil {
		bySource = map[Source]Status{}
		l.entries[r.Identity] = bySource
	}
	prev, had := bySource[r.Source]
	if !had || !r.ReportedAt.Before(prev.ReportedAt) {
		next := Status{Identity: r.Identity, State: r.State, ResetsAt: r.ResetsAt, Source: r.Source, ReportedAt: r.ReportedAt}
		if r.State == StateFrozen {
			next.FrozenSince = r.ReportedAt
			if had && prev.State == StateFrozen && !prev.FrozenSince.IsZero() {
				next.FrozenSince = prev.FrozenSince
			}
		}
		bySource[r.Source] = next
	}
	return l.statusLocked(r.Identity, r.ReportedAt), nil
}

// Status returns the identity's effective usage at now: the current ccleft
// reading if there is one, else the current self-report, else unknown.
func (l *Ledger) Status(identity string, now time.Time) Status {
	identity = strings.TrimSpace(identity)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.statusLocked(identity, now)
}

func (l *Ledger) statusLocked(identity string, now time.Time) Status {
	bySource := l.entries[identity]
	for _, src := range []Source{SourceCCLeft, SourceSelf} {
		st, ok := bySource[src]
		if !ok {
			continue
		}
		if eff := l.effective(st, now); eff.State != StateUnknown {
			return eff
		}
	}
	return Status{Identity: identity, State: StateUnknown}
}

// effective ages a stored reading: an ok or limited reading past staleAfter
// is unknown, and a frozen reading whose ResetsAt has passed is unknown until
// a fresh reading says otherwise.
func (l *Ledger) effective(st Status, now time.Time) Status {
	switch st.State {
	case StateFrozen:
		if !st.ResetsAt.IsZero() && !now.Before(st.ResetsAt) {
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
// taken into account: a live claim whose holder makes the task
// takeover-eligible expires at now, so Claim.Live reports it released. Any
// other claim is returned unchanged.
func EffectiveClaim(c issueclaim.Claim, s Status, t Task, now time.Time) issueclaim.Claim {
	if !c.Live(now) {
		return c
	}
	if ok, _ := TakeoverEligible(s, t, now); ok {
		c.ExpiresAt = now
	}
	return c
}
