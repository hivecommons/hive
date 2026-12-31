package dashboard

import (
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
)

// The Flow panel's hourly summary (hivecommons/hive#28750): one plain entry
// per hour, written once from the readings the panel shows and sent as a
// notification when the owner asks for it. The entry's own wording is
// SummarizeFlowHour in pkg/autobalance; this file holds the dashboard side,
// beside flow_balance.go whose flowControl builds the readings.

// flowHourTitle is the title of the hourly summary when it is sent.
const flowHourTitle = "Hive: the last hour"

// flowHourOpen is the open count the hour's entry records. The rest of the
// flow holds its readings while the board is stale or still restoring what
// it had before a restart (flowHeld, flowLimit), and flowBoardOpen answers
// nil for the same states; the entry is written once, so an unread board
// must not write a permanent 0 open into it.
func flowHourOpen(r autobalance.FlowReadings) *int {
	if r.Restoring || r.Stale {
		return nil
	}
	return &r.Open
}

// flowRecordHour writes the entry of the hour that just ended, sends it when
// notifications.flow_summary asks for that, notes what this build saw for the
// hour now running, and lists the entries of the last day. The entry is
// written from the same readings as the panel, at the first build after the
// hour ends; merges are counted inside the hour itself, and the hour's changes
// are the change log's entries inside it.
func flowRecordHour(h *flowHistory, deps *Dependencies, r autobalance.FlowReadings, want autobalance.FlowTargets,
	c *StageTrackerFlowControl, budgetOut bool, merged func(from, to time.Time) int) []autobalance.FlowHour {
	// The changes are read before CloseHour takes the history's lock, which
	// the build callback runs under.
	start := r.Now.UTC().Truncate(time.Hour).Add(-time.Hour)
	changes := h.ChangesBetween(start, start.Add(time.Hour))
	entry, added := h.CloseHour(r.Now, func(start time.Time) autobalance.FlowHour {
		end := start.Add(time.Hour)
		return autobalance.FlowHour{
			Merged: merged(start, end), TargetMin: want.MergesMin, TargetMax: want.MergesMax, Average: c.MergedAverage,
			Open: flowHourOpen(r), OpenHourAgo: r.OpenHourAgo, Limit: autobalance.AdviseFlow(r, want).Limit,
			// A process that started after the hour began did not see all of it.
			Restarted: !r.StartedAt.IsZero() && r.StartedAt.After(start),
			BaseRed:   r.BaseRed, BudgetOut: budgetOut, Changes: changes,
		}
	})
	if added {
		flowSendHour(deps, entry)
	}
	h.SeeHour(r.Now, r.BaseRed, budgetOut)
	return h.Hours(r.Now)
}

// flowSendHour sends one new entry through the notification channels when the
// owner asked for it: every hour, or only an hour under the target. Nothing
// is sent by default.
func flowSendHour(deps *Dependencies, entry autobalance.FlowHour) bool {
	if deps == nil || deps.Config == nil || deps.FlowSummaryNotify == nil {
		return false
	}
	switch deps.Config.Notifications.FlowSummaryMode() {
	case config.FlowSummaryEveryHour:
	case config.FlowSummaryUnderTarget:
		if !entry.Under() {
			return false
		}
	default:
		return false
	}
	deps.FlowSummaryNotify(flowHourTitle, entry.Line)
	return true
}
