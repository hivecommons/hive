package tui

import (
	"context"
	"errors"
	"fmt"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// planGatesFetchSource names the plan gate read in a fetchErrMsg.
const planGatesFetchSource = "plan gates"

// errPlanGateChanged reports that the selected gate was no longer waiting on
// the owner when it was re-read just before the approval would have been sent.
var errPlanGateChanged = errors.New("gate changed since it was listed")

// gateConfirmState is the plan gate approval dialog. Like confirmState it owns
// every key while open; it names the plan (and the child, for a child gate) so
// the operator sees exactly what the approval will act on before pressing y.
type gateConfirmState struct {
	gate     client.PlanGate
	pending  bool
	actionID uint64
}

// planGateActionMsg is the asynchronous result of approving a plan gate.
type planGateActionMsg struct {
	actionID uint64
	gate     client.PlanGate
	result   client.PlanActionResult
	err      error
}

// fetchPlanGates reads the plan design and child gates for the Runs pane.
func (m model) fetchPlanGates() tea.Cmd {
	return func() tea.Msg {
		gates, err := m.api.PlanGates(context.Background())
		if err != nil {
			return fetchErrMsg{source: planGatesFetchSource, err: err}
		}
		return panes.PlanGatesMsg{Gates: gates}
	}
}

// selectedPlanGate returns the gate under the Runs pane cursor, if any.
func (m model) selectedPlanGate() (client.PlanGate, bool) {
	runs, ok := m.panes[paneRunsIndex].(panes.Runs)
	if !ok {
		return client.PlanGate{}, false
	}
	return runs.SelectedGate()
}

// openPlanGateConfirm opens the approval dialog for gate. Nothing is sent
// until the operator confirms.
func (m model) openPlanGateConfirm(gate client.PlanGate) (tea.Model, tea.Cmd) {
	m.footerStatus = ""
	m.gateConfirm = &gateConfirmState{gate: gate}
	return m, nil
}

func planGateLabel(kind string) string {
	if kind == client.PlanGateChild {
		return "child work"
	}
	return "design"
}

// updateGateConfirm consumes every key while the gate dialog is open.
func (m model) updateGateConfirm(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "n", "esc":
		m.gateConfirm = nil
		return m, nil
	case "y":
		if m.gateConfirm.pending {
			return m, nil
		}
		confirm := *m.gateConfirm
		confirm.pending = true
		m.actionSeq++
		confirm.actionID = m.actionSeq
		m.gateConfirm = &confirm
		return m, m.planGateAction(confirm.actionID, confirm.gate)
	default:
		return m, nil
	}
}

// planGateAction re-reads the plan and sends only the selected gate's action,
// and only if that gate is still pending.
func (m model) planGateAction(actionID uint64, gate client.PlanGate) tea.Cmd {
	return func() tea.Msg {
		out := planGateActionMsg{actionID: actionID, gate: gate}
		role, err := m.api.Role(context.Background())
		if err != nil {
			out.err = err
			return out
		}
		if !role.Owner() {
			out.err = &client.APIError{StatusCode: 403, Method: "GET", Path: "/api/role"}
			return out
		}
		tree, err := m.api.Plan(context.Background(), gate.EpicID)
		if err != nil {
			out.err = err
			return out
		}
		if !tree.Pending(gate) {
			out.err = errPlanGateChanged
			return out
		}
		switch gate.Kind {
		case client.PlanGateDesign:
			out.result, out.err = m.api.ApproveDesign(context.Background(), gate.EpicID)
		case client.PlanGateChild:
			out.result, out.err = m.api.ApproveChild(context.Background(), gate.EpicID, gate.ChildID)
		default:
			out.err = fmt.Errorf("unknown plan gate %q", gate.Kind)
		}
		return out
	}
}

// handlePlanGateAction reports the server's answer and refreshes. The pane is
// never edited locally: whether the gate cleared is whatever the next read of
// /api/plans says, so a changed gate or a refused approval cannot show as done.
func (m model) handlePlanGateAction(msg planGateActionMsg) (tea.Model, tea.Cmd) {
	if m.gateConfirm != nil && m.gateConfirm.actionID == msg.actionID {
		m.gateConfirm = nil
	}
	label := planGateLabel(msg.gate.Kind)
	target := panes.PlanGateTarget(msg.gate)
	switch {
	case msg.err == nil && msg.result.OK:
		status := msg.result.Status
		if status == "" {
			status = "approved"
		}
		m.footerStatus = fmt.Sprintf("Approve %s: %s %s", label, target, status)
	case msg.err == nil:
		m.footerStatus = fmt.Sprintf("Approve %s failed: %s: server did not confirm (status %q)", label, target, msg.result.Status)
	case errors.Is(msg.err, errPlanGateChanged):
		m.footerStatus = fmt.Sprintf("Approve %s not sent: %s %v; refreshed", label, target, msg.err)
	case client.IsForbidden(msg.err):
		m.footerStatus = fmt.Sprintf("Approve %s failed: owner access required", label)
	default:
		m.footerStatus = fmt.Sprintf("Approve %s failed: %v", label, msg.err)
	}
	return m, m.poll()
}

// gateConfirmView renders the gate approval dialog.
func (m model) gateConfirmView() string {
	gate := m.gateConfirm.gate
	body := fmt.Sprintf("Approve %s?\n\nPlan: %s", planGateLabel(gate.Kind), gate.EpicID)
	if gate.EpicTitle != "" {
		body += " " + gate.EpicTitle
	}
	if gate.Kind == client.PlanGateChild {
		child := gate.ChildID
		if gate.ChildRef != "" {
			child = gate.ChildRef + " " + child
		}
		if gate.ChildTitle != "" {
			child += " " + gate.ChildTitle
		}
		body += "\nChild: " + child + "\n\nHands this human_required task to the agent fleet."
	} else {
		body += "\n\nApplies the design-approved label so breakdown can proceed."
	}
	if m.gateConfirm.pending {
		body += "\n\nWorking…"
	} else {
		body += "\n\ny confirm  n/esc cancel"
	}
	contentWidth := min(52, max(1, m.width-6))
	return confirmBoxStyle.Width(contentWidth).Render(body)
}
