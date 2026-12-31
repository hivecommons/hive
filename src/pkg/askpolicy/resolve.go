package askpolicy

import (
	"strconv"
	"strings"
)

// Stuck is an unfinished item on which every automatic step that applies has
// reached its bound, the hand-off to the adjudicator included. It is the
// hive's own failure: listed and counted apart ("Stuck: N"), never a question
// and never a decide pill. The owner can still open the item and act.
type Stuck struct {
	// Obstacle is what the hive could not clear: "CI is red".
	Obstacle string `json:"obstacle"`
	// Tried lists the steps taken, in plain words and a fixed order: "re-ran
	// CI 3 times", "sent it to be fixed", "handed it to the adjudicator".
	Tried []string `json:"tried"`
}

// Line is the sentence a stuck row shows.
func (s Stuck) Line() string {
	line := "Stuck: " + s.Obstacle
	if len(s.Tried) > 0 {
		line += " (tried " + strings.Join(s.Tried, ", ") + ")"
	}
	return line
}

// StuckOf reports the stuck state with the default settings; nil when the
// item still has a step, asks, waits for the owner, is held or is finished.
func StuckOf(f Facts, tried Tried) *Stuck { return DefaultSettings().StuckOf(f, tried) }

// StuckOf is the stuck state under s.
func (s Settings) StuckOf(f Facts, tried Tried) *Stuck {
	if f.Finished || f.Held || s.Decide(f) != nil || OwnerWaitOf(f) != nil {
		return nil
	}
	step := s.NextStep(f, tried)
	if step.Kind != StepNone {
		return nil
	}
	return &Stuck{Obstacle: step.Why, Tried: triedList(tried)}
}

// triedWords says what a step was, in the past tense, for a stuck row.
var triedWords = map[StepKind]string{
	StepRerunCI:               "re-ran CI",
	StepRebase:                "updated the branch",
	StepAskAuthor:             "asked the author",
	StepSendToFixLane:         "sent it to be fixed",
	StepAdopt:                 "took it over",
	StepRedispatch:            "offered it to a worker again",
	StepReleaseClaim:          "released the claim",
	StepOpenPRFromBranch:      "tried to open the pull request",
	StepRecheckDependency:     "checked what it waits for",
	StepCheckRequestedChanges: "checked the requested changes",
	StepDismissStaleReview:    "tried to dismiss the stale review",
	StepProposeChoice:         "wrote a proposal",
	StepCloseSuperseded:       "tried to close it",
	StepRetryRead:             "read it again",
	StepEscalate:              "handed it to the adjudicator",
}

// triedList words the steps taken, in the order the set lists them: "re-ran
// CI 3 times", "sent it to be fixed". A count the hive did not keep (a
// producer that only knows its budget is spent, StepsSpent) is left out.
func triedList(tried Tried) []string {
	var out []string
	for _, k := range StepKinds {
		n, words := tried[k], triedWords[k]
		if n <= 0 || words == "" {
			continue
		}
		if n > 1 && n < stepsSpentCount {
			words += " " + strconv.Itoa(n) + " times"
		}
		out = append(out, words)
	}
	return out
}

// State is which of the five things an item is doing.
type State string

// The states. Exactly one holds for any item.
const (
	// StateDone: finished, nothing to show.
	StateDone State = "done"
	// StateHeld: a person's hold.
	StateHeld State = "held"
	// StateAsks: a person owes one of the five decisions.
	StateAsks State = "asks"
	// StateOwnerWait: a plain "Waiting for you" line.
	StateOwnerWait State = "waiting-for-you"
	// StateOutsideWait: the hive waits on something named that is neither the
	// owner nor its own work: a blocker, an outside event, a red base branch.
	StateOutsideWait State = "waiting-outside"
	// StateMoving: the hive is taking, or about to take, an automatic step.
	StateMoving State = "moving"
	// StateStuck: the hive's steps are spent.
	StateStuck State = "stuck"
	// StateParked is not an answer of Resolve. A surface sets it when the
	// rule says nobody is asked and the item is still parked on GitHub: until
	// the park is lifted the item waits on a person, and the surface says so
	// truthfully in place of claiming the hive is moving it.
	StateParked State = "parked"
)

// Outcome is the one answer about an item. Every surface (the labels on
// GitHub, the tracker row, the decision endpoints, "Let hive decide", the
// health summary) is derived from it.
type Outcome struct {
	State State `json:"state"`
	// Ask is set when State is StateAsks, Wait when StateOwnerWait, Stuck when
	// StateStuck, Step when StateMoving or StateOutsideWait.
	Ask   *Ask       `json:"ask,omitempty"`
	Wait  *OwnerWait `json:"wait,omitempty"`
	Step  *Step      `json:"step,omitempty"`
	Stuck *Stuck     `json:"stuck,omitempty"`
}

// Asks reports whether a person owes a decision.
func (o Outcome) Asks() bool { return o.State == StateAsks && o.Ask != nil }

// Line is the one sentence that says where the item is.
func (o Outcome) Line() string {
	switch {
	case o.Ask != nil:
		return o.Ask.Reason
	case o.Wait != nil:
		return o.Wait.Line()
	case o.Stuck != nil:
		return o.Stuck.Line()
	case o.Step != nil:
		return StepLine(*o.Step)
	}
	return ""
}

// StepLine words a step for a row: "The hive is re-running CI: CI is red".
func StepLine(s Step) string {
	verb := stepVerbs[s.Kind]
	if verb == "" {
		return s.Why
	}
	if s.Why == "" || s.Why == whyOnOffer {
		return verb // the offer is the whole of it
	}
	if on, ok := strings.CutPrefix(s.Why, whyBlocked); ok && s.Kind == StepWait {
		return "Waiting for " + on
	}
	return verb + ": " + s.Why
}

var stepVerbs = map[StepKind]string{
	StepRerunCI:               "The hive is re-running CI",
	StepRebase:                "The hive is updating the branch",
	StepAskAuthor:             "The hive asked the author",
	StepSendToFixLane:         "The hive sent it back to be fixed",
	StepAdopt:                 "The hive is taking it over",
	StepRedispatch:            "The hive is offering it to a worker again",
	StepReleaseClaim:          "The hive is releasing the claim",
	StepExtendClaim:           "The hive is keeping the claim",
	StepOpenPRFromBranch:      "The hive is opening the pull request",
	StepRecheckDependency:     "The hive is checking what it waits for",
	StepCheckRequestedChanges: "The hive is checking the requested changes",
	StepDismissStaleReview:    "The hive is clearing the stale review",
	StepProposeChoice:         "The hive is writing a proposal",
	StepCloseSuperseded:       "The hive is closing it",
	StepRetryRead:             "The hive is reading it again",
	StepMerge:                 "In the merge queue",
	StepDispatch:              "On offer to workers",
	StepWait:                  "Waiting",
	StepEscalate:              "The hive handed it to its adjudicator",
}

// Resolve is the one answer about an item with the default settings.
func Resolve(f Facts, tried Tried) Outcome { return DefaultSettings().Resolve(f, tried) }

// Resolve composes Decide, OwnerWaitOf, NextStep and StuckOf into the one
// Outcome, in that precedence: a decision outranks a plain wait, which
// outranks anything the hive would do itself.
func (s Settings) Resolve(f Facts, tried Tried) Outcome {
	if f.Finished {
		return Outcome{State: StateDone}
	}
	if f.Held {
		return Outcome{State: StateHeld}
	}
	if ask := s.Decide(f); ask != nil {
		return Outcome{State: StateAsks, Ask: ask}
	}
	if wait := OwnerWaitOf(f); wait != nil {
		return Outcome{State: StateOwnerWait, Wait: wait}
	}
	step := s.NextStep(f, tried)
	if step.Kind == StepNone {
		return Outcome{State: StateStuck, Stuck: &Stuck{Obstacle: step.Why, Tried: triedList(tried)}}
	}
	state := StateMoving
	// A finished pull request that waits for the issue it closes waits on
	// something outside it too.
	onIssue := f.Kind != KindIssue && strings.HasPrefix(step.Why, whyBlocked)
	if step.Kind == StepWait && (outsideWait(f) || onIssue) {
		state = StateOutsideWait
	}
	return Outcome{State: state, Step: &step}
}

// outsideWait reports a wait on something that is neither the owner nor the
// hive's own work.
func outsideWait(f Facts) bool {
	if f.Kind == KindIssue {
		return strings.TrimSpace(f.BlockedOn) != ""
	}
	// A stuck check nothing of the hive's re-runs is not motion either.
	return f.BaseRed || strings.TrimSpace(f.SharedCIFailure) != "" ||
		(f.CI == CIPending && strings.TrimSpace(f.StuckCheck) != "" && !f.StuckCheckRerun)
}
