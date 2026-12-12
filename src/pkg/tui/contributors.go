package tui

import (
	"context"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// contributorsMsg is the asynchronous result of a roster read for the
// Contributors overlay (#23382). overlayID retires answers that belong to an
// overlay the operator has since closed and reopened.
type contributorsMsg struct {
	overlayID uint64
	roster    client.ContributorRoster
	err       error
}

// openContributors raises the read-only Contributors overlay and issues the
// first roster read in the same Update, so there is no frame in which it is
// open with nothing asked for.
func (m model) openContributors() (tea.Model, tea.Cmd) {
	m.contributorsSeq++
	m.contributorsID = m.contributorsSeq
	overlay := panes.NewContributorsOverlay()
	m.contributors = &overlay
	m.footerStatus = ""
	return m, m.fetchContributors(m.contributorsID)
}

// updateContributors consumes EVERY key while the overlay is open, like the
// other overlays, so nothing pressed inside it reaches the grid's bindings.
func (m model) updateContributors(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q", "C":
		m.contributors = nil
		return m, nil
	case "ctrl+c":
		return m.stopSSE(), tea.Quit
	case "j", "down":
		next := m.contributors.Move(1)
		m.contributors = &next
	case "k", "up":
		next := m.contributors.Move(-1)
		m.contributors = &next
	case "r":
		if m.contributors.Loading() {
			return m, nil
		}
		next := m.contributors.BeginRefresh()
		m.contributors = &next
		return m, m.fetchContributors(m.contributorsID)
	}
	return m, nil
}

func (m model) fetchContributors(overlayID uint64) tea.Cmd {
	api := m.api
	return func() tea.Msg {
		roster, err := api.Contributors(context.Background())
		return contributorsMsg{overlayID: overlayID, roster: roster, err: err}
	}
}

func (m model) handleContributors(msg contributorsMsg) (tea.Model, tea.Cmd) {
	if m.contributors == nil || m.contributorsID != msg.overlayID {
		return m, nil
	}
	var next panes.ContributorsOverlay
	if msg.err != nil {
		next = m.contributors.SetError(msg.err)
	} else {
		next = m.contributors.SetRoster(msg.roster)
	}
	m.contributors = &next
	return m, nil
}
