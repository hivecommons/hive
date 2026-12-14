package panes

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/theme"
)

// AgentDetailOverlay is the read-only agent detail view (`i` on the Agents
// pane): the selected agent's live terminal output from GET /api/pane/{agent}
// and its recent kick outcomes from GET /api/kick-outcomes.
//
// Like SessionsOverlay it is an overlay rather than a grid Pane and takes its
// keys from the app's modal branch (app.go's updateAgentDetail).
//
// THE OVERLAY BELONGS TO ONE AGENT. Its agent name is fixed when it opens, and
// SetOutput and SetHistory drop any response addressed to another agent, so a
// late read for an agent the operator has moved away from can never be shown
// under the new agent's name. Changing agent opens a new overlay.
type AgentDetailOverlay struct {
	agent   string
	display string

	// state and reason are the row's state word and detail, refreshed by the
	// app from the Agents pane on every frame.
	state  string
	reason string

	outputLoading bool
	outputLoaded  bool
	output        []string
	outputErr     string

	historyLoading bool
	historyLoaded  bool
	history        []client.KickOutcome
	historyErr     string
	historyAt      time.Time
}

// NewAgentDetailOverlay returns the overlay for agent in its loading state: the
// app opens it and issues both reads in the same Update.
func NewAgentDetailOverlay(agent, display string) AgentDetailOverlay {
	if display == "" {
		display = agent
	}
	return AgentDetailOverlay{agent: agent, display: display, outputLoading: true, historyLoading: true}
}

// Agent is the config-key name the overlay's reads are addressed to.
func (o AgentDetailOverlay) Agent() string { return o.agent }

// Loading reports whether either read is outstanding.
func (o AgentDetailOverlay) Loading() bool { return o.outputLoading || o.historyLoading }

// WithState sets the state word and reason the Agents pane shows for this
// agent. Empty values leave the line out.
func (o AgentDetailOverlay) WithState(state, reason string) AgentDetailOverlay {
	o.state = state
	o.reason = reason
	return o
}

// Reload marks both reads as started again, keeping what is on screen until
// they answer.
func (o AgentDetailOverlay) Reload() AgentDetailOverlay {
	o.outputLoading = true
	o.historyLoading = true
	return o
}

// SetOutput records the result of the output read for agent. A result for any
// other agent is ignored. A failed read drops earlier output: lines the caller
// can no longer read are not lines to keep showing as current.
func (o AgentDetailOverlay) SetOutput(agent string, out client.PaneOutput, err error) AgentDetailOverlay {
	if agent != o.agent {
		return o
	}
	o.outputLoading = false
	if err != nil {
		o.outputLoaded = false
		o.output = nil
		o.outputErr = agentDetailReadError("Output", err)
		return o
	}
	o.outputLoaded = true
	o.outputErr = ""
	o.output = trimTrailingBlank(out.Lines)
	return o
}

// SetHistory records the result of the kick-outcome read for agent. A result
// for any other agent is ignored, and so is any kick in the response that
// names a different agent.
func (o AgentDetailOverlay) SetHistory(agent string, outcomes client.AgentKickOutcomes, err error) AgentDetailOverlay {
	if agent != o.agent {
		return o
	}
	o.historyLoading = false
	if err != nil {
		o.historyLoaded = false
		o.history = nil
		o.historyErr = agentDetailReadError("Kick history", err)
		return o
	}
	o.historyLoaded = true
	o.historyErr = ""
	o.historyAt = time.Now()
	o.history = nil
	for _, k := range outcomes.Outcomes() {
		if k.Agent != "" && k.Agent != o.agent && k.Agent != outcomes.Agent {
			continue
		}
		o.history = append(o.history, k)
	}
	return o
}

// agentDetailReadError phrases a failed read so a denied read, a missing
// credential and an unavailable hive read differently from "nothing yet".
func agentDetailReadError(what string, err error) string {
	var apiErr *client.APIError
	status := 0
	if errors.As(err, &apiErr) {
		status = apiErr.StatusCode
	}
	switch {
	case client.IsUnauthorized(err):
		return what + " unavailable: authentication required, set " + client.TokenEnv + " or " + client.CookieEnv
	case client.IsForbidden(err):
		return what + " denied: this credential may not read it"
	case status == http.StatusNotFound:
		return what + " unavailable: the hive has nothing to read for this agent"
	case status == http.StatusServiceUnavailable:
		return what + " unavailable on this hive"
	}
	return fmt.Sprintf("%s unavailable: %v", what, err)
}

func trimTrailingBlank(lines []string) []string {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return append([]string(nil), lines[:end]...)
}

var (
	agentDetailBoxStyle = lipgloss.NewStyle().
				Border(lipgloss.ThickBorder()).
				BorderForeground(theme.BorderFocus).
				Padding(0, 1)
	agentDetailTitleStyle = lipgloss.NewStyle().Bold(true)
	agentDetailNoteStyle  = lipgloss.NewStyle().Faint(true)
	agentDetailErrorStyle = lipgloss.NewStyle().Bold(true)
)

const (
	// agentDetailNoOutput and agentDetailNoHistory are successful reads that
	// returned nothing, which is a different answer from a failed one.
	agentDetailNoOutput  = "No output captured for this agent yet."
	agentDetailNoHistory = "No kicks recorded for this agent."
	// agentDetailHistoryRows bounds the history so the output keeps room.
	agentDetailHistoryRows = 5
	agentDetailFooter      = "j/k previous/next agent  r refresh  esc close"
)

// View renders the overlay's box within width x height.
func (o AgentDetailOverlay) View(width, height int) string {
	contentWidth := min(96, max(1, width-6))
	// The box's Width includes its horizontal padding, so text is clipped to
	// what is left inside it; a longer line would wrap and grow the box.
	clip := lipgloss.NewStyle().Inline(true).MaxWidth(max(1, contentWidth-2))

	head := []string{clip.Render(agentDetailTitleStyle.Render("Agent " + o.display))}
	if o.display != o.agent {
		head[0] = clip.Render(agentDetailTitleStyle.Render(fmt.Sprintf("Agent %s (%s)", o.display, o.agent)))
	}
	if o.state != "" {
		line := "State: " + o.state
		if o.reason != "" {
			line += ", " + o.reason
		}
		head = append(head, clip.Render(line))
	}

	history := []string{"", agentDetailTitleStyle.Render("Recent kicks")}
	switch {
	case o.historyErr != "":
		history = append(history, clip.Render(agentDetailErrorStyle.Render(o.historyErr)))
	case !o.historyLoaded:
		history = append(history, "Loading kick history…")
	case len(o.history) == 0:
		history = append(history, agentDetailNoHistory)
	default:
		for i, k := range o.history {
			if i == agentDetailHistoryRows {
				break
			}
			history = append(history, clip.Render(kickOutcomeRow(k, o.historyAt)))
		}
	}

	outputTitle := "Output"
	if o.Loading() && (o.outputLoaded || o.historyLoaded) {
		outputTitle += "  refreshing…"
	}
	output := []string{"", agentDetailTitleStyle.Render(outputTitle)}
	foot := []string{"", agentDetailNoteStyle.Render(clip.Render(agentDetailFooter))}

	// Rows left for output lines inside the border.
	room := max(1, height-2-len(head)-len(history)-len(output)-len(foot))
	switch {
	case o.outputErr != "":
		output = append(output, clip.Render(agentDetailErrorStyle.Render(o.outputErr)))
	case !o.outputLoaded:
		output = append(output, "Loading output…")
	case len(o.output) == 0:
		output = append(output, agentDetailNoOutput)
	default:
		lines := o.output
		if len(lines) > room {
			lines = lines[len(lines)-room:]
		}
		for _, line := range lines {
			output = append(output, clip.Render(printable(line)))
		}
	}

	body := append(append(append(head, history...), output...), foot...)
	return agentDetailBoxStyle.Width(contentWidth).Render(strings.Join(body, "\n"))
}

// kickOutcomeRow is one history line: age, summary and, when the caller may
// see it, what triggered the kick.
func kickOutcomeRow(k client.KickOutcome, now time.Time) string {
	age := "      "
	if !k.At.IsZero() {
		age = fmt.Sprintf("%-6s", relativeActivity(k.At, now))
	}
	row := age + "  " + printable(k.Summary)
	if k.RefusalCode != "" {
		row += " [" + printable(k.RefusalCode) + "]"
	}
	if k.TriggerKind != "" {
		row += "  via " + printable(k.TriggerKind)
	}
	return row
}

// printable replaces control characters in untrusted terminal or agent text,
// so a stray escape sequence cannot repaint the operator's terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}
