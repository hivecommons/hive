package tui

import (
	"context"
	"sync"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// Fleet overlay (hivecommons/hive#23374): `F` opens the circuit breaker, Drain
// mode and the governor boost, the fleet-wide controls the web dashboard
// offers, over the same dashboard API.
//
// Every write goes through the same three steps: enter opens a y/n
// confirmation for the action the row's CURRENT state allows, y sends exactly
// that one request, and the answer is followed by a fresh read of all three
// controls so the overlay shows what the server now reports rather than what
// the TUI expected. A cancelled confirmation sends nothing, and a refused or
// failed write is shown as a failure and never as a receipt.

// fleetSnapshotMsg is one read of the three controls. overlayID retires reads
// for a closed or reopened overlay; refreshID retires reads superseded by a
// newer one on the same overlay.
type fleetSnapshotMsg struct {
	overlayID uint64
	refreshID uint64
	snap      panes.FleetSnapshot
}

// fleetActionMsg is the answer to one confirmed write.
type fleetActionMsg struct {
	overlayID uint64
	action    panes.FleetAction
	err       error
}

// openFleet raises the overlay and issues its first read.
func (m model) openFleet() (tea.Model, tea.Cmd) {
	m.fleetSeq++
	m.fleetID = m.fleetSeq
	overlay, refreshID := panes.NewFleetOverlay().BeginRefresh()
	m.fleet = &overlay
	m.footerStatus = ""
	return m, m.fetchFleet(m.fleetID, refreshID)
}

// updateFleet consumes every key while the overlay is open, so none can reach
// the frame's bindings underneath it.
func (m model) updateFleet(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.fleet.Pending() {
		// The write is with the server. Closing would neither undo it nor show
		// its outcome, so the overlay waits for the answer.
		return m, nil
	}
	key := msg.String()
	if m.fleet.Confirming() {
		switch key {
		case "y":
			next, action, ok := m.fleet.Confirm()
			if !ok {
				return m, nil
			}
			m.fleet = &next
			return m, m.fleetAction(m.fleetID, action)
		case "n", "esc":
			next := m.fleet.CancelConfirm()
			m.fleet = &next
		}
		return m, nil
	}
	switch key {
	case "esc":
		m.fleet = nil
	case "j", "down":
		next := m.fleet.Move(1)
		m.fleet = &next
	case "k", "up":
		next := m.fleet.Move(-1)
		m.fleet = &next
	case "enter":
		// Opens the confirmation only; nothing is sent until y.
		next, _ := m.fleet.BeginConfirm()
		m.fleet = &next
	}
	return m, nil
}

// fetchFleet reads the three controls concurrently, so one slow or failing
// endpoint neither delays nor blanks the other two rows.
func (m model) fetchFleet(overlayID, refreshID uint64) tea.Cmd {
	api := m.api
	return func() tea.Msg {
		ctx := context.Background()
		var snap panes.FleetSnapshot
		var wg sync.WaitGroup
		wg.Go(func() { snap.Breaker, snap.BreakerErr = api.Breaker(ctx) })
		wg.Go(func() { snap.Drain, snap.DrainErr = api.ProducerHold(ctx) })
		wg.Go(func() { snap.Boost, snap.BoostErr = api.GovernorBoost(ctx) })
		wg.Wait()
		return fleetSnapshotMsg{overlayID: overlayID, refreshID: refreshID, snap: snap}
	}
}

// fleetAction sends the one write the operator confirmed.
func (m model) fleetAction(overlayID uint64, action panes.FleetAction) tea.Cmd {
	api := m.api
	return func() tea.Msg {
		return fleetActionMsg{overlayID: overlayID, action: action, err: sendFleetAction(api, action)}
	}
}

func sendFleetAction(api *client.Client, action panes.FleetAction) error {
	ctx := context.Background()
	var err error
	switch action {
	case panes.FleetEngageBreaker:
		_, err = api.EngageBreaker(ctx)
	case panes.FleetReleaseBreaker:
		_, err = api.ReleaseBreaker(ctx)
	case panes.FleetEnableDrain:
		_, err = api.SetProducerHold(ctx, true)
	case panes.FleetDisableDrain:
		_, err = api.SetProducerHold(ctx, false)
	case panes.FleetSetBoost:
		_, err = api.StartGovernorBoost(ctx)
	case panes.FleetClearBoost:
		_, err = api.StopGovernorBoost(ctx)
	}
	return err
}

func (m model) handleFleetSnapshot(msg fleetSnapshotMsg) (tea.Model, tea.Cmd) {
	if m.fleet == nil || m.fleetID != msg.overlayID {
		return m, nil
	}
	next := m.fleet.SetSnapshot(msg.refreshID, msg.snap)
	m.fleet = &next
	return m, nil
}

// handleFleetAction records a write's outcome and re-reads the controls. The
// re-read follows a failure too: a 5xx may have changed state before it failed,
// and the overlay only ever shows state the server reported.
func (m model) handleFleetAction(msg fleetActionMsg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	if m.fleet != nil && m.fleetID == msg.overlayID {
		next := m.fleet.SetActionResult(msg.action, msg.err)
		next, refreshID := next.BeginRefresh()
		m.fleet = &next
		cmds = append(cmds, m.fetchFleet(m.fleetID, refreshID))
	}
	if msg.err == nil {
		m.footerStatus = msg.action.Done()
		// The breaker and Drain mode pause and resume agents, and a boost
		// changes their cadence, so the panes underneath are stale now.
		cmds = append(cmds, m.poll())
	}
	return m, tea.Batch(cmds...)
}
