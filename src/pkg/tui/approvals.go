package tui

import (
	"context"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// Approvals desk (hivecommons/hive#23378): `D` lists the requests waiting in
// the hive's approval inbox (GET /api/approvals) and resolves one of them, or a
// selected group, with the same single and bulk calls the web dashboard uses.
//
// Every resolution goes through the same steps as the fleet overlay: a or x
// opens a y/n confirmation naming the decision and its targets, y sends exactly
// that one request, and the answer is followed by a fresh read of the list.
// A cancelled confirmation sends nothing. Only what the server confirmed is
// reported as resolved: a refused request, and every id a bulk call could not
// resolve, is shown as a failure.

// approvalsLoadedMsg is one read of the pending list. overlayID retires reads
// for a closed or reopened overlay; refreshID retires reads superseded by a
// newer one on the same overlay.
type approvalsLoadedMsg struct {
	overlayID uint64
	refreshID uint64
	desk      client.Approvals
	err       error
}

// approvalsActionMsg is the answer to one confirmed decision.
type approvalsActionMsg struct {
	overlayID uint64
	decision  panes.ApprovalDecision
	results   []client.ApprovalItemResult
	err       error
}

// openApprovals raises the overlay and issues its first read.
func (m model) openApprovals() (tea.Model, tea.Cmd) {
	m.approvalsSeq++
	m.approvalsID = m.approvalsSeq
	overlay, refreshID := panes.NewApprovalsOverlay().BeginRefresh()
	m.approvals = &overlay
	m.footerStatus = ""
	return m, m.fetchApprovals(m.approvalsID, refreshID)
}

// updateApprovals consumes every key while the overlay is open, so none can
// reach the frame's bindings underneath it.
func (m model) updateApprovals(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.approvals.Pending() {
		// The decision is with the server. Closing would neither undo it nor
		// show its outcome, so the overlay waits for the answer.
		return m, nil
	}
	key := msg.String()
	if m.approvals.Confirming() {
		switch key {
		case "y":
			next, decision, ok := m.approvals.Confirm()
			if !ok {
				return m, nil
			}
			m.approvals = &next
			return m, m.resolveApprovals(m.approvalsID, decision)
		case "n", "esc":
			next := m.approvals.CancelConfirm()
			m.approvals = &next
		}
		return m, nil
	}
	if msg.Type == tea.KeySpace {
		key = " "
	}
	next := *m.approvals
	switch key {
	case "esc":
		m.approvals = nil
		return m, nil
	case "j", "down":
		next = next.Move(1)
	case "k", "up":
		next = next.Move(-1)
	case " ":
		next = next.ToggleSelect()
	case "*":
		next = next.ToggleSelectAll()
	case "a", "x":
		// Opens the confirmation only; nothing is sent until y.
		next, _ = next.BeginConfirm(key == "a")
	case "r":
		if next.Refreshing() {
			return m, nil
		}
		var refreshID uint64
		next, refreshID = next.BeginRefresh()
		m.approvals = &next
		return m, m.fetchApprovals(m.approvalsID, refreshID)
	}
	m.approvals = &next
	return m, nil
}

// fetchApprovals reads the pending list.
func (m model) fetchApprovals(overlayID, refreshID uint64) tea.Cmd {
	api := m.api
	return func() tea.Msg {
		desk, err := api.Approvals(context.Background())
		return approvalsLoadedMsg{overlayID: overlayID, refreshID: refreshID, desk: desk, err: err}
	}
}

// resolveApprovals sends the one decision the operator confirmed: a single
// resolve for one request, one bulk resolve for several.
func (m model) resolveApprovals(overlayID uint64, decision panes.ApprovalDecision) tea.Cmd {
	api := m.api
	return func() tea.Msg {
		results, err := sendApprovalDecision(api, decision)
		return approvalsActionMsg{overlayID: overlayID, decision: decision, results: results, err: err}
	}
}

func sendApprovalDecision(api *client.Client, decision panes.ApprovalDecision) ([]client.ApprovalItemResult, error) {
	ctx := context.Background()
	if len(decision.IDs) == 1 {
		id := decision.IDs[0]
		if _, err := api.ResolveApproval(ctx, id, decision.Approve); err != nil {
			return nil, err
		}
		return []client.ApprovalItemResult{{ID: id, OK: true}}, nil
	}
	res, err := api.ResolveApprovals(ctx, decision.IDs, decision.Approve)
	if err != nil {
		return nil, err
	}
	return res.Results, nil
}

func (m model) handleApprovalsLoaded(msg approvalsLoadedMsg) (tea.Model, tea.Cmd) {
	if m.approvals == nil || m.approvalsID != msg.overlayID {
		return m, nil
	}
	next := m.approvals.SetSnapshot(msg.refreshID, msg.desk, msg.err)
	m.approvals = &next
	return m, nil
}

// handleApprovalsAction records a decision's outcome and re-reads the list. The
// re-read follows a failure too: a bulk call may have resolved some ids before
// one failed, and another operator may have resolved others meanwhile.
func (m model) handleApprovalsAction(msg approvalsActionMsg) (tea.Model, tea.Cmd) {
	if m.approvals == nil || m.approvalsID != msg.overlayID {
		return m, nil
	}
	next := m.approvals.SetActionResult(msg.decision, msg.results, msg.err)
	next, refreshID := next.BeginRefresh()
	m.approvals = &next
	return m, m.fetchApprovals(m.approvalsID, refreshID)
}
