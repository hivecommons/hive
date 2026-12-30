package dashboard

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Where the time goes, and what comes back (hivecommons/hive#28367). Both
// charts read the log of stage changes (stagelabels.Store.Moves). An issue is
// followed until its pull request opens; from then on the pull request is, so
// no hour is counted twice.

const (
	flowColumnStage = iota
	flowColumnNext
	flowColumnTimes
)

const (
	// flowMovesBefore is how far before the window moves are read, to know
	// where an item stood when it began.
	flowMovesBefore     = 31 * 24 * time.Hour
	flowMovesBeforeDays = "31"
	// flowHourStep is the precision hours are shown in.
	flowHourStep = 0.1
	// flowTimesNamed is the last return of a pull request that has a band of
	// its own.
	flowTimesNamed = 3
)

// flowStage is a stage of these charts, in the order of the pipeline.
type flowStage int

const (
	flowStageNone flowStage = iota
	flowStageClaimed
	flowStageWriting
	flowStageFixing
	flowStageCI
	flowStageReviewed
	flowStagePerson
	flowStageMerge
)

// flowStageBands names the stages. Their size is a total; the definition gets
// the usual length of one stay added.
var flowStageBands = map[flowStage]FlowNode{
	flowStageClaimed:  {ID: "claimed", Label: "Claimed", Tone: flowToneSource, Definition: "A worker holds the issue and has not opened a pull request yet."},
	flowStageWriting:  {ID: "writing", Label: "Pull request being written", Tone: flowToneSource, Definition: "The worker has started a pull request for the issue and has not opened it yet."},
	flowStageFixing:   {ID: "fixing", Label: "Being fixed", Tone: flowToneWaiting, Definition: "It went back for a fix: red checks, a conflict, or a review that asked for changes. The hive, a worker or its author has it."},
	flowStageCI:       {ID: "ci", Label: "CI, or waiting for a review", Tone: flowToneSource, Definition: "Its checks run, or it waits for a reviewer. The hive has one stage for both."},
	flowStageReviewed: {ID: "reviewed", Label: "Reviewed", Tone: flowToneSource, Definition: "Its reviews are in and it is not admitted to a merge yet."},
	flowStagePerson:   {ID: "person", Label: "Needs a person", Tone: flowToneWaiting, Definition: "A person has to decide something."},
	flowStageMerge:    {ID: "merge", Label: "Merge queue", Tone: flowToneGood, Definition: "Admitted, soaking, waiting for a person to merge it, or in the merge queue."},
}

// flowStageOrder is the stages from first to last, as bands of a column.
func flowStageOrder(column int) []FlowNode {
	var out []FlowNode
	for stage := flowStageClaimed; stage <= flowStageMerge; stage++ {
		out = append(out, flowStageBand(stage, column))
	}
	return out
}

func flowStageBand(stage flowStage, column int) FlowNode {
	band := flowStageBands[stage]
	band.Column = column
	return band
}

var (
	flowNextOn    = FlowNode{ID: "on", Column: flowColumnNext, Label: "Went on", Tone: flowToneGood, Definition: "Its next stage was a later one."}
	flowNextLeft  = FlowNode{ID: "left", Column: flowColumnNext, Label: "Merged or closed", Tone: flowToneGood, Definition: "It left the pipeline from here."}
	flowNextBack  = FlowNode{ID: "back", Column: flowColumnNext, Label: "Came back", Tone: flowToneWaiting, Definition: "Its next stage was an earlier one, or a fix."}
	flowNextStill = FlowNode{ID: "still", Column: flowColumnNext, Label: "Still there", Tone: flowToneOther, Definition: "It had not moved on at the end of this time."}
)

// flowStay is one stay of an item at a stage. to is flowStageNone for an item
// that left; still is set while it has not moved.
type flowStay struct {
	stage, to  flowStage
	start, end time.Time
	still      bool
	back       bool
}

type flowTrail struct {
	repo  string
	issue bool
	// whole is false when the first move on record is not the item's first.
	whole bool
	stays []flowStay
}

// flowIssueStage reports a stage that only an issue can have.
func flowIssueStage(s stagelabels.Stage) bool {
	return s != stagelabels.None && s.Applies(stagelabels.IssueItem) && !s.Applies(stagelabels.PRItem)
}

func flowStageOf(s stagelabels.Stage, issue bool) flowStage {
	if issue {
		switch s {
		case stagelabels.Claimed:
			return flowStageClaimed
		case stagelabels.PRInProgress:
			return flowStageWriting
		}
		return flowStageNone
	}
	switch s {
	case stagelabels.Fixing, stagelabels.NeedsAuthor, stagelabels.ReturnedToContributor, stagelabels.AdoptedByHive:
		return flowStageFixing
	case stagelabels.ReviewPending:
		return flowStageCI
	case stagelabels.Reviewed:
		return flowStageReviewed
	case stagelabels.NeedsDecision:
		return flowStagePerson
	case stagelabels.AwaitingMergeAdmission, stagelabels.ReadyForHumanMerge, stagelabels.PreMergeSoak, stagelabels.MergeQueue:
		return flowStageMerge
	}
	return flowStageNone
}

// flowTrails turns the moves into stays, per item. An item whose pull request
// is known to have closed left then, also when its last stage lingers.
func flowTrails(in flowInputs) map[string]*flowTrail {
	closed := map[string]time.Time{}
	for _, pr := range in.PRs {
		at := pr.ClosedAt
		if at.IsZero() {
			at = pr.MergedAt
		}
		if !at.IsZero() {
			closed[workFlowKey(in.Qualify(effectivePRRepo(pr)), pr.Number)] = at
		}
	}
	moves := map[string][]stagelabels.Move{}
	trails := map[string]*flowTrail{}
	for _, m := range in.Moves {
		repo, number, ok := strings.Cut(m.Key, "#")
		if !ok || !in.selected(repo) || !m.At.Before(in.To) {
			continue
		}
		key := strings.ToLower(in.Qualify(repo)) + "#" + number
		if trails[key] == nil {
			trails[key] = &flowTrail{repo: repo, whole: m.From == stagelabels.None}
		}
		t := trails[key]
		t.issue = t.issue || flowIssueStage(m.From) || flowIssueStage(m.To)
		moves[key] = append(moves[key], m)
	}
	for key, t := range trails {
		for _, m := range moves[key] {
			to := flowStageOf(m.To, t.issue)
			if m.From == stagelabels.CoveredByPR && m.To == stagelabels.PRInProgress {
				to = flowStageNone // a worker is back on the open pull request, which is followed itself
			}
			if n := len(t.stays); n > 0 && t.stays[n-1].still {
				last := &t.stays[n-1]
				if last.stage == to {
					continue
				}
				last.still, last.end, last.to = false, m.At, to
				last.back = to != flowStageNone && to < last.stage
				switch {
				case !t.issue || to != flowStageNone || m.To == stagelabels.None:
				case m.To == stagelabels.CoveredByPR:
					last.to = flowStageCI // its pull request took over
				default:
					last.back = true // the claim was given up
				}
			}
			if to != flowStageNone {
				t.stays = append(t.stays, flowStay{stage: to, start: m.At, still: true})
			}
		}
		n := len(t.stays)
		if n == 0 || !t.stays[n-1].still {
			continue
		}
		last := &t.stays[n-1]
		last.end = in.To
		if at, ok := closed[key]; ok && !t.issue && at.Before(in.To) {
			last.still, last.end = false, at
			if at.Before(last.start) {
				last.end = last.start
			}
		}
	}
	return trails
}

func (s flowStay) next() FlowNode {
	switch {
	case s.still:
		return flowNextStill
	case s.back:
		return flowNextBack
	case s.to == flowStageNone:
		return flowNextLeft
	}
	return flowNextOn
}

// hours is how long the stay lasted within the window.
func (s flowStay) hours(from, to time.Time) float64 {
	start, end := s.start, s.end
	if start.Before(from) {
		start = from
	}
	if end.After(to) {
		end = to
	}
	return max(0, end.Sub(start).Hours())
}

func buildStageTimeFlow(in flowInputs) FlowChart {
	c := FlowChart{ID: "stage-time", Title: "Where the time goes", Unit: "hour", Units: "hours",
		Columns: []string{"Stage", "What came next"}, Nodes: []FlowNode{}, Paths: []FlowPath{},
		Caption: "Every hour that a claimed issue or an open pull request spent at a stage " + in.period() + ", added up. Time an issue waits before somebody claims it is not here, and neither is an item that had not moved for " + flowMovesBeforeDays + " days before.",
		Source:  "The hive's record of every stage change.", Notes: flowMoveNotes(in)}
	b := newFlowBuilder()
	hours, lengths := map[flowStage]float64{}, map[flowStage][]float64{}
	total := 0.0
	items, whole := 0, 0
	trails := flowTrails(in)
	for _, t := range trails {
		here := false
		for _, stay := range t.stays {
			h := stay.hours(in.From, in.To)
			if h <= 0 {
				continue
			}
			hours[stay.stage] += h
			total += h
			lengths[stay.stage] = append(lengths[stay.stage], stay.end.Sub(stay.start).Hours())
			here = true
		}
		if here {
			items++
			if t.whole {
				whole++
			}
		}
	}
	bands := map[flowStage]FlowNode{}
	for stage, stays := range lengths {
		band := flowStageBand(stage, flowColumnStage)
		band.Definition += " " + flowStayLength(stays)
		bands[stage] = band
	}
	for _, t := range trails {
		for _, stay := range t.stays {
			if h := stay.hours(in.From, in.To); h > 0 {
				b.add(h, bands[stay.stage], stay.next())
			}
		}
	}
	most := flowStageNone
	for stage := flowStageClaimed; stage <= flowStageMerge; stage++ {
		if hours[stage] > hours[most] {
			most = stage
		}
	}
	b.into(&c, nil, append(flowStageOrder(flowColumnStage), flowNextOn, flowNextLeft, flowNextBack, flowNextStill))
	for i := range c.Paths {
		c.Paths[i].Value = max(flowHourStep, math.Round(c.Paths[i].Value/flowHourStep)*flowHourStep)
	}
	if total == 0 {
		c.Headline = "No stage changes on record for this time."
		return c
	}
	c.Coverage = []FlowCoverage{{Known: float64(whole), Total: float64(items), Of: "issues and pull requests", What: "have their whole path on record"}}
	c.Headline = fmt.Sprintf("Most time went to \"%s\": %.0f of %.0f hours, %.0f%%. %s", flowStageBands[most].Label, hours[most], total, hours[most]/total*100, flowStayLength(lengths[most]))
	return c
}

// flowStayLength says how long one stay usually is.
func flowStayLength(hours []float64) string {
	m := workFlowMedian(hours)
	if m == nil {
		return ""
	}
	if len(hours) == 1 {
		return "One stay, of " + flowHoursWord(*m) + "."
	}
	return fmt.Sprintf("%s, half of them shorter than %s.", flowCount(len(hours), "stay", "stays"), flowHoursWord(*m))
}

func flowHoursWord(h float64) string {
	const minutes, day = 60, 24
	switch {
	case h < 1:
		return fmt.Sprintf("%.0f min", max(1, h*minutes))
	case h < 2*day:
		return fmt.Sprintf("%.0f h", h)
	}
	return fmt.Sprintf("%.0f days", h/day)
}

func buildReturnsFlow(in flowInputs) FlowChart {
	c := FlowChart{ID: "returns", Title: "What came back", Unit: "return", Units: "returns",
		Columns: []string{"Came back from", "To", "For the pull request"}, Nodes: []FlowNode{}, Paths: []FlowPath{},
		Caption: "Every move of a pull request to an earlier stage or into a fix " + in.period() + ". One pull request can come back several times. One that had not moved for " + flowMovesBeforeDays + " days before is not here.",
		Source:  "The hive's record of every stage change.", Notes: flowMoveNotes(in)}
	b := newFlowBuilder()
	var prs, returned, returns, whole int
	type way struct{ from, to flowStage }
	ways := map[way]int{}
	for _, t := range flowTrails(in) {
		if t.issue {
			continue
		}
		here, back, times := false, false, 0
		for _, stay := range t.stays {
			here = here || stay.hours(in.From, in.To) > 0
			if !stay.back {
				continue
			}
			times++
			if stay.end.Before(in.From) {
				continue
			}
			from, to := flowStageBand(stay.stage, flowColumnStage), flowStageBand(stay.to, flowColumnNext)
			from.Definition, to.Definition = "The stage a pull request fell back from. "+from.Definition, "The stage it fell back to. "+to.Definition
			b.add(1, from, to, flowTimeOf(times))
			ways[way{stay.stage, stay.to}]++
			returns++
			back = true
		}
		if here || back {
			prs++
			if t.whole {
				whole++
			}
		}
		if back {
			returned++
		}
	}
	order := append(flowStageOrder(flowColumnStage), flowStageOrder(flowColumnNext)...)
	for n := 1; n <= flowTimesNamed; n++ {
		order = append(order, flowTimeOf(n))
	}
	b.into(&c, nil, order)
	if prs == 0 {
		c.Headline = "No stage changes of pull requests on record for this time."
		return c
	}
	c.Coverage = []FlowCoverage{{Known: float64(whole), Total: float64(prs), Of: "pull requests", What: "have their whole path on record"}}
	if returns == 0 {
		c.Headline = "None of " + flowCount(prs, "pull request", "pull requests") + " came back."
		return c
	}
	most, n := way{}, 0
	for w, times := range ways {
		if times > n || times == n && (w.from < most.from || w.from == most.from && w.to < most.to) {
			most, n = w, times
		}
	}
	c.Headline = fmt.Sprintf("%d of %s came back at least once, %s. Most often from \"%s\" to \"%s\": %d of %s.", returned, flowCount(prs, "pull request", "pull requests"), flowPercent(returned, prs), flowStageBands[most.from].Label, flowStageBands[most.to].Label, n, flowCount(returns, c.Unit, c.Units))
	return c
}

func flowTimeOf(n int) FlowNode {
	band := FlowNode{ID: "first", Column: flowColumnTimes, Label: "First time", Tone: flowToneOther, Definition: "It had not come back before, as far as the record goes."}
	switch {
	case n == 2:
		band.ID, band.Label, band.Definition = "second", "Second time", "It had come back once before."
	case n >= flowTimesNamed:
		band.ID, band.Label, band.Tone, band.Definition = "more", "Third time or later", flowToneLost, "It had come back at least twice before."
	}
	return band
}

// flowMoveNotes says from when on the record is complete.
func flowMoveNotes(in flowInputs) []string {
	if in.MovesFrom.IsZero() || !in.MovesFrom.After(in.From) {
		return nil
	}
	return []string{fmt.Sprintf("Every stage change is kept since %s. From before that the hive has only the last %d of each item that was still in the pipeline then, so the numbers are too low.", in.MovesFrom.UTC().Format("2 Jan 2006, 15:04 UTC"), stagelabels.HistoryLimit)}
}
