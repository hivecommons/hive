package doctor

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Volume limits. These are the requirement the role exists under: the origin
// of the feature is a joke about pointing an agent with credentials at a hive
// and letting it spam issues. Bounds that are not named constants are bounds
// somebody will silently raise, so both live here and both are rendered into
// the policy and the kick from these values.
const (
	// MaxWritesPerRun bounds how many issues or comments one doctor run may
	// add. A run that finds four distinct problems reports the three it can
	// act on and names the fourth in its output for a person to file.
	MaxWritesPerRun = 3
	// MaxWritesPerDay bounds one hive's accepted doctor writes in a UTC day,
	// across every run. A doctor run by a different contributor on the same
	// hive shares this budget because the issue tracker is the resource being
	// protected, not the contributor.
	MaxWritesPerDay = 10
)

// OutcomeKind is what Filer did with a report.
type OutcomeKind string

const (
	// OutcomeFiled means a new issue was opened.
	OutcomeFiled OutcomeKind = "filed"
	// OutcomeCommented means an existing open issue on the same signal was
	// found and the report was posted there instead of opening a duplicate.
	OutcomeCommented OutcomeKind = "commented"
	// OutcomeRefused means nothing was written: a cap was reached.
	OutcomeRefused OutcomeKind = "refused"
)

// ExistingIssue is one open issue the duplicate search found.
type ExistingIssue struct {
	Number int
	URL    string
}

// Sink is the small surface the doctor's filer needs from wherever issues
// live. It is deliberately three methods: search by signal key, open, comment.
// The filer owns every policy decision (dedupe, caps, payload validation); the
// sink only performs the write it is told to perform.
type Sink interface {
	// FindOpen returns the open issue tracking signalKey, or nil when there
	// is none. An error means the search could not be completed, which Filer
	// treats as "do not file" rather than risk a duplicate.
	FindOpen(ctx context.Context, signalKey string) (*ExistingIssue, error)
	// Create opens an issue for payload.
	Create(ctx context.Context, payload Payload) (ExistingIssue, error)
	// Comment posts payload's report on an existing issue.
	Comment(ctx context.Context, issue ExistingIssue, payload Payload) error
}

// Outcome is what Filer did and why. Reason is set for every outcome so a
// caller can print it without reconstructing the decision.
type Outcome struct {
	Kind   OutcomeKind
	Reason string
	Issue  ExistingIssue
}

// Filer applies the duplicate rule and the two volume caps around a Sink.
//
// A Filer is per hive: the daily budget it enforces is the hive's, so one
// Filer must not be shared between hives. A run is one diagnosis session; call
// BeginRun before each.
type Filer struct {
	sink   Sink
	now    func() time.Time
	ledger DayLedger

	runWrites int
	day       string
	dayWrites int
}

// NewFiler returns a Filer using the wall clock and no day ledger. The per-run
// cap is enforced; the per-day cap is per process. Use NewFilerWithLedger to
// make the daily cap survive a run boundary.
func NewFiler(sink Sink) *Filer {
	return NewFilerWithLedger(sink, time.Now, nil)
}

// NewFilerWithClock returns a Filer using now for its day rollover, so tests
// can cross a day boundary without sleeping.
func NewFilerWithClock(sink Sink, now func() time.Time) *Filer {
	return NewFilerWithLedger(sink, now, nil)
}

// NewFilerWithLedger returns a Filer whose daily count is persisted through
// ledger. A doctor run is a separate process, so without a ledger every run
// would start the day at zero; a relay that runs the doctor should pass a
// FileLedger.
func NewFilerWithLedger(sink Sink, now func() time.Time, ledger DayLedger) *Filer {
	if now == nil {
		now = time.Now
	}
	return &Filer{sink: sink, now: now, ledger: ledger}
}

// BeginRun starts a new diagnosis session: the per-run budget resets, the
// per-day budget does not.
func (f *Filer) BeginRun() {
	f.runWrites = 0
}

// WritesThisRun reports how many writes the current run has made.
func (f *Filer) WritesThisRun() int { return f.runWrites }

// WritesToday reports how many writes the hive has accepted today.
func (f *Filer) WritesToday() int {
	f.rollDay()
	return f.dayWrites
}

// File routes one report: validate, enforce the caps, search for a duplicate,
// then comment on it or open a new issue.
//
// An invalid payload is an error, not a refusal: it is a bug in the caller,
// and it must not consume budget or reach the sink.
func (f *Filer) File(ctx context.Context, payload Payload) (Outcome, error) {
	if f == nil || f.sink == nil {
		return Outcome{Kind: OutcomeRefused, Reason: "hive doctor has no issue sink configured"}, nil
	}
	if err := payload.Validate(); err != nil {
		return Outcome{Kind: OutcomeRefused, Reason: err.Error()}, err
	}
	if err := f.rollDayErr(); err != nil {
		return Outcome{Kind: OutcomeRefused, Reason: err.Error()}, err
	}

	if f.runWrites >= MaxWritesPerRun {
		return Outcome{
			Kind:   OutcomeRefused,
			Reason: fmt.Sprintf("hive doctor reached its cap of %d writes per run; not filing %q — report it in the run output for a person to file", MaxWritesPerRun, payload.Signal),
		}, nil
	}
	if f.dayWrites >= MaxWritesPerDay {
		return Outcome{
			Kind:   OutcomeRefused,
			Reason: fmt.Sprintf("hive doctor reached its cap of %d writes per day on this hive; not filing %q — the next run may file it after the UTC day rolls over", MaxWritesPerDay, payload.Signal),
		}, nil
	}

	existing, err := f.sink.FindOpen(ctx, payload.SignalKey())
	if err != nil {
		return Outcome{Kind: OutcomeRefused, Reason: fmt.Sprintf("could not search for an existing issue on %q: %v", payload.Signal, err)}, err
	}
	if existing != nil {
		if err := f.sink.Comment(ctx, *existing, payload); err != nil {
			return Outcome{Kind: OutcomeRefused, Reason: fmt.Sprintf("could not comment on #%d: %v", existing.Number, err)}, err
		}
		f.runWrites++
		f.dayWrites++
		return Outcome{
			Kind:   OutcomeCommented,
			Reason: fmt.Sprintf("an open issue already tracks %q on this hive; added this run's evidence to #%d instead of opening a duplicate", payload.Signal, existing.Number) + f.persistDay(),
			Issue:  *existing,
		}, nil
	}

	created, err := f.sink.Create(ctx, payload)
	if err != nil {
		return Outcome{Kind: OutcomeRefused, Reason: fmt.Sprintf("could not file %q: %v", payload.Signal, err)}, err
	}
	f.runWrites++
	f.dayWrites++
	return Outcome{
		Kind:   OutcomeFiled,
		Reason: fmt.Sprintf("filed %q as #%d (%d of %d this run, %d of %d today)", payload.Signal, created.Number, f.runWrites, MaxWritesPerRun, f.dayWrites, MaxWritesPerDay) + f.persistDay(),
		Issue:  created,
	}, nil
}

// persistDay writes the day count through the ledger, if one is configured.
// A save failure does not undo a write that already happened; it is reported in
// the outcome so the next run can be refused rather than overrun silently.
func (f *Filer) persistDay() string {
	if f.ledger == nil {
		return ""
	}
	if err := f.ledger.Save(f.day, f.dayWrites); err != nil {
		return fmt.Sprintf(" (warning: could not persist the daily filing count: %v)", err)
	}
	return ""
}

// rollDay resets the daily counter when the UTC day changed. UTC is the day
// boundary because the doctor reports to a public tracker shared across time
// zones, and a local-midnight budget would let a travelling contributor file
// two days' worth in one.
func (f *Filer) rollDay() {
	_ = f.rollDayErr()
}

// rollDayErr is rollDay with the ledger read's error, so File can fail closed:
// a daily budget that cannot be read must not be treated as an empty one.
func (f *Filer) rollDayErr() error {
	day := f.now().UTC().Format("2006-01-02")
	if day == f.day {
		return nil
	}
	f.day = day
	f.dayWrites = 0
	if f.ledger != nil {
		writes, err := f.ledger.Load(day)
		if err != nil {
			return fmt.Errorf("hive doctor could not read its daily filing ledger: %w", err)
		}
		f.dayWrites = writes
	}
	return nil
}

// SignalTitleMatches reports whether an issue title is for signal on a hive.
// Sinks that search by title (a forge without body search) can use it; it is
// exported so the rule is shared rather than reimplemented in a sink.
func SignalTitleMatches(title, signal string) bool {
	return strings.HasPrefix(strings.TrimSpace(title), TitlePrefix+strings.TrimSpace(signal)+":")
}
