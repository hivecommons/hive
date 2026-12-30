package askpolicy

import (
	"strconv"
	"strings"
	"time"
)

// Health is the one-line summary at the top of the activity monitor: how
// smoothly the hive is working. Every number is a count of rows by their
// Outcome, so the line and the rows cannot disagree, and each is a filter on
// the table (the Filter* values).
type Health struct {
	// Moving: the hive is taking an automatic step, or the row is in a queue
	// that ends by itself.
	Moving int `json:"moving"`
	// WaitingForYou is Decisions and OwnerWaits together.
	WaitingForYou int `json:"waiting_for_you"`
	// Decisions counts the rows that ask, by kind. Every kind is present.
	Decisions map[AskKind]int `json:"decisions"`
	// OwnerWaits counts the plain "Waiting for you" rows, by kind.
	OwnerWaits map[OwnerWaitKind]int `json:"owner_waits"`
	// WaitingOutside: rows waiting on something named that is neither the
	// owner nor the hive.
	WaitingOutside int `json:"waiting_outside"`
	// Stuck: rows on which the hive's steps are spent. The hive's own failure.
	Stuck int `json:"stuck"`
	// Parked: rows still parked on GitHub for something the rule does not
	// ask about. They wait on a person until the park is lifted, so they are
	// counted in WaitingForYou; the number names what is left to release.
	Parked int `json:"parked"`
	// Held: rows a person put on hold. Not part of the line.
	Held int `json:"held"`
	// Checking: rows whose facts the hive is still reading — a fact past its
	// named maximum age that this build could not re-read. Not part of the
	// outcome counts: the row offers nothing until a fresh fact lands
	// (hivecommons/hive#27710).
	Checking int `json:"checking,omitempty"`
	// Failing is how many pull requests workers have been failing on for more
	// than FailingOverHours. Each is in another count too.
	Failing          int `json:"failing,omitempty"`
	FailingOverHours int `json:"failing_over_hours,omitempty"`
	// Line is the summary as one sentence.
	Line string `json:"line"`
}

// NoteChecking records n rows the hive is still checking and says so in the
// line once n is not zero (hivecommons/hive#27710).
func (h *Health) NoteChecking(n int) {
	if h == nil || n <= 0 {
		return
	}
	h.Checking = n
	h.Line += " · Checking " + strconv.Itoa(n)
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

// The filters behind the health counts (the tracker's `health` filter).
const (
	FilterMoving         = "moving"
	FilterWaitingForYou  = "waiting-for-you"
	FilterWaitingOutside = "waiting-outside"
	FilterStuck          = "stuck"
)

// askShort is the few words a decision kind gets in the line.
var askShort = map[AskKind]string{
	AskPRSecurity:        "security",
	AskPRUntrustedAuthor: "outside contributor",
	AskIssueTriage:       "triage",
	AskIssueChoice:       "choice",
	AskPRHiveMayNotMerge: "merge is yours",
}

// Summarise counts outcomes into the health line.
func Summarise(outcomes []Outcome) Health {
	h := Health{Decisions: map[AskKind]int{}, OwnerWaits: map[OwnerWaitKind]int{}}
	for _, k := range AskKinds {
		h.Decisions[k] = 0
	}
	for _, k := range OwnerWaitKinds {
		h.OwnerWaits[k] = 0
	}
	other := 0
	for _, o := range outcomes {
		switch o.State {
		case StateAsks:
			if o.Ask != nil {
				h.Decisions[o.Ask.Kind]++
				h.WaitingForYou++
			}
		case StateOwnerWait:
			if o.Wait != nil {
				h.OwnerWaits[o.Wait.Kind]++
				h.WaitingForYou++
				other++
			}
		case StateParked:
			h.Parked++
			h.WaitingForYou++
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
	var parts []string
	for _, k := range AskKinds {
		if n := h.Decisions[k]; n > 0 {
			parts = append(parts, askShort[k]+" "+strconv.Itoa(n))
		}
	}
	if other > 0 {
		parts = append(parts, "only you can do "+strconv.Itoa(other))
	}
	if h.Parked > 0 {
		parts = append(parts, "still parked "+strconv.Itoa(h.Parked))
	}
	line := "Moving " + strconv.Itoa(h.Moving) + " · Waiting for you " + strconv.Itoa(h.WaitingForYou)
	if len(parts) > 0 {
		line += " (" + strings.Join(parts, ", ") + ")"
	}
	line += " · Waiting on something else " + strconv.Itoa(h.WaitingOutside) + " · Stuck " + strconv.Itoa(h.Stuck)
	h.Line = line
	return h
}

// Filter reports whether an outcome belongs to a health filter.
func (o Outcome) Filter(filter string) bool {
	switch filter {
	case FilterMoving:
		return o.State == StateMoving
	case FilterWaitingForYou:
		return o.State == StateAsks || o.State == StateOwnerWait || o.State == StateParked
	case FilterWaitingOutside:
		return o.State == StateOutsideWait
	case FilterStuck:
		return o.State == StateStuck
	}
	return false
}
