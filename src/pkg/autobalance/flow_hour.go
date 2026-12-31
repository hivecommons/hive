package autobalance

import (
	"fmt"
	"strings"
	"time"
)

// The Flow panel's hourly summary (hivecommons/hive#28750): one plain entry
// per hour, written by the hive from the numbers the panel shows. No model
// writes it, so the same hour always reads the same.

// FlowHour is one hour of the flow, and its entry.
type FlowHour struct {
	// Start is the hour the entry is about, on the hour in UTC. The hour
	// ends one hour later.
	Start time.Time `json:"start"`
	// Merged counts the merges inside the hour.
	Merged int `json:"merged"`
	// TargetMin and TargetMax are the merge targets in force, 0 for an end
	// that has none.
	TargetMin int `json:"target_min,omitempty"`
	TargetMax int `json:"target_max,omitempty"`
	// Average is the panel's average merges per hour when the entry was
	// written.
	Average float64 `json:"average"`
	// Open is the open issues and changes at the end of the hour,
	// OpenHourAgo an hour before; each is nil when nothing was read then.
	// Open is held while the board is stale or restoring, as the rest of
	// the flow holds its readings: the entry is written once, so a board
	// not yet read must not write a permanent 0 into it.
	Open        *int `json:"open,omitempty"`
	OpenHourAgo *int `json:"open_hour_ago,omitempty"`
	// Limit is the stage that held the most work, nil when none did.
	Limit *FlowLimit `json:"limit,omitempty"`
	// Restarted: the hive started inside the hour or after it, so it did
	// not see the whole hour. BaseRed: the primary repository's base branch
	// failed its checks at some point in the hour. BudgetOut: the forge
	// request budget was used up at some point in the hour.
	Restarted bool `json:"restarted,omitempty"`
	BaseRed   bool `json:"base_red,omitempty"`
	BudgetOut bool `json:"budget_out,omitempty"`
	// Line is the entry as written.
	Line string `json:"line"`
}

// Under reports whether the hour merged less than the target.
func (h FlowHour) Under() bool { return h.TargetMin > 0 && h.Merged < h.TargetMin }

// flowHourStageNames names a limiting stage as the entry does, derived
// from the panel's own flowLimitNames so the two cannot drift apart: the
// entry says it mid-sentence, in the panel's words but lower case, and
// ready-not-merging keeps the merge name the panel gives it. Production
// never reaches it: that sentence is written for it.
func flowHourStageNames(stage string) string {
	name := strings.ToLower(flowLimitNames[stage])
	if name == "" {
		return stage
	}
	return name
}

// SummarizeFlowHour writes the entry for one hour, such as "15:00 to 16:00
// UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6
// fewer than an hour ago. Limiting stage: review, 21 waiting."
func SummarizeFlowHour(h FlowHour) string {
	start := h.Start.UTC()
	var b strings.Builder
	fmt.Fprintf(&b, "%s to %s UTC: %d merged", start.Format("15:04"), start.Add(time.Hour).Format("15:04"), h.Merged)
	switch {
	case h.Under():
		fmt.Fprintf(&b, ", under the target of %d.", h.TargetMin)
	case h.TargetMax > 0 && h.Merged > h.TargetMax:
		fmt.Fprintf(&b, ", over the target of %d.", h.TargetMax)
	case h.TargetMin > 0 || h.TargetMax > 0:
		b.WriteString(", on target.")
	default:
		b.WriteString(".")
	}
	fmt.Fprintf(&b, " Average %.1f per hour.", h.Average)
	if h.Open != nil {
		fmt.Fprintf(&b, " %d open", *h.Open)
		if h.OpenHourAgo != nil {
			switch d := *h.Open - *h.OpenHourAgo; {
			case d < 0:
				fmt.Fprintf(&b, ", %d fewer than an hour ago", -d)
			case d > 0:
				fmt.Fprintf(&b, ", %d more than an hour ago", d)
			default:
				b.WriteString(", the same as an hour ago")
			}
		}
		b.WriteString(".")
	}
	switch l := h.Limit; {
	case l == nil:
	case l.Stage == FlowLimitProduction && l.Count == 0:
		b.WriteString(" Limiting stage: production, nothing ready.")
	case l.Stage == FlowLimitProduction:
		fmt.Fprintf(&b, " Limiting stage: production, %d ready.", l.Count)
	case l.Count > 0:
		fmt.Fprintf(&b, " Limiting stage: %s, %d waiting.", flowHourStageNames(l.Stage), l.Count)
	}
	if h.Restarted {
		b.WriteString(" The hive restarted.")
	}
	if h.BaseRed {
		b.WriteString(" The base branch was failing its checks.")
	}
	if h.BudgetOut {
		b.WriteString(" The forge request budget was used up.")
	}
	return b.String()
}
