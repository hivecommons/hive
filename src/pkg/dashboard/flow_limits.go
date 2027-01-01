package dashboard

import (
	"strconv"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/repoweight"
)

// flowNotMovingRefs caps the rows one reason names, so a payload stays small
// and the activity monitor's search stays within what one line reads.
const flowNotMovingRefs = 50

// flowNotMoving counts, from the rows of the stage tracker's own answer, the
// work that is finished or nearly finished and does not move, by reason
// (hivecommons/hive#28745). No second rule: a row counts once, under the
// first reason that fits, in the order of the issue's table, and the refs it
// names are the rows the number is made of. Rows on hold are paused on
// purpose and rows still being checked state nothing the panel may rely on,
// so neither counts.
func flowNotMoving(resp *StageTrackerResponse, now time.Time) autobalance.FlowNotMoving {
	var out autobalance.FlowNotMoving
	count := func(reason string, it StageTrackerItem) {
		switch reason {
		case autobalance.FlowNotMovingReadyNotMerging:
			out.ReadyNotMerging++
			if age := flowReadySince(it, now); age > out.OldestReady {
				out.OldestReady = age
			}
		case autobalance.FlowNotMovingAICreditLine:
			out.AICreditLine++
		case autobalance.FlowNotMovingFailedChecks:
			out.FailedChecks++
		case autobalance.FlowNotMovingConflicts:
			out.Conflicts++
		case autobalance.FlowNotMovingDuplicates:
			out.Duplicates++
		case autobalance.FlowNotMovingDisconnected:
			out.Disconnected++
		default:
			return
		}
		if out.Refs == nil {
			out.Refs = map[string][]string{}
		}
		if len(out.Refs[reason]) < flowNotMovingRefs {
			out.Refs[reason] = append(out.Refs[reason], it.Repo+"#"+strconv.Itoa(it.Number))
		}
	}
	for _, i := range stageTrackerRowIndices(resp.Items) {
		if reason := flowNotMovingReason(&resp.Items[i], now); reason != "" {
			count(reason, resp.Items[i])
		}
	}
	return out
}

// flowNotMovingReason is why a row that is nearly finished does not move, ""
// when it moves. The first that fits.
func flowNotMovingReason(it *StageTrackerItem, now time.Time) string {
	row := it.Simple
	if row == nil || row.Checking {
		return ""
	}
	state := askpolicy.StateMoving
	if row.Outcome != nil {
		state = askpolicy.State(row.Outcome.State)
	}
	if state == askpolicy.StateHeld || state == askpolicy.StateDone {
		return ""
	}
	// The hive's own verdict is ready: the one rule's next step is the
	// merge itself, and the change has been open past the wait. Not read
	// from labels: lgtm and approved are one setup's way to merge.
	if row.Outcome != nil && row.Outcome.Step == string(askpolicy.StepMerge) && flowReadySince(*it, now) >= autobalance.FlowReadyWait {
		return autobalance.FlowNotMovingReadyNotMerging
	}
	// A commit credits an AI tool: a check only a message rewrite clears
	// fails (MessageRewriteCheck — the squash sign-off check, or the
	// sibling repositories' shared check name), and the fix lane rewrites
	// the messages.
	if it.Kind == "pr" && it.CIActivity != nil && ghpkg.MessageRewriteCheck(it.CIActivity.ChecksFailing) != "" {
		return autobalance.FlowNotMovingAICreditLine
	}
	// A check fails on the head: the hive re-runs a flaky one, up to its
	// limit, and the fix lane takes the rest.
	if it.Kind == "pr" && it.CIActivity != nil && len(it.CIActivity.ChecksFailing) > 0 {
		return autobalance.FlowNotMovingFailedChecks
	}
	// The head conflicts with, or is behind, its base: the update path
	// rebases it, up to its limit.
	if it.ConflictsWithBase {
		return autobalance.FlowNotMovingConflicts
	}
	// Two changes for one issue: the merge queue kept both, and a person
	// closes one.
	if it.MergeGate != nil && it.MergeGate.DuplicateOf > 0 {
		return autobalance.FlowNotMovingDuplicates
	}
	// Parked after workers left it without a pull request: the loop guard
	// spent the issue's turns and asked the owner (simpleKeepUnmoved). A
	// disconnect must not count as a failed attempt
	// (hivecommons/hive#28632), so a number here says that rule or the
	// park beneath it needs a look.
	if it.Kind == "issue" && it.workerUnmoved {
		return autobalance.FlowNotMovingDisconnected
	}
	return ""
}

// flowMarkReported marks the items "Not moving" counts already, so the card does
// not say one twice as an old item (hivecommons/hive#28911). items are the rows'
// own, in the same order.
func flowMarkReported(items []autobalance.FlowItem, rows []StageTrackerItem, now time.Time) []autobalance.FlowItem {
	for _, i := range stageTrackerRowIndices(rows) {
		items[i].Reported = flowNotMovingReason(&rows[i], now) != ""
	}
	return items
}

// flowLimitEvery is how long the times in the card's sentence stand. The board
// is built far more often than they move.
const flowLimitEvery = 5 * time.Minute

// flowLimitTimes is how long items stay at the stages the sentence can name as
// the limit, by its FlowLimit name, and how long a job waits for a runner. What
// is not measured is not there.
func flowLimitTimes(s *Server, resp *StageTrackerResponse, now time.Time) (map[string]autobalance.FlowTime, *autobalance.FlowWait) {
	s.flowHistory() // opens the record
	c := &s.flow.limits
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.times == nil || now.Sub(c.at) >= flowLimitEvery {
		c.at, c.times = now, map[string]autobalance.FlowTime{}
		v := autobalance.ViewFlowStages(autobalance.FlowFilter{}, flowMonitorStops, flowRecordItems(resp), s.flow.record.Standing(), s.flow.record.Lines(now.Add(-flowStageSpan)), nil, nil, autobalance.FlowStageRules{}, now)
		limits := map[string]string{flowStopCI: autobalance.FlowLimitCI, flowStopReview: autobalance.FlowLimitReview, flowStopMerging: autobalance.FlowLimitMerge}
		for _, stage := range v.Stages {
			if limit := limits[stage.Label]; limit != "" && stage.Time != nil {
				c.times[limit] = *stage.Time
			}
		}
	}
	return c.times, flowRunnerWait(s, now)
}

// flowRunnerWait is how long a job waits for a runner in the one repository
// Buzzsaw measures, nil without a fresh answer. A change has many jobs, some
// side by side, so it is never taken off the time a change spends in CI.
func flowRunnerWait(s *Server, now time.Time) *autobalance.FlowWait {
	panel, readAt := s.buzzsaw.last()
	measured := readBuzzsawStages(panel, readAt)
	if measured.wait == nil || flowBuzzsawStale(readAt, now) {
		return nil
	}
	w := measured.wait
	return &autobalance.FlowWait{Repo: measured.repo, Minutes: w.Minutes, Jobs: w.Samples, WindowHours: flowHours(w), Record: w.Record}
}

// flowCISplit is how a change's time in checks divides in the one repository
// Buzzsaw measures: the part waiting for a runner and the part running. Nil
// without a fresh answer that carries the split; a Buzzsaw older than the
// field (hivecommons/buzzsaw#561) serves none, and the card keeps to a job's
// wait. The card does not say the split before the field is there.
func flowCISplit(s *Server, now time.Time) *autobalance.FlowCISplit {
	panel, readAt := s.buzzsaw.last()
	measured := readBuzzsawStages(panel, readAt)
	if measured.split == nil || flowBuzzsawStale(readAt, now) {
		return nil
	}
	return measured.split
}

// flowBuzzsawStale: an answer older than two readings says nothing about now.
func flowBuzzsawStale(readAt, now time.Time) bool {
	cfg, _ := loadBuzzsawConfig()
	return now.After(readAt.Add(2 * cfg.Refresh))
}

func flowHours(st *repoweight.Stage) int { return int(st.Window.Hours() + 0.5) }
