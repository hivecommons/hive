package askpolicy

import (
	"strconv"
	"time"
)

// Health is the one-line summary at the top of the activity monitor: how
// smoothly the hive is working. Every number is a count of rows by their
// Outcome, so the line and the rows cannot disagree, and each is a filter on
// the table (the Filter* values).
type Health struct {
	// YourTurn is the count the "Your turn" button shows: the rows with a
	// decision pending for the owner. It is read from the same list as the
	// button, the menu badge and the Flow card (NoteYourTurn), never counted
	// here by outcome (hivecommons/hive#28903).
	YourTurn int `json:"your_turn"`
	// Moving: the hive is taking an automatic step, the row is in a queue
	// that ends by itself, or the hive is still reading its facts.
	Moving int `json:"moving"`
	// Decisions counts the rows that ask, by kind. Every kind is present.
	Decisions map[AskKind]int `json:"decisions"`
	// OwnerWaits counts the rows that need a step only the owner can take
	// outside the hive, by kind. They ask nothing, so they count under
	// WaitingOutside.
	OwnerWaits map[OwnerWaitKind]int `json:"owner_waits"`
	// WaitingOutside: rows waiting on something that is not a decision for
	// the owner: a named outside party, a step outside the hive, or a release
	// on GitHub.
	WaitingOutside int `json:"waiting_outside"`
	// Stuck: rows on which the hive's steps are spent. The hive's own failure.
	Stuck int `json:"stuck"`
	// Parked: rows still parked on GitHub for something the rule does not
	// ask about. Counted in WaitingOutside; the number names what is left to
	// release.
	Parked int `json:"parked"`
	// Held: rows a person put on hold. Not part of the line.
	Held int `json:"held"`
	// Failing is how many pull requests workers have been failing on for more
	// than FailingOverHours. Each is in another count too.
	Failing          int `json:"failing,omitempty"`
	FailingOverHours int `json:"failing_over_hours,omitempty"`
	// Line is the summary as one sentence.
	Line string `json:"line"`
}

// NoteYourTurn records the number the "Your turn" button shows and words it
// at the head of the line (hivecommons/hive#28903).
func (h *Health) NoteYourTurn(n int) {
	if h == nil {
		return
	}
	h.YourTurn = max(n, 0)
	h.rebuild()
}

// NoteChecking counts n rows the hive is still checking under Moving
// (hivecommons/hive#28903); the line has no "Checking" part.
func (h *Health) NoteChecking(n int) {
	if h == nil || n <= 0 {
		return
	}
	h.Moving += n
	h.rebuild()
}

// NoteFailing records n pull requests workers have been failing on for longer
// than over, and says so in the line once n is not zero
// (hivecommons/hive#28269). It asks nobody anything.
func (h *Health) NoteFailing(n int, over time.Duration) {
	if h == nil || n <= 0 {
		return
	}
	h.Failing, h.FailingOverHours = n, max(int(over.Hours()), 1)
	h.rebuild()
}

// rebuild words the line from the counts.
func (h *Health) rebuild() {
	h.Line = "Your turn " + strconv.Itoa(h.YourTurn) + " · Moving " + strconv.Itoa(h.Moving) +
		" · Waiting on something else " + strconv.Itoa(h.WaitingOutside) + " · Stuck " + strconv.Itoa(h.Stuck)
	if h.Failing > 0 {
		h.Line += " · Failing over " + strconv.Itoa(h.FailingOverHours) + " h " + strconv.Itoa(h.Failing)
	}
}

// The filters behind the health counts (the tracker's `health` filter).
const (
	FilterMoving         = "moving"
	FilterWaitingOutside = "waiting-outside"
	FilterStuck          = "stuck"
)

// Summarise counts outcomes into the health line.
func Summarise(outcomes []Outcome) Health {
	h := Health{Decisions: map[AskKind]int{}, OwnerWaits: map[OwnerWaitKind]int{}}
	for _, k := range AskKinds {
		h.Decisions[k] = 0
	}
	for _, k := range OwnerWaitKinds {
		h.OwnerWaits[k] = 0
	}
	for _, o := range outcomes {
		switch o.State {
		case StateAsks:
			if o.Ask != nil {
				h.Decisions[o.Ask.Kind]++
			}
		case StateOwnerWait:
			if o.Wait != nil {
				h.OwnerWaits[o.Wait.Kind]++
				h.WaitingOutside++
			}
		case StateParked:
			h.Parked++
			h.WaitingOutside++
		case StateOutsideWait:
			h.WaitingOutside++
		case StateMoving:
			h.Moving++
		case StateStuck:
			h.Stuck++
		case StateHeld:
			h.Held++
		}
	}
	h.rebuild()
	return h
}

// Filter reports whether an outcome belongs to a health filter.
func (o Outcome) Filter(filter string) bool {
	switch filter {
	case FilterMoving:
		return o.State == StateMoving
	case FilterWaitingOutside:
		return o.State == StateOutsideWait || o.State == StateOwnerWait || o.State == StateParked
	case FilterStuck:
		return o.State == StateStuck
	}
	return false
}
