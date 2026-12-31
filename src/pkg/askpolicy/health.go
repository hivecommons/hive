package askpolicy

import (
	"strconv"
	"time"
)

// Health is the one-line summary at the top of the activity monitor: how
// smoothly the hive is working. Every row is counted in one group
// (Row.Group), and each group on the line is a filter on the table.
type Health struct {
	// Moving: the hive is taking an automatic step, the row is in a queue that
	// ends by itself, or the hive is reading its facts again (Checking).
	Moving int `json:"moving"`
	// YourTurn is how many decisions wait for a person. It is the length of
	// the one list every "Your turn" surface counts, never a count of its own
	// (hivecommons/hive#28903).
	YourTurn int `json:"your_turn"`
	// Decisions splits YourTurn by the kind of question. Every kind is present.
	Decisions map[AskKind]int `json:"decisions"`
	// Parked is the part of YourTurn that asks only because the item is still
	// parked on GitHub.
	Parked int `json:"parked"`
	// WaitingOutside: rows waiting on something the hive does not do itself
	// and nobody is asked about: a blocker, an outside event, a step only a
	// person can take, or a park on GitHub that asks no question.
	WaitingOutside int `json:"waiting_outside"`
	// OwnerWaits is the part of WaitingOutside that needs a step only a person
	// can take, by kind.
	OwnerWaits map[OwnerWaitKind]int `json:"owner_waits"`
	// ParkedOutside is the part of WaitingOutside parked on GitHub.
	ParkedOutside int `json:"parked_outside"`
	// Stuck: rows on which the hive's steps are spent. The hive's own failure.
	Stuck int `json:"stuck"`
	// Held: rows a person put on hold. Not part of the line.
	Held int `json:"held"`
	// Checking is the part of Moving whose facts the hive is reading again
	// (hivecommons/hive#27710). The row says so itself.
	Checking int `json:"checking,omitempty"`
	// Failing is how many pull requests workers have been failing on for more
	// than FailingOverHours. Each is in another count too.
	Failing          int `json:"failing,omitempty"`
	FailingOverHours int `json:"failing_over_hours,omitempty"`
	// Line is the summary as one sentence.
	Line string `json:"line"`
}

// NoteFailing records n pull requests workers have been failing on for longer
// than over, and says so in the line once n is not zero
// (hivecommons/hive#28269). It asks nobody anything.
func (h *Health) NoteFailing(n int, over time.Duration) {
	if h == nil || n <= 0 {
		return
	}
	h.Failing, h.FailingOverHours = n, max(int(over.Hours()), 1)
	h.Line += " · Failing over " + strconv.Itoa(h.FailingOverHours) + " h " + strconv.Itoa(n)
}

// Group is the one place in the health line a row is counted.
type Group string

// The groups. A row on hold and a finished one are not on the line.
const (
	GroupNone           Group = ""
	GroupMoving         Group = "moving"
	GroupYourTurn       Group = "your-turn"
	GroupWaitingOutside Group = "waiting-outside"
	GroupStuck          Group = "stuck"
	GroupHeld           Group = "held"
)

// Row is what the health line reads of one row.
type Row struct {
	Outcome Outcome
	// YourTurn: a decision on this row waits for a person. The surface that
	// lists the decisions says so; the outcome alone does not, because an item
	// parked on GitHub may ask nothing.
	YourTurn bool
	// Checking: the hive is reading the row's facts again, so its outcome says
	// nothing yet.
	Checking bool
}

// Group is where the row is counted.
func (r Row) Group() Group {
	switch {
	case r.YourTurn:
		return GroupYourTurn
	case r.Checking:
		return GroupMoving
	}
	switch r.Outcome.State {
	case StateMoving:
		return GroupMoving
	case StateStuck:
		return GroupStuck
	case StateHeld:
		return GroupHeld
	case StateOutsideWait, StateOwnerWait, StateParked, StateAsks:
		return GroupWaitingOutside
	}
	return GroupNone
}

// Summarise counts the rows into the health line. yourTurn is the outcome of
// each decision on the "Your turn" list: the line's number is its length, so
// it cannot differ from the list's.
func Summarise(rows []Row, yourTurn []Outcome) Health {
	h := Health{YourTurn: len(yourTurn), Decisions: map[AskKind]int{}, OwnerWaits: map[OwnerWaitKind]int{}}
	for _, k := range AskKinds {
		h.Decisions[k] = 0
	}
	for _, k := range OwnerWaitKinds {
		h.OwnerWaits[k] = 0
	}
	for _, o := range yourTurn {
		switch {
		case o.Asks():
			h.Decisions[o.Ask.Kind]++
		case o.State == StateParked:
			h.Parked++
		}
	}
	for _, r := range rows {
		switch r.Group() {
		case GroupMoving:
			h.Moving++
			if r.Checking {
				h.Checking++
			}
		case GroupWaitingOutside:
			h.WaitingOutside++
			if r.Outcome.State == StateParked {
				h.ParkedOutside++
			} else if r.Outcome.Wait != nil {
				h.OwnerWaits[r.Outcome.Wait.Kind]++
			}
		case GroupStuck:
			h.Stuck++
		case GroupHeld:
			h.Held++
		}
	}
	h.Line = "Moving " + strconv.Itoa(h.Moving) + " · Your turn " + strconv.Itoa(h.YourTurn) +
		" · Waiting on something else " + strconv.Itoa(h.WaitingOutside) + " · Stuck " + strconv.Itoa(h.Stuck)
	return h
}
