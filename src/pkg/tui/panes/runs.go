package panes

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
)

type RunsMsg struct {
	Runs       []client.Run
	ObservedAt time.Time
}

// RunsErrMsg reports that the latest runs read failed. Reason is a short,
// credential-free description (HTTP status or error category) the pane shows
// instead of "waiting for data". The next RunsMsg clears it.
type RunsErrMsg struct {
	Reason string
}

// PlanGatesMsg carries the plan design and child gates waiting on the owner.
// They are listed under the runs so the same a key approves either.
type PlanGatesMsg struct {
	Gates []client.PlanGate
}

type Runs struct {
	stub
	readErr    string
	runs       []client.Run
	gates      []client.PlanGate
	selected   int
	loaded     bool
	observedAt time.Time
}

func NewRuns() Runs { return Runs{stub: stub{title: "RUNS"}} }

func (p Runs) SelectedRun() (client.Run, bool) {
	if p.selected < 0 || p.selected >= len(p.runs) {
		return client.Run{}, false
	}
	return p.runs[p.selected], true
}

// SelectedGate returns the plan gate under the cursor. Gates are listed after
// the runs, so the cursor is on a gate only once it has passed every run.
func (p Runs) SelectedGate() (client.PlanGate, bool) {
	i := p.selected - len(p.runs)
	if i < 0 || i >= len(p.gates) {
		return client.PlanGate{}, false
	}
	return p.gates[i], true
}

func (p Runs) rows() int { return len(p.runs) + len(p.gates) }

func (p Runs) clampSelection() Runs {
	if p.rows() == 0 {
		p.selected = 0
	} else if p.selected >= p.rows() {
		p.selected = p.rows() - 1
	}
	return p
}

func (p Runs) Update(msg tea.Msg) (Pane, tea.Cmd) {
	switch msg := msg.(type) {
	case RunsErrMsg:
		p.readErr = msg.Reason
		if p.readErr == "" {
			p.readErr = "read failed"
		}
		return p, nil
	case RunsMsg:
		p.readErr = ""
		p.runs = append([]client.Run(nil), msg.Runs...)
		p.loaded = true
		p.observedAt = msg.ObservedAt
		if p.observedAt.IsZero() {
			p.observedAt = time.Now()
		}
		return p.clampSelection(), nil
	case PlanGatesMsg:
		p.gates = append([]client.PlanGate(nil), msg.Gates...)
		return p.clampSelection(), nil
	case tea.KeyMsg:
		switch msg.String() {
		case "j", "down":
			if p.selected+1 < p.rows() {
				p.selected++
			}
			return p, nil
		case "k", "up":
			if p.selected > 0 {
				p.selected--
			}
			return p, nil
		}
	}
	return p.update(msg, p)
}

func (p Runs) View(width, height int) string {
	if !p.loaded && p.readErr == "" {
		return stubView(p.Title(), width, height)
	}
	if width <= 0 || height <= 0 {
		return ""
	}
	if !p.loaded {
		return contentView(p.Title(), "runs read failed: "+p.readErr+" (retrying)", width, height)
	}

	lines := []string{p.titleLine()}
	if p.readErr != "" {
		lines = append(lines, "stale: runs read failed: "+p.readErr+" (retrying)")
	}
	if len(p.runs) == 0 {
		lines = append(lines, "", "no active runs")
	} else {
		lines = append(lines, runsHeader(width))
		for i, run := range p.runs {
			lines = append(lines, p.runLine(run, i == p.selected, width))
		}
	}
	if len(p.gates) > 0 {
		lines = append(lines, clipRunLine(fmt.Sprintf("  PLAN GATES  %d awaiting approval", len(p.gates)), width))
		for i, gate := range p.gates {
			lines = append(lines, gateLine(gate, len(p.runs)+i == p.selected, width))
		}
	}

	return lipgloss.NewStyle().
		Width(width).
		Height(height).
		MaxWidth(width).
		MaxHeight(height).
		Render(strings.Join(lines, "\n"))
}

func (p Runs) titleLine() string {
	switch n := len(p.runs); n {
	case 0:
		return p.Title()
	case 1:
		return p.Title() + "  1 run"
	default:
		return fmt.Sprintf("%s  %d runs", p.Title(), n)
	}
}

const (
	runKeyWidth     = 24
	runStageWidth   = 14
	runWaitingWidth = 10
	runAgeWidth     = 8
)

func runsHeader(width int) string {
	return clipRunLine(fmt.Sprintf("  %s %s %s %s",
		runColumn("KEY", runKeyWidth),
		runColumn("STAGE", runStageWidth),
		runColumn("WAITING", runWaitingWidth),
		runColumn("AGE", runAgeWidth),
	), width)
}

func (p Runs) runLine(run client.Run, selected bool, width int) string {
	cursor := " "
	if selected {
		cursor = "▸"
	}
	return clipRunLine(fmt.Sprintf("%s %s %s %s %s",
		cursor,
		runColumn(run.Key, runKeyWidth),
		runColumn(run.Stage, runStageWidth),
		runColumn(run.WaitingOn, runWaitingWidth),
		runColumn(runAge(run, p.observedAt), runAgeWidth),
	), width)
}

// gateLine renders one plan gate: its kind, then the plan and (for a child
// gate) the child it would approve, so design and child approvals never look
// alike in the list.
func gateLine(gate client.PlanGate, selected bool, width int) string {
	cursor := " "
	if selected {
		cursor = "▸"
	}
	target := PlanGateTarget(gate)
	return clipRunLine(fmt.Sprintf("%s %s %s", cursor, runColumn(gate.Kind, runStageWidth/2), target), width)
}

// PlanGateTarget names what a gate approval acts on: the plan, and for a child
// gate the child too.
func PlanGateTarget(gate client.PlanGate) string {
	plan := gate.EpicID
	if gate.EpicTitle != "" {
		plan += " " + gate.EpicTitle
	}
	if gate.Kind != client.PlanGateChild {
		return "plan " + plan
	}
	child := gate.ChildID
	if gate.ChildRef != "" {
		child = gate.ChildRef + " " + child
	}
	if gate.ChildTitle != "" {
		child += " " + gate.ChildTitle
	}
	return "plan " + plan + " / child " + child
}

func runColumn(value string, width int) string {
	if value == "" {
		value = "—"
	}
	return lipgloss.NewStyle().Inline(true).Width(width).MaxWidth(width).Render(value)
}

func clipRunLine(line string, width int) string {
	return lipgloss.NewStyle().MaxWidth(width).Render(line)
}

func runAge(run client.Run, now time.Time) string {
	raw := run.WaitingSince
	if raw == "" {
		raw = run.StageStartedAt
	}
	if raw == "" || now.IsZero() {
		return "—"
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return "—"
	}
	age := now.Sub(at)
	if age < time.Minute {
		return "now"
	}
	if age < time.Hour {
		return fmt.Sprintf("%dm", int(age/time.Minute))
	}
	if age < 24*time.Hour {
		return fmt.Sprintf("%dh", int(age/time.Hour))
	}
	return fmt.Sprintf("%dd", int(age/(24*time.Hour)))
}
