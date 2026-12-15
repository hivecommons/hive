package panes

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/theme"
)

// ReviewQueueOverlay is the `Q` overlay's state: the page GET
// /api/review/queue returned, in the server's order, and the cursor. It is
// read-only: resolving anything stays in the web dashboard and the approvals
// desk (hivecommons/hive#23377).
//
// The cursor is the item's ref, not an index, for the reason SessionsOverlay's
// is an id: the queue is re-ranked between reads, and an index would land on a
// neighbour. When the item has left the queue the cursor parks at the top.
type ReviewQueueOverlay struct {
	loading bool
	loaded  bool
	queue   client.ReviewQueue
	// listErr is a failed read, already phrased for the operator. It is what
	// keeps an unavailable queue from looking like an empty one.
	listErr     string
	selectedRef string
}

// NewReviewQueueOverlay returns the overlay in its loading state.
func NewReviewQueueOverlay() ReviewQueueOverlay { return ReviewQueueOverlay{loading: true} }

// Loading reports whether a read is outstanding.
func (o ReviewQueueOverlay) Loading() bool { return o.loading }

// Reload marks a fresh read as started, keeping the rows on screen.
func (o ReviewQueueOverlay) Reload() ReviewQueueOverlay {
	o.loading = true
	return o
}

// SetQueue records a successful read.
func (o ReviewQueueOverlay) SetQueue(q client.ReviewQueue) ReviewQueueOverlay {
	o.loading = false
	o.loaded = true
	o.listErr = ""
	o.queue = q
	if o.indexOf(o.selectedRef) < 0 {
		o.selectedRef = ""
		if len(q.Items) > 0 {
			o.selectedRef = q.Items[0].Ref()
		}
	}
	return o
}

// SetError records a failed read and drops the rows from an earlier one: a
// queue the caller can no longer read is not one to keep showing.
func (o ReviewQueueOverlay) SetError(err error) ReviewQueueOverlay {
	o.loading = false
	o.loaded = false
	o.queue = client.ReviewQueue{}
	o.selectedRef = ""
	switch {
	case client.IsUnauthorized(err):
		o.listErr = "Review queue unavailable: authentication required — set " +
			client.TokenEnv + " or " + client.CookieEnv
	case client.IsForbidden(err):
		o.listErr = "Review queue unavailable: access denied for this credential"
	default:
		o.listErr = fmt.Sprintf("Review queue unavailable: %v", err)
	}
	return o
}

// Move steps the cursor by delta, clamped at the list's edges.
func (o ReviewQueueOverlay) Move(delta int) ReviewQueueOverlay {
	n := len(o.queue.Items)
	if n == 0 {
		return o
	}
	i := min(max(max(o.indexOf(o.selectedRef), 0)+delta, 0), n-1)
	o.selectedRef = o.queue.Items[i].Ref()
	return o
}

// Selected returns the item under the cursor.
func (o ReviewQueueOverlay) Selected() (client.ReviewQueueItem, bool) {
	i := o.indexOf(o.selectedRef)
	if i < 0 {
		return client.ReviewQueueItem{}, false
	}
	return o.queue.Items[i], true
}

func (o ReviewQueueOverlay) indexOf(ref string) int {
	if ref == "" {
		return -1
	}
	for i, it := range o.queue.Items {
		if it.Ref() == ref {
			return i
		}
	}
	return -1
}

var (
	reviewQueueBoxStyle = lipgloss.NewStyle().
				Border(lipgloss.ThickBorder()).
				BorderForeground(theme.BorderFocus).
				Padding(0, 1)
	reviewQueueTitleStyle  = lipgloss.NewStyle().Bold(true)
	reviewQueueNoteStyle   = lipgloss.NewStyle().Faint(true)
	reviewQueueErrorStyle  = lipgloss.NewStyle().Bold(true)
	reviewQueueCursorStyle = lipgloss.NewStyle().Bold(true)
)

const (
	// reviewQueueEmptyNote is a successful read with nothing in it.
	reviewQueueEmptyNote = "The review queue is empty: nothing needs operator attention."
	reviewQueueScopeNote = "Read-only. Merge, close or approve from the web dashboard or the approvals desk (D)."
	// reviewQueueVisibleItems bounds the list (two lines each) so a long queue
	// cannot grow the box past the terminal; the window scrolls with the cursor.
	reviewQueueVisibleItems = 6
)

// View renders the overlay's box, sized to its content and capped to width.
func (o ReviewQueueOverlay) View(width int) string {
	contentWidth := min(96, max(1, width-6))
	var body strings.Builder
	body.WriteString(reviewQueueTitleStyle.Render("Review queue"))
	body.WriteString("\n")
	body.WriteString(reviewQueueNoteStyle.Render(reviewQueueScopeNote))
	body.WriteString("\n\n")
	body.WriteString(o.listBody(contentWidth))
	body.WriteString("\n\n")
	body.WriteString(reviewQueueNoteStyle.Render(o.footer()))
	return reviewQueueBoxStyle.Width(contentWidth).Render(body.String())
}

func (o ReviewQueueOverlay) listBody(width int) string {
	switch {
	case o.listErr != "":
		return reviewQueueErrorStyle.Render(o.listErr)
	case !o.loaded:
		return "Loading review queue…"
	case len(o.queue.Items) == 0:
		return reviewQueueEmptyNote
	}
	clip := lipgloss.NewStyle().Inline(true).MaxWidth(max(1, width))
	var out strings.Builder
	selected := o.indexOf(o.selectedRef)
	start, end := o.window(selected)
	for i := start; i < end; i++ {
		it := o.queue.Items[i]
		cursor := "  "
		if i == selected {
			cursor = reviewQueueCursorStyle.Render("▸ ")
		}
		out.WriteString(clip.Render(fmt.Sprintf("%s%d. %s  %s", cursor, it.Position, it.Ref(), it.Title)) + "\n")
		out.WriteString(clip.Render("     do:  "+it.Action()) + "\n")
		out.WriteString(clip.Render("     why: "+it.Why()) + "\n")
	}
	count := fmt.Sprintf("%d of %d", selected+1, len(o.queue.Items))
	if o.queue.HasMore {
		count += fmt.Sprintf(" shown (%d in the queue)", o.queue.Total)
	}
	out.WriteString(reviewQueueNoteStyle.Render(count))
	if o.loading {
		out.WriteString(reviewQueueNoteStyle.Render("  refreshing…"))
	}
	return out.String()
}

func (o ReviewQueueOverlay) window(selected int) (int, int) {
	n := len(o.queue.Items)
	if n <= reviewQueueVisibleItems {
		return 0, n
	}
	start := max(selected-reviewQueueVisibleItems/2, 0)
	if start+reviewQueueVisibleItems > n {
		start = n - reviewQueueVisibleItems
	}
	return start, start + reviewQueueVisibleItems
}

func (o ReviewQueueOverlay) footer() string {
	if o.loaded && len(o.queue.Items) > 0 {
		return "j/k move  r refresh  esc close"
	}
	return "r refresh  esc close"
}
