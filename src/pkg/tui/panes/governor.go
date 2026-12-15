package panes

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
)

// GovernorMsg delivers the governor's live status and configured evaluation
// cadence to the Governor pane.
//
// The values come from separate client calls: Client.Governor reads live state
// from GET /api/status, while Client.GovernorEvalInterval reads configuration
// from GET /api/config/governor. Keeping both in one delivery gives the pane a
// coherent frame without teaching it how to fetch. The app wires that delivery
// in T13b; T7 only defines and renders the contract.
type GovernorMsg struct {
	Status       client.GovernorStatus
	EvalInterval time.Duration

	// ObservedAt is the instant the next-evaluation countdown is measured
	// from. Zero means the moment the pane receives the message, as for
	// AgentsMsg and RunsMsg.
	ObservedAt time.Time
}

// Governor is the governor-status pane: mode, actionable queue depth, next
// evaluation, the agents queued for it, held standby lanes, evaluation
// cadence, and ACMM level.
type Governor struct {
	stub

	// status is the most recent successful live-state read. A failed fetch
	// never becomes a GovernorMsg, so the pane keeps the last state it saw.
	status client.GovernorStatus

	// evalInterval is configuration rather than live state. It is delivered
	// alongside status for the interval row, and as the next-evaluation bound
	// for a hive too old to send GovernorStatus.NextKickAt.
	evalInterval time.Duration

	// observedAt is the reference instant for the next-evaluation countdown.
	observedAt time.Time

	// loaded separates "no message yet" from a successfully fetched zero-value
	// status. The former renders the shared waiting placeholder; the latter
	// renders honest unknown values.
	loaded bool
}

// NewGovernor returns the Governor pane in its pre-data state.
func NewGovernor() Governor { return Governor{stub: stub{title: "GOVERNOR"}} }

// Update implements Pane. A GovernorMsg replaces the displayed snapshot;
// every other message is inert under the shared pane routing contract.
func (p Governor) Update(msg tea.Msg) (Pane, tea.Cmd) {
	if data, ok := msg.(GovernorMsg); ok {
		p.status = data.Status
		p.evalInterval = data.EvalInterval
		p.observedAt = data.ObservedAt
		if p.observedAt.IsZero() {
			p.observedAt = time.Now()
		}
		p.loaded = true
		return p, nil
	}
	return p.update(msg, p)
}

// View implements Pane.
func (p Governor) View(width, height int) string {
	if !p.loaded {
		return stubView(p.Title(), width, height)
	}
	return contentView(p.Title(), p.body(width), width, height)
}

const governorLabelWidth = len("interval")

// body renders the design sketch's label/value rows. Text alignment, rather
// than pane-owned borders or colors, supplies the structure: the app owns all
// surrounding chrome under the T3 pane contract. Each row is clipped to the
// pane width, because contentView wraps an overlong line and a long agent or
// lane list would push the rows below it out of the pane.
func (p Governor) body(width int) string {
	mode := "—"
	queue := "—"
	if p.status.Active {
		if p.status.Mode != "" {
			mode = strings.ToUpper(p.status.Mode)
		}
		queue = fmt.Sprintf("%d actionable", p.status.QueueDepth())
	}

	acmm := "—"
	if p.status.ACMMLevelConfigured && p.status.ACMMLevel > 0 {
		acmm = fmt.Sprintf("L%d", p.status.ACMMLevel)
	}

	next := "—"
	if len(p.status.NextAgents) > 0 {
		next = strings.Join(p.status.NextAgents, ", ")
	}

	rows := [][2]string{
		{"mode", mode},
		{"queue", queue},
		{"next eval", p.nextEval()},
		{"next", next},
		{"held", p.heldLanes()},
		{"interval", formatGovernorDuration(p.evalInterval)},
		{"acmm", acmm},
	}
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		lines = append(lines, truncateEnd(fmt.Sprintf("%-*s %s", governorLabelWidth, row[0], row[1]), width))
	}
	return strings.Join(lines, "\n")
}

// nextEval counts down to the governor's next evaluation from nextKickAt, the
// way the web dashboard's Governor section does (refresh.js
// formatGovernorNextRun): "due now" for the first minute past it, "delayed"
// after that. A hive too old to send nextKickAt has only the display string,
// which cannot be parsed back into an instant, so the honest statement there
// is the bound: the next evaluation is at most one interval away.
func (p Governor) nextEval() string {
	if !p.status.Active {
		return "—"
	}
	if at, err := time.Parse(time.RFC3339, p.status.NextKickAt); err == nil {
		return governorCountdown(at.Sub(p.observedAt))
	}
	if p.status.NextKick != "" && p.evalInterval > 0 {
		return "within " + formatGovernorDuration(p.evalInterval)
	}
	return "—"
}

// governorCountdown words the time left until the next evaluation. The future
// side matches the server's formatETA (next_kick_eta.go); the overdue side
// matches the web's formatStatusPayloadAge.
func governorCountdown(d time.Duration) string {
	switch {
	case d <= -time.Minute:
		return "delayed " + governorOverdue(-d)
	case d <= 0:
		return "due now"
	case d < time.Minute:
		return fmt.Sprintf("in %ds", int(d.Round(time.Second).Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("in %dm", int(d.Round(time.Minute).Minutes()))
	}
	d = d.Round(time.Minute)
	h, m := int(d/time.Hour), int((d%time.Hour)/time.Minute)
	if m == 0 {
		return fmt.Sprintf("in %dh", h)
	}
	return fmt.Sprintf("in %dh %dm", h, m)
}

func governorOverdue(d time.Duration) string {
	minutes := max(1, int(d/time.Minute))
	if minutes < 60 {
		return fmt.Sprintf("%dm", minutes)
	}
	h, m := minutes/60, minutes%60
	if m == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}

// heldLanes names the standby lanes the governor is holding and why, worded
// as the web's standby tile words them (sidebar.js standbyPauseFactsHtml).
func (p Governor) heldLanes() string {
	if len(p.status.SuppressedLanes) == 0 {
		return "—"
	}
	parts := make([]string, 0, len(p.status.SuppressedLanes))
	for _, lane := range p.status.SuppressedLanes {
		reason := p.status.LanePauseReasons[lane]
		if reason == "budget_exhausted" {
			reason = "out of budget"
		}
		if reason == "" {
			parts = append(parts, lane)
			continue
		}
		parts = append(parts, lane+" ("+reason+")")
	}
	return strings.Join(parts, ", ")
}

// formatGovernorDuration presents the second-granularity configuration in a
// compact form. time.Duration.String includes a redundant trailing "0s" for
// exact minutes ("5m0s"), while the pane sketch and operator config use "5m".
func formatGovernorDuration(d time.Duration) string {
	if d <= 0 {
		return "—"
	}
	if d < time.Second {
		return "<1s"
	}
	d = d.Round(time.Second)
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int64(d/time.Hour))
	}
	if d%time.Minute == 0 {
		return strings.TrimSuffix(d.String(), "0s")
	}
	return d.String()
}
