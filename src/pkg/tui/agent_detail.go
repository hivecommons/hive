package tui

import (
	"context"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// ── Agent detail view (#23376) ──────────────────────────────────────────────
//
// `i` on the Agents pane opens a read-only view of the selected agent: its
// live terminal output (GET /api/pane/{agent}) and its recent kick outcomes
// (GET /api/kick-outcomes?agent=). Every read carries the overlay id AND the
// agent it was issued for, and a result is applied only when both still match
// the open overlay, so output or history from one agent can never land under
// another's name after the selection moves.

// agentDetailOutputMsg is an output read's result for one overlay and agent.
type agentDetailOutputMsg struct {
	detailID uint64
	agent    string
	output   client.PaneOutput
	err      error
}

// agentDetailHistoryMsg is a kick-outcome read's result for one overlay and
// agent.
type agentDetailHistoryMsg struct {
	detailID uint64
	agent    string
	outcomes client.AgentKickOutcomes
	err      error
}

// openAgentDetail opens the detail view for the row under the Agents pane's
// cursor. Without a selected row it is a no-op, like the other agent keys.
func (m model) openAgentDetail() (tea.Model, tea.Cmd) {
	agents, ok := m.panes[paneAgentsIndex].(panes.Agents)
	if !ok {
		return m, nil
	}
	name, display, _, _, ok := agents.SelectedAgentDetail()
	if !ok {
		return m, nil
	}
	m.agentDetailSeq++
	m.agentDetailID = m.agentDetailSeq
	overlay := panes.NewAgentDetailOverlay(name, display)
	m.agentDetail = &overlay
	m.footerStatus = ""
	return m, m.fetchAgentDetail(m.agentDetailID, name)
}

func (m model) fetchAgentDetail(detailID uint64, agent string) tea.Cmd {
	return tea.Batch(
		func() tea.Msg {
			out, err := m.api.AgentPane(context.Background(), agent)
			return agentDetailOutputMsg{detailID: detailID, agent: agent, output: out, err: err}
		},
		func() tea.Msg {
			outcomes, err := m.api.AgentKickOutcomes(context.Background(), agent)
			return agentDetailHistoryMsg{detailID: detailID, agent: agent, outcomes: outcomes, err: err}
		},
	)
}

// updateAgentDetail consumes EVERY key while the view is open, like the other
// overlays: nothing typed here reaches pause, kick or quit underneath.
func (m model) updateAgentDetail(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "i":
		// The Agents pane's selection was never touched by the view, so
		// closing it returns to the same row.
		m.agentDetail = nil
		return m, nil
	case "r":
		if m.agentDetail.Loading() {
			return m, nil
		}
		next := m.agentDetail.Reload()
		m.agentDetail = &next
		return m, m.fetchAgentDetail(m.agentDetailID, next.Agent())
	case "j", "down", "k", "up":
		// Step the roster's own selection, then show the agent now under it in
		// a fresh view: nothing read for the previous agent carries over.
		var cmd tea.Cmd
		m.panes[paneAgentsIndex], cmd = m.panes[paneAgentsIndex].Update(msg)
		agents, ok := m.panes[paneAgentsIndex].(panes.Agents)
		if !ok {
			return m, cmd
		}
		name, _, _, _, ok := agents.SelectedAgentDetail()
		if !ok || name == m.agentDetail.Agent() {
			return m, cmd
		}
		next, open := m.openAgentDetail()
		return next, tea.Batch(cmd, open)
	default:
		return m, nil
	}
}

func (m model) handleAgentDetailOutput(msg agentDetailOutputMsg) (tea.Model, tea.Cmd) {
	if m.agentDetail == nil || m.agentDetailID != msg.detailID || m.agentDetail.Agent() != msg.agent {
		return m, nil
	}
	next := m.agentDetail.SetOutput(msg.agent, msg.output, msg.err)
	m.agentDetail = &next
	return m, nil
}

func (m model) handleAgentDetailHistory(msg agentDetailHistoryMsg) (tea.Model, tea.Cmd) {
	if m.agentDetail == nil || m.agentDetailID != msg.detailID || m.agentDetail.Agent() != msg.agent {
		return m, nil
	}
	next := m.agentDetail.SetHistory(msg.agent, msg.outcomes, msg.err)
	m.agentDetail = &next
	return m, nil
}

// agentDetailView renders the open view with the state word and reason the
// Agents pane currently shows for its agent. If a roster refresh has moved the
// selection off that agent, the state line is left out rather than showing
// another agent's state.
func (m model) agentDetailView() string {
	overlay := *m.agentDetail
	if agents, ok := m.panes[paneAgentsIndex].(panes.Agents); ok {
		if name, label, reason, ok := agents.SelectedAgentState(); ok && name == overlay.Agent() {
			overlay = overlay.WithState(label, reason)
		}
	}
	return overlay.View(m.width, m.height)
}
