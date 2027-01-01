package workflowmodel

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// This file holds time as a condition (hivecommons/hive#28728): how long
// an item has been in its state, schedules that let items move on, and
// freeze windows in which the hive moves nothing. Times come from the
// hive's own stage record, never from a forge's event history, and every
// clock time names its time zone.

// TimeSpec is a workflow's time declarations. A workflow without one
// declares no time condition, and its hash does not change.
type TimeSpec struct {
	// Zone is the IANA time zone every window's clock times are read in
	// ("America/New_York"). Required when any window is declared.
	Zone string `json:"zone,omitempty"`
	// Windows are named spans of time a rule can test with the
	// time.window fact, or that Freeze names.
	Windows []Window `json:"windows,omitempty"`
	// Freeze names the windows in which the hive moves no item on its own.
	// A person's act (a merge, a close, a hold, a hand-off) still shows.
	Freeze []string `json:"freeze,omitempty"`
	// RestartOnPush makes a new commit restart state.age: the age counts
	// from the later of entering the state and the head last changing.
	RestartOnPush bool `json:"restartOnPush,omitempty"`
}

// Window is one named span: either weekly (Days with an optional From/To
// clock range) or absolute (Start and End), never both.
type Window struct {
	ID string `json:"id"`
	// Days are the weekdays the window is open: mon, tue, wed, thu, fri,
	// sat, sun. Empty with From/To means every day.
	Days []string `json:"days,omitempty"`
	// From and To are "HH:MM" clock times in Zone; From is inclusive, To
	// exclusive. Empty From is 00:00, empty To is 24:00.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// Start and End bound an absolute window, inclusive and exclusive: an
	// RFC 3339 time, or "2006-01-02" / "2006-01-02T15:04" read in Zone.
	Start string `json:"start,omitempty"`
	End   string `json:"end,omitempty"`
}

// Fact types for time. A duration fact is compared with atLeast/under and
// a Go duration ("48h", "90m") or whole days ("2d"); a window fact is
// tested with in/outside and a window id.
const (
	FactDuration FactType = "duration"
	FactWindow   FactType = "window"
)

// Time operators.
const (
	OpAtLeast Op = "atLeast"
	OpUnder   Op = "under"
	OpIn      Op = "in"
	OpOutside Op = "outside"
)

// Time fact names.
const (
	FactStateAge   = "state.age"
	FactTimeWindow = "time.window"
)

// IsTimeFact reports whether the fact reads the clock.
func IsTimeFact(fact string) bool {
	ft := Facts[fact]
	return ft == FactDuration || ft == FactWindow
}

// Clock is what time conditions read. A zero time is unknown, and an
// unknown time is "not yet": a wait has not ended and no window is open.
type Clock struct {
	// Now is when the facts were observed.
	Now time.Time
	// EnteredAt is when the hive's stage record says the item entered its
	// current state.
	EnteredAt time.Time
	// HeadAt is when the stage record last saw the item's head change.
	HeadAt time.Time
}

// Timing is the compiled TimeSpec.
type Timing struct {
	Zone          *time.Location
	Windows       map[string]CompiledWindow
	Freeze        []string
	RestartOnPush bool
}

// CompiledWindow is a Window with its times parsed.
type CompiledWindow struct {
	ID       string
	Days     map[time.Weekday]bool // nil for an absolute window
	From, To int                   // minutes after local midnight
	Start    time.Time
	End      time.Time
	Absolute bool
}

var weekdays = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// ParseAge reads a state.age value: a Go duration or a whole number of
// days with a "d" suffix. It must be positive.
func ParseAge(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("%q is not a whole number of days", s)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, fmt.Errorf("%q is not a positive duration", s)
	}
	return d, nil
}

func parseClock(s string, def int) (int, error) {
	if s == "" {
		return def, nil
	}
	if s == "24:00" {
		return 24 * 60, nil
	}
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, fmt.Errorf("clock time %q is not HH:MM", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

func parseInstant(s string, loc *time.Location) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("time %q is not RFC 3339, 2006-01-02 or 2006-01-02T15:04", s)
}

// CompileTiming checks and compiles a TimeSpec. It returns every problem
// it finds, so an editor can show them at once.
func CompileTiming(ts *TimeSpec) (*Timing, []string) {
	if ts == nil {
		return nil, nil
	}
	var errs []string
	out := &Timing{Windows: map[string]CompiledWindow{}, RestartOnPush: ts.RestartOnPush}
	loc := time.UTC
	switch {
	case ts.Zone == "" && len(ts.Windows) > 0:
		errs = append(errs, "spec.time.zone must name the time zone the windows are read in")
	case ts.Zone != "":
		l, err := time.LoadLocation(ts.Zone)
		if err != nil {
			errs = append(errs, fmt.Sprintf("spec.time.zone %q is not a known time zone", ts.Zone))
		} else {
			loc = l
		}
	}
	out.Zone = loc
	for i, w := range ts.Windows {
		id := w.ID
		if id == "" {
			errs = append(errs, fmt.Sprintf("spec.time.windows[%d] has no id", i))
			continue
		}
		if _, dup := out.Windows[id]; dup {
			errs = append(errs, fmt.Sprintf("window %q is declared twice", id))
			continue
		}
		cw := CompiledWindow{ID: id}
		weekly := len(w.Days) > 0 || w.From != "" || w.To != ""
		absolute := w.Start != "" || w.End != ""
		switch {
		case weekly && absolute:
			errs = append(errs, fmt.Sprintf("window %q mixes weekly (days/from/to) and absolute (start/end) times", id))
			continue
		case absolute:
			cw.Absolute = true
			start, err1 := parseInstant(w.Start, loc)
			end, err2 := parseInstant(w.End, loc)
			if w.Start == "" || w.End == "" {
				errs = append(errs, fmt.Sprintf("window %q needs both start and end", id))
				continue
			}
			if err1 != nil || err2 != nil {
				for _, err := range []error{err1, err2} {
					if err != nil {
						errs = append(errs, fmt.Sprintf("window %q: %v", id, err))
					}
				}
				continue
			}
			if !end.After(start) {
				errs = append(errs, fmt.Sprintf("window %q ends before it starts", id))
				continue
			}
			cw.Start, cw.End = start, end
		case weekly:
			cw.Days = map[time.Weekday]bool{}
			for _, d := range w.Days {
				wd, ok := weekdays[strings.ToLower(strings.TrimSpace(d))]
				if !ok {
					errs = append(errs, fmt.Sprintf("window %q: day %q is not one of mon tue wed thu fri sat sun", id, d))
					continue
				}
				cw.Days[wd] = true
			}
			if len(w.Days) == 0 {
				for _, wd := range weekdays {
					cw.Days[wd] = true
				}
			}
			from, err1 := parseClock(w.From, 0)
			to, err2 := parseClock(w.To, 24*60)
			if err1 != nil || err2 != nil {
				for _, err := range []error{err1, err2} {
					if err != nil {
						errs = append(errs, fmt.Sprintf("window %q: %v", id, err))
					}
				}
				continue
			}
			if to <= from {
				errs = append(errs, fmt.Sprintf("window %q: to %s is not after from %s", id, w.To, w.From))
				continue
			}
			cw.From, cw.To = from, to
		default:
			errs = append(errs, fmt.Sprintf("window %q names no days, clock times or start and end", id))
			continue
		}
		out.Windows[id] = cw
	}
	for _, id := range ts.Freeze {
		if _, ok := out.Windows[id]; !ok {
			if !windowDeclared(ts, id) {
				errs = append(errs, fmt.Sprintf("spec.time.freeze names undeclared window %q", id))
			}
			continue
		}
		out.Freeze = append(out.Freeze, id)
	}
	return out, errs
}

func windowDeclared(ts *TimeSpec, id string) bool {
	for _, w := range ts.Windows {
		if w.ID == id {
			return true
		}
	}
	return false
}

// Open reports whether the window is open at now. A zero now is unknown:
// the second result is false.
func (w CompiledWindow) Open(now time.Time, loc *time.Location) (open, known bool) {
	if now.IsZero() {
		return false, false
	}
	if w.Absolute {
		return !now.Before(w.Start) && now.Before(w.End), true
	}
	local := now.In(loc)
	if !w.Days[local.Weekday()] {
		return false, true
	}
	minute := local.Hour()*60 + local.Minute()
	return minute >= w.From && minute < w.To, true
}

// InWindow reports whether the named window is open at now. An undeclared
// window or an unknown now is not known.
func (p *Profile) InWindow(id string, now time.Time) (open, known bool) {
	if p == nil || p.Time == nil {
		return false, false
	}
	w, ok := p.Time.Windows[id]
	if !ok {
		return false, false
	}
	return w.Open(now, p.Time.Zone)
}

// Frozen returns the first freeze window open at now, or "" when none is
// (or now is unknown).
func (p *Profile) Frozen(now time.Time) string {
	if p == nil || p.Time == nil {
		return ""
	}
	for _, id := range p.Time.Freeze {
		if open, known := p.InWindow(id, now); open && known {
			return id
		}
	}
	return ""
}

// StateAge is how long the item has been in its state: from EnteredAt,
// or from HeadAt when RestartOnPush is set and the head changed later.
// It is unknown when Now or the start is unknown, or the start is after Now.
func (p *Profile) StateAge(c Clock) (time.Duration, bool) {
	start := c.EnteredAt
	if p != nil && p.Time != nil && p.Time.RestartOnPush && c.HeadAt.After(start) {
		start = c.HeadAt
	}
	if c.Now.IsZero() || start.IsZero() || start.After(c.Now) {
		return 0, false
	}
	return c.Now.Sub(start), true
}

// HoldsTime evaluates a time predicate. An unknown time is "not yet":
// state.age atLeast is false and under is true; time.window in and
// outside are both false.
func (p *Profile) HoldsTime(pred Predicate, c Clock) bool {
	switch pred.Fact {
	case FactStateAge:
		want, err := ParseAge(pred.Value)
		if err != nil {
			return false
		}
		age, known := p.StateAge(c)
		switch pred.Op {
		case OpAtLeast:
			return known && age >= want
		case OpUnder:
			return !known || age < want
		}
	case FactTimeWindow:
		open, known := p.InWindow(pred.Value, c.Now)
		if !known {
			return false
		}
		switch pred.Op {
		case OpIn:
			return open
		case OpOutside:
			return !open
		}
	}
	return false
}

// DescribeTime renders a time fact's value as the evaluator saw it, for
// traces: the age ("49h0m0s", "unknown") or "open" / "closed" / "unknown".
func (p *Profile) DescribeTime(pred Predicate, c Clock) (string, bool) {
	switch pred.Fact {
	case FactStateAge:
		age, known := p.StateAge(c)
		if !known {
			return "unknown", true
		}
		return age.Truncate(time.Second).String(), true
	case FactTimeWindow:
		open, known := p.InWindow(pred.Value, c.Now)
		switch {
		case !known:
			return "unknown", true
		case open:
			return "open", true
		}
		return "closed", true
	}
	return "", false
}
