package autobalance

import (
	"fmt"
	"strings"
	"time"
)

// The one sentence at the top of the Flow panel (hivecommons/hive#28692). A
// person who reads nothing else must know from it whether to do anything, so
// it names one problem only: the first that holds, in the order of SayFlow.
// It reads the same whichever forge the work is on, so it says "change" for a
// pull request or a merge request.

// What the sentence is about, in the order they are looked at.
const (
	FlowSayBase      = "base"       // the base branch fails its checks
	FlowSayBudget    = "budget"     // the forge request budget is used up
	FlowSaySettling  = "settling"   // a restart, or the board is still being read
	FlowSayUpgrade   = "upgrade"    // the hive's own upgrade is being applied
	FlowSayUncounted = "uncounted"  // the one rule is off, so what is in work is not counted
	FlowSayPerson    = "person"     // too much waits for a person
	FlowSayMerging   = "merging"    // merges are under target, and this stage holds the most
	FlowSayReview    = "review"     // the same, for review
	FlowSayChecks    = "checks"     // the same, for the checks on a change
	FlowSayTooMuch   = "too-much"   // more in work than the limit
	FlowSayTooLittle = "too-little" // the workers run out of work
	FlowSayUnder     = "under"      // merges are under target for another reason
	FlowSayOver      = "over"       // merges are over target
	FlowSayOnTarget  = "on-target"

	flowSuggestSlower = " Suggest running producers less often."
	flowSuggestFaster = " Suggest running producers more often."
)

// FlowSentence is that sentence. About is one of the FlowSay constants.
type FlowSentence struct {
	About string `json:"about"`
	Line  string `json:"line"`
	// Source is how the hive knows: the measure, the time it covers and the
	// record it is from. Every sentence has one (flowSource). The page adds
	// when it was read.
	Source string `json:"source"`
}

// SayFlow picks the sentence. advise is false while the owner has the panel
// off: it then says how things are and suggests nothing.
func SayFlow(r FlowReadings, t FlowTargets, advise bool) FlowSentence {
	said := sayFlow(r, t, advise)
	said.Source = flowSource(said.About, r, t) + r.eachSource(said)
	return said
}

func sayFlow(r FlowReadings, t FlowTargets, advise bool) FlowSentence {
	under := t.MergesMin > 0 && r.MergedLastHour < t.MergesMin
	limit := ""
	if l := flowLimit(r, t); l != nil && under {
		limit = l.Stage
	}
	s := r.Stages
	switch {
	case r.BaseRed:
		return FlowSentence{About: FlowSayBase, Line: flowBaseRedLine(r.BaseRedDetail)}
	case r.Budget.UsedUp(r.Now):
		return FlowSentence{About: FlowSayBudget, Line: flowBudgetLine(r.Budget, r.Now)}
	case !r.StartedAt.IsZero() && r.Now.Before(r.StartedAt.Add(FlowRestartHold)):
		return FlowSentence{About: FlowSaySettling, Line: "The hive restarted a short while ago. The numbers settle within 20 minutes."}
	case r.Restoring || r.Stale:
		return FlowSentence{About: FlowSaySettling, Line: "The hive is still reading the repositories, so these numbers may be out of date."}
	case r.Upgrading:
		return FlowSentence{About: FlowSayUpgrade, Line: "An upgrade of the hive is being applied. It restarts when it lands, and the numbers settle within 20 minutes."}
	case r.NoHealth:
		return FlowSentence{About: FlowSayUncounted, Line: "The one rule is off, so what is in work is not counted."}
	case t.PersonMax > 0 && s.Person > t.PersonMax:
		return FlowSentence{About: FlowSayPerson, Line: flowCount(s.Person, "item waits", "items wait") + " for you."}
	case limit == FlowLimitReadyNotMerging:
		return FlowSentence{About: FlowSayMerging, Line: "Merging is the limit: " + flowCount(r.NotMoving.ReadyNotMerging, "change is", "changes are") + " approved but not merging."}
	case limit == FlowLimitMerge:
		return FlowSentence{About: FlowSayMerging, Line: "Merging is the limit: " + flowCount(s.Merging, "change is", "changes are") + " ready but not merged yet" + r.each(FlowLimitMerge) + "."}
	case limit == FlowLimitReview:
		return FlowSentence{About: FlowSayReview, Line: "Review is the limit: " + flowCount(s.Review, "change is", "changes are") + " in review" + r.each(FlowLimitReview) + "."}
	case limit == FlowLimitCI:
		// The split of the time, where Buzzsaw reports it, says more than a
		// job's wait beside a change's total, so it takes the sentence's place.
		wait := r.RunnerWait.line()
		if r.CISplit != nil {
			wait = r.CISplit.line()
		}
		return FlowSentence{About: FlowSayChecks, Line: "Checks are the limit: " + flowCount(s.CI, "change waits", "changes wait") + " for them" + r.each(FlowLimitCI) + "." + wait}
	case t.InWorkMax > 0 && r.InWork > t.InWorkMax:
		return FlowSentence{About: FlowSayTooMuch, Line: fmt.Sprintf("Too much in work: %d items against a limit of %d.", r.InWork, t.InWorkMax) + flowNext(r, t, advise)}
	case flowTooLittle(r, t) != "":
		return FlowSentence{About: FlowSayTooLittle, Line: "Too little in work: " + flowCount(r.InWork, "item", "items") + "." + flowNext(r, t, advise)}
	case under:
		return FlowSentence{About: FlowSayUnder, Line: fmt.Sprintf("Under target: %d merged in the last hour, the target is at least %d.", r.MergedLastHour, t.MergesMin)}
	case t.MergesMax > 0 && r.MergedLastHour > t.MergesMax:
		return FlowSentence{About: FlowSayOver, Line: fmt.Sprintf("More than the target: %d merged in the last hour. Nothing needs doing.", r.MergedLastHour)}
	case s.Person > 0:
		return FlowSentence{About: FlowSayOnTarget, Line: "On target. " + flowCount(s.Person, "item waits", "items wait") + " for you."}
	}
	return FlowSentence{About: FlowSayOnTarget, Line: "On target. Nothing needs you."}
}

// each is what the sentence adds when the stage it names is measured.
func (r FlowReadings) each(limit string) string {
	t, ok := r.Times[limit]
	if !ok {
		return ""
	}
	return ", " + flowAbout(t.Minutes) + " each"
}

// eachSource is where the times in a sentence are from, "" when it says none.
func (r FlowReadings) eachSource(said FlowSentence) string {
	limit := map[string]string{FlowSayMerging: FlowLimitMerge, FlowSayReview: FlowLimitReview, FlowSayChecks: FlowLimitCI}[said.About]
	out := ""
	// A change that is approved and does not merge is said without a time.
	if t, ok := r.Times[limit]; ok && strings.Contains(said.Line, r.each(limit)) {
		out = " " + t.words(map[string]string{FlowLimitMerge: "merging", FlowLimitReview: "review", FlowLimitCI: "checks"}[limit])
	}
	if said.About == FlowSayChecks {
		if r.CISplit != nil {
			out += r.CISplit.source()
		} else {
			out += r.RunnerWait.source()
		}
	}
	return out
}

// FlowWait is how long a job waits for a runner, in the one repository that is
// measured. A change has many jobs, some side by side, so it is said beside the
// time a change spends in checks and never taken off it.
type FlowWait struct {
	Repo        string  `json:"repo"`
	Minutes     float64 `json:"minutes"`
	Jobs        int     `json:"jobs"`
	WindowHours int     `json:"window_hours,omitempty"`
	Record      string  `json:"record"`
}

// FlowCISplit is how a change's time in checks divides, in the one repository
// that is measured: the part spent waiting for a runner and the part with a job
// running (hivecommons/hive#28911, from hivecommons/buzzsaw#561). The two need
// not sum to the whole: between attempts, with nothing queued and nothing
// running, time is neither. Where Buzzsaw reports it, it takes the place of
// FlowWait, which says a job's wait only because the split was not known.
type FlowCISplit struct {
	Repo           string  `json:"repo"`
	WallMinutes    float64 `json:"wall_minutes"`
	WaitingMinutes float64 `json:"waiting_minutes"`
	RunningMinutes float64 `json:"running_minutes"`
	Changes        int     `json:"changes"`
	WindowHours    int     `json:"window_hours,omitempty"`
	Record         string  `json:"record"`
}

// line is what the card's sentence says about it: both numbers are Buzzsaw's,
// off the same changes, so the one is honestly a part of the other.
func (c *FlowCISplit) line() string {
	if c == nil {
		return ""
	}
	return " In " + c.Repo + " a change spends " + flowAbout(c.WallMinutes) + " in checks, " + flowAbout(c.WaitingMinutes) + " of it waiting for a runner."
}

// source is where the split is from. The last sentence keeps the two parts from
// being read as wall minus waiting.
func (c *FlowCISplit) source() string {
	if c == nil {
		return ""
	}
	return fmt.Sprintf(" The split of checks: %s waiting for a runner and %s running, of %s in checks, medians of %s in %s%s, from %s. Waiting and running need not sum to the whole.",
		flowDuration(c.WaitingMinutes), flowDuration(c.RunningMinutes), flowBareMinutes(c.WallMinutes), flowCount(c.Changes, "change", "changes"), c.Repo, flowWindow(c.WindowHours), c.Record)
}

func (w *FlowWait) line() string {
	if w == nil {
		return ""
	}
	return " A job in " + w.Repo + " waits " + flowAbout(w.Minutes) + " for a runner."
}

func (w *FlowWait) source() string {
	if w == nil {
		return ""
	}
	return fmt.Sprintf(" A job's wait: median of %s in %s%s, from %s.", flowCount(w.Jobs, "job", "jobs"), w.Repo, flowWindow(w.WindowHours), w.Record)
}

// flowBudgetLine is the sentence about a used-up forge request budget
// (hivecommons/hive#28747). The clock is UTC and says so, as the repo's other
// copy about a forge reset does, so it is not read as the reader's own;
// without a known reset the sentence stops at the problem.
func flowBudgetLine(b *FlowBudget, now time.Time) string {
	line := "The hive has used up its requests to the forge."
	if b != nil && b.ResetAt != nil && now.Before(*b.ResetAt) {
		line += " It goes on at " + b.ResetAt.UTC().Format("15:04Z") + "."
	}
	return line
}

// flowBaseRedLine is the sentence about a red base branch
// (hivecommons/hive#28743). With a likely cause known it names it — "the
// operator reads the failing checks, finds the change that broke it" is what
// the sentence does for them — and where the cause is not known it stops at
// the problem.
func flowBaseRedLine(d *FlowBaseRed) string {
	line := "The base branch is failing its checks, so nothing can merge until that is fixed."
	if d != nil && d.Suspect != "" {
		line += " Probably " + d.Suspect + "."
	}
	return line
}

// flowNext ends the sentence about the work in progress: the suggestion, or why there is
// none right now.
func flowNext(r FlowReadings, t FlowTargets, advise bool) string {
	switch {
	case r.Drain:
		return " Producers are paused."
	case !advise:
		return ""
	case !r.LastChange.IsZero() && r.Now.Before(r.LastChange.Add(FlowCooldown)):
		return " How often producers run changed less than an hour ago, so wait for the effect."
	}
	switch AdviseFlow(r, t).State {
	case FlowSlower:
		return flowSuggestSlower
	case FlowFaster:
		return flowSuggestFaster
	}
	if r.InWork > t.InWorkMax && r.InWorkHourAgo != nil && r.InWork < *r.InWorkHourAgo {
		return " It is coming down."
	}
	return ""
}

// flowSource says where a sentence about one of the FlowSay subjects comes
// from. A subject without a case is a mistake TestSayFlowHasASource finds.
func flowSource(about string, r FlowReadings, t FlowTargets) string {
	const board = "the activity monitor"
	merged := fmt.Sprintf("%d merged in the last hour, from the hive's record of merges.", r.MergedLastHour)
	switch {
	case t.MergesMin > 0 && t.MergesMax > 0:
		merged += fmt.Sprintf(" The target is %d to %d.", t.MergesMin, t.MergesMax)
	case t.MergesMin > 0:
		merged += fmt.Sprintf(" The target is at least %d.", t.MergesMin)
	case t.MergesMax > 0:
		merged += fmt.Sprintf(" The target is at most %d.", t.MergesMax)
	}
	work := fmt.Sprintf("%d rows the hive can move now, from %s.", r.InWork, board)
	if t.InWorkMax > 0 {
		work += fmt.Sprintf(" The limit is %d.", t.InWorkMax)
	}
	if r.InWorkHourAgo != nil {
		work += fmt.Sprintf(" An hour ago it was %d.", *r.InWorkHourAgo)
	}
	switch about {
	case FlowSayBase:
		src := "A change in the primary repository fails only checks that fail on its base branch too, from the check results the hive read last."
		if d := r.BaseRedDetail; d != nil && d.Suspect != "" {
			src += " The likely cause is the change that merged the commit the failing run settled at, from the forge's own record of the commit."
		}
		return src
	case FlowSayBudget:
		if r.Budget != nil && r.Budget.Limit > 0 {
			return fmt.Sprintf("%d of %d requests left in this window, from the forge's own answer.", r.Budget.Remaining, r.Budget.Limit)
		}
		return "The requests left in this window, from the forge's own answer."
	case FlowSaySettling:
		if r.Restoring || r.Stale {
			return "The last scan of the repositories is not complete, from the hive's own scan."
		}
		return "The hive's own start time, " + r.StartedAt.UTC().Format("15:04") + " UTC."
	case FlowSayUpgrade:
		return "An upgrade is under way, from the hive's own record of it: the marker the upgrade writes, the hub's report of the roll, or the panel's own request."
	case FlowSayUncounted:
		return "The count of what is in work is the health line, which the one rule's summary of the board makes; the rule is off (decisions.one_rule.mode), from the hive's configuration."
	case FlowSayPerson:
		return fmt.Sprintf("%d rows wait for a person now, from %s. The target is at most %d.", r.Stages.Person, board, t.PersonMax)
	case FlowSayMerging, FlowSayReview, FlowSayChecks:
		s := r.Stages
		return merged + fmt.Sprintf(" Rows at each stage now, from %s: ready %d, being worked on %d, checks %d, review %d, merging %d, a person %d, stuck %d. Approved but not merging: %d.",
			board, s.Ready, s.Working, s.CI, s.Review, s.Merging, s.Person, s.Stuck, r.NotMoving.ReadyNotMerging)
	case FlowSayTooMuch:
		return work + fmt.Sprintf(" Issues opened in the last hour: %d by producers, %d by people, from the hive's record of new issues.", r.ByProducers, r.ByPeople)
	case FlowSayTooLittle:
		return work + fmt.Sprintf(" Too little is under %d%% of the limit. Ready for a worker: %d. ", flowFloorPct, r.Stages.Ready) + merged
	case FlowSayUnder, FlowSayOver:
		return merged
	case FlowSayOnTarget:
		return merged + " " + work + fmt.Sprintf(" %d wait for a person.", r.Stages.Person)
	}
	return ""
}
