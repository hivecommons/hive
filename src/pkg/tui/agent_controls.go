package tui

import (
	"context"
	"fmt"
	"sync"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// ── Agent controls (#23375) ─────────────────────────────────────────────────
//
// `c` on the Agents pane opens the controls the web dashboard's agent card
// offers beyond pause/resume, model and kick: restart, reset restarts,
// reasoning effort, backend switch and pin/unpin, over the same endpoints.
//
// The overlay is bound to the agent it was opened for. Every read and write
// carries the overlay id and that agent's name, and a write's path is built
// from the confirmed change itself, never from the roster's current selection,
// so a roster refresh that reorders or replaces rows cannot retarget it.
// Nothing is sent until the operator confirms a question that names the agent
// and the change; n or esc sends nothing. After a write the overlay re-reads
// the agent and, on success, the frame is re-polled so the row shows what the
// hive now reports.

// agentControlsSnapshotMsg is one read for one overlay and agent. refreshID
// retires reads superseded by a newer one on the same overlay.
type agentControlsSnapshotMsg struct {
	overlayID uint64
	refreshID uint64
	agent     string
	snap      panes.AgentControlsSnapshot
}

// agentControlsActionMsg is the answer to one confirmed write.
type agentControlsActionMsg struct {
	overlayID uint64
	change    panes.AgentChange
	result    client.AgentControlResult
	err       error
}

// openAgentControls opens the overlay for the row under the Agents pane's
// cursor. Without a selected row it is a no-op, like the other agent keys.
func (m model) openAgentControls() (tea.Model, tea.Cmd) {
	agents, ok := m.panes[paneAgentsIndex].(panes.Agents)
	if !ok {
		return m, nil
	}
	name, display, _, _, ok := agents.SelectedAgentDetail()
	if !ok {
		return m, nil
	}
	m.agentControlsSeq++
	m.agentControlsID = m.agentControlsSeq
	overlay, refreshID := panes.NewAgentControlsOverlay(name, display).BeginRefresh()
	m.agentControls = &overlay
	m.footerStatus = ""
	return m, m.fetchAgentControls(m.agentControlsID, refreshID, name)
}

// updateAgentControls consumes every key while the overlay is open, so none
// reaches pause, kick, quit or the roster's selection underneath.
func (m model) updateAgentControls(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.agentControls.Pending() {
		// The write is with the server. Closing would neither undo it nor
		// show its outcome, so the overlay waits for the answer.
		return m, nil
	}
	key := msg.String()
	if m.agentControls.Confirming() {
		switch key {
		case "y":
			next, change, ok := m.agentControls.Confirm()
			if !ok {
				return m, nil
			}
			m.agentControls = &next
			return m, m.agentControlAction(m.agentControlsID, change)
		case "n", "esc":
			next, _ := m.agentControls.Back()
			m.agentControls = &next
		}
		return m, nil
	}
	switch key {
	case "esc":
		next, handled := m.agentControls.Back()
		if !handled {
			m.agentControls = nil
			return m, nil
		}
		m.agentControls = &next
	case "c":
		if !m.agentControls.Choosing() {
			m.agentControls = nil
		}
	case "j", "down":
		next := m.agentControls.Move(1)
		m.agentControls = &next
	case "k", "up":
		next := m.agentControls.Move(-1)
		m.agentControls = &next
	case "enter":
		// Opens a choice list or the confirmation; nothing is sent until y.
		next, _ := m.agentControls.Enter()
		m.agentControls = &next
	case "r":
		if m.agentControls.Choosing() || m.agentControls.Refreshing() {
			return m, nil
		}
		next, refreshID := m.agentControls.BeginRefresh()
		m.agentControls = &next
		return m, m.fetchAgentControls(m.agentControlsID, refreshID, next.Agent())
	}
	return m, nil
}

// fetchAgentControls reads the agent's settings, the backend catalog (for
// model-scoped effort levels) and the configured gateways concurrently, so one
// slow or failing read neither delays nor blanks the others.
func (m model) fetchAgentControls(overlayID, refreshID uint64, agent string) tea.Cmd {
	api := m.api
	return func() tea.Msg {
		ctx := context.Background()
		var snap panes.AgentControlsSnapshot
		var wg sync.WaitGroup
		wg.Go(func() { snap.Settings, snap.SettingsErr = api.AgentSettings(ctx, agent) })
		wg.Go(func() { snap.Catalog, snap.CatalogErr = api.BackendCatalog(ctx) })
		// A failed gateway read leaves the built-in backend list, as the web
		// card's fetchConfiguredGateways does.
		wg.Go(func() { snap.Gateways, _ = api.GatewayNames(ctx) })
		wg.Wait()
		return agentControlsSnapshotMsg{overlayID: overlayID, refreshID: refreshID, agent: agent, snap: snap}
	}
}

// agentControlAction sends the one write the operator confirmed, addressed to
// the agent the change names.
func (m model) agentControlAction(overlayID uint64, change panes.AgentChange) tea.Cmd {
	api := m.api
	return func() tea.Msg {
		result, err := sendAgentControl(api, change)
		return agentControlsActionMsg{overlayID: overlayID, change: change, result: result, err: err}
	}
}

func sendAgentControl(api *client.Client, change panes.AgentChange) (client.AgentControlResult, error) {
	ctx := context.Background()
	switch change.Kind {
	case panes.AgentChangeRestart:
		return api.RestartAgent(ctx, change.Agent)
	case panes.AgentChangeResetRestarts:
		return api.ResetAgentRestarts(ctx, change.Agent)
	case panes.AgentChangeEffort:
		return api.SetAgentReasoningEffort(ctx, change.Agent, change.Value)
	case panes.AgentChangeBackend:
		return api.SwitchAgentBackend(ctx, change.Agent, change.Value)
	case panes.AgentChangePin:
		return api.PinAgent(ctx, change.Agent, change.Value)
	case panes.AgentChangeUnpin:
		return api.UnpinAgent(ctx, change.Agent, change.Value)
	}
	return client.AgentControlResult{}, fmt.Errorf("agent controls: unhandled change kind %d", change.Kind)
}

func (m model) handleAgentControlsSnapshot(msg agentControlsSnapshotMsg) (tea.Model, tea.Cmd) {
	if m.agentControls == nil || m.agentControlsID != msg.overlayID || m.agentControls.Agent() != msg.agent {
		return m, nil
	}
	next := m.agentControls.SetSnapshot(msg.refreshID, msg.snap)
	m.agentControls = &next
	return m, nil
}

// handleAgentControlsAction records a write's outcome and re-reads the agent.
// The re-read follows a failure too: a 5xx may have changed state before it
// failed, and the overlay only shows state the server reported. Only a success
// re-polls the frame, since only then is the row known to be stale.
func (m model) handleAgentControlsAction(msg agentControlsActionMsg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	receipt := ""
	if m.agentControls != nil && m.agentControlsID == msg.overlayID {
		next, done := m.agentControls.SetActionResult(msg.change, msg.result, msg.err)
		next, refreshID := next.BeginRefresh()
		m.agentControls = &next
		receipt = done
		cmds = append(cmds, m.fetchAgentControls(m.agentControlsID, refreshID, next.Agent()))
	}
	if msg.err == nil {
		if receipt == "" {
			receipt = msg.change.Receipt(msg.result)
		}
		m.footerStatus = receipt
		cmds = append(cmds, m.poll())
	}
	return m, tea.Batch(cmds...)
}
