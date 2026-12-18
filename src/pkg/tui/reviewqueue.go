package tui

import (
	"context"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// ── Review queue overlay (#23377) ───────────────────────────────────────────
//
// `Q` lists what GET /api/review/queue ranks as needing operator attention.
// It is read-only: no key here writes anything.

// reviewQueueMsg is a read's result for one overlay.
type reviewQueueMsg struct {
	overlayID uint64
	queue     client.ReviewQueue
	err       error
}

func (m model) openReviewQueue() (tea.Model, tea.Cmd) {
	m.reviewQueueSeq++
	m.reviewQueueID = m.reviewQueueSeq
	overlay := panes.NewReviewQueueOverlay()
	m.reviewQueue = &overlay
	m.footerStatus = ""
	return m, m.fetchReviewQueue(m.reviewQueueID)
}

func (m model) fetchReviewQueue(overlayID uint64) tea.Cmd {
	api := m.api
	return func() tea.Msg {
		q, err := api.ReviewQueue(context.Background())
		return reviewQueueMsg{overlayID: overlayID, queue: q, err: err}
	}
}

// updateReviewQueue consumes EVERY key while the overlay is open, like the
// other overlays: no letter reaches the frame underneath.
func (m model) updateReviewQueue(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.reviewQueue = nil
	case "j", "down":
		next := m.reviewQueue.Move(1)
		m.reviewQueue = &next
	case "k", "up":
		next := m.reviewQueue.Move(-1)
		m.reviewQueue = &next
	case "r":
		if m.reviewQueue.Loading() {
			return m, nil
		}
		next := m.reviewQueue.Reload()
		m.reviewQueue = &next
		return m, m.fetchReviewQueue(m.reviewQueueID)
	}
	return m, nil
}

func (m model) handleReviewQueue(msg reviewQueueMsg) (tea.Model, tea.Cmd) {
	if m.reviewQueue == nil || m.reviewQueueID != msg.overlayID {
		return m, nil
	}
	var next panes.ReviewQueueOverlay
	if msg.err != nil {
		next = m.reviewQueue.SetError(msg.err)
	} else {
		next = m.reviewQueue.SetQueue(msg.queue)
	}
	m.reviewQueue = &next
	return m, nil
}
