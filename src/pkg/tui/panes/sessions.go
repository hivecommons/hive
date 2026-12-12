package panes

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/theme"
)

// SessionsOverlay is the `S` overlay's state: the Inception sessions
// GET /api/sessions returned, the cursor, and whether an attach is in flight.
//
// Like ModelPicker it is an overlay rather than a grid Pane, and takes its keys
// from the app's modal branch (app.go's updateSessions).
//
// THE CURSOR IS AN ID, NOT AN INDEX. The list is re-read on open, on `r`, and
// after every attach; sessions start, end and get renamed between reads, and
// two sessions may carry the same name. An index would silently move the
// cursor onto a neighbour when the list shifts, and a name would pick
// whichever duplicate came first — either way enter would attach to a session
// the operator did not choose. The selected id survives a reload; if that
// session is gone the cursor parks at the top and the overlay says why.
type SessionsOverlay struct {
	// loading is true from open (or reload) until the list call answers.
	loading bool
	// loaded is true once a list call has succeeded.
	loaded bool
	// enabled is the list's own flag: false means the hive has sessions off,
	// which is a different answer from "on, and none visible to you".
	enabled bool
	// sessions is the last successful list, in the server's order.
	sessions []client.InceptionSession
	// listErr is a failed list call, already phrased for the operator.
	listErr string

	// selectedID is the session under the cursor.
	selectedID string

	// pendingID is the session an attach is in flight for (dial, then the
	// suspended terminal). Non-empty blocks a second attach and esc.
	pendingID string
	// notice is the last attach outcome the operator has to read: a session
	// that vanished before attach, a refused credential, or a dropped
	// connection. Cleared by the next attach attempt.
	notice string
}

// NewSessionsOverlay returns the overlay in its loading state: the app opens it
// and issues the list call in the same Update.
func NewSessionsOverlay() SessionsOverlay {
	return SessionsOverlay{loading: true}
}

// Loading reports whether a list call is outstanding.
func (o SessionsOverlay) Loading() bool { return o.loading }

// Pending reports whether an attach is in flight.
func (o SessionsOverlay) Pending() bool { return o.pendingID != "" }

// Notice returns the last attach outcome shown in the overlay.
func (o SessionsOverlay) Notice() string { return o.notice }

// Reload marks a fresh list call as started, keeping the current rows and
// cursor on screen until it answers.
func (o SessionsOverlay) Reload() SessionsOverlay {
	o.loading = true
	return o
}

// SetList records a successful list call. The cursor stays on the session it
// was on, by id; when that session is no longer listed it moves to the first
// row.
func (o SessionsOverlay) SetList(list client.SessionList) SessionsOverlay {
	o.loading = false
	o.loaded = true
	o.enabled = list.Enabled
	o.listErr = ""
	o.sessions = list.Sessions
	if o.indexOf(o.selectedID) < 0 {
		o.selectedID = ""
		if len(o.sessions) > 0 {
			o.selectedID = o.sessions[0].ID
		}
	}
	return o
}

// SetListError records a failed list call. A 401 and a 403 are the two
// outcomes that mean "you may not see this", and each says what fixes it; the
// rows from an earlier successful read are dropped, because a list the
// caller is no longer allowed to read is not one to attach from.
func (o SessionsOverlay) SetListError(err error) SessionsOverlay {
	o.loading = false
	o.loaded = false
	o.sessions = nil
	o.selectedID = ""
	switch {
	case client.IsUnauthorized(err):
		o.listErr = "Sessions unavailable: authentication required — set " +
			client.TokenEnv + " or " + client.CookieEnv
	case client.IsForbidden(err):
		o.listErr = "Sessions unavailable: access denied for this credential"
	default:
		o.listErr = fmt.Sprintf("Sessions unavailable: %v", err)
	}
	return o
}

// Move steps the cursor by delta, clamped at the list's edges.
func (o SessionsOverlay) Move(delta int) SessionsOverlay {
	if len(o.sessions) == 0 {
		return o
	}
	i := o.indexOf(o.selectedID)
	if i < 0 {
		i = 0
	}
	i = min(max(i+delta, 0), len(o.sessions)-1)
	o.selectedID = o.sessions[i].ID
	return o
}

// Selected returns the session under the cursor. ok is false with nothing
// listed.
func (o SessionsOverlay) Selected() (client.InceptionSession, bool) {
	i := o.indexOf(o.selectedID)
	if i < 0 {
		return client.InceptionSession{}, false
	}
	return o.sessions[i], true
}

// BeginAttach starts an attach to the session under the cursor. It refuses —
// ok false — while one is already in flight, with nothing selected, or when
// the selected session is not running, in which case the notice says why.
func (o SessionsOverlay) BeginAttach() (SessionsOverlay, client.InceptionSession, bool) {
	if o.Pending() {
		return o, client.InceptionSession{}, false
	}
	s, ok := o.Selected()
	if !ok {
		return o, client.InceptionSession{}, false
	}
	if !s.Running() {
		o.notice = fmt.Sprintf("Session %s is %s; only a running session can be attached",
			SessionRef(s), statusOrUnknown(s.Status))
		return o, client.InceptionSession{}, false
	}
	o.pendingID = s.ID
	o.notice = ""
	return o, s, true
}

// EndAttach clears the in-flight attach and records its outcome ("" for a
// clean detach).
func (o SessionsOverlay) EndAttach(notice string) SessionsOverlay {
	o.pendingID = ""
	o.notice = notice
	return o
}

func (o SessionsOverlay) indexOf(id string) int {
	if id == "" {
		return -1
	}
	for i, s := range o.sessions {
		if s.ID == id {
			return i
		}
	}
	return -1
}

// SessionRef names a session unambiguously: its display name and its id,
// because names are not unique.
func SessionRef(s client.InceptionSession) string {
	if strings.TrimSpace(s.Name) == "" {
		return s.ID
	}
	return fmt.Sprintf("%q [%s]", s.Name, s.ID)
}

func statusOrUnknown(status string) string {
	if status == "" {
		return "in an unknown state"
	}
	return status
}

var (
	sessionsBoxStyle = lipgloss.NewStyle().
				Border(lipgloss.ThickBorder()).
				BorderForeground(theme.BorderFocus).
				Padding(0, 1)
	sessionsTitleStyle  = lipgloss.NewStyle().Bold(true)
	sessionsNoteStyle   = lipgloss.NewStyle().Faint(true)
	sessionsErrorStyle  = lipgloss.NewStyle().Bold(true)
	sessionsCursorStyle = lipgloss.NewStyle().Bold(true)
)

const (
	// sessionsDisabledNote is enabled=false: the hive has sessions off.
	sessionsDisabledNote = "Inception sessions are not enabled on this hive."
	// sessionsEmptyNote is an enabled hive with nothing the caller may see.
	// The server lists only sessions the caller created, owns, or that are
	// shared, so "none" would overstate what this read proves.
	sessionsEmptyNote = "No Inception sessions are visible to you on this hive."
	// sessionsScopeNote says what this overlay is not.
	sessionsScopeNote = "Start, rename or publish sessions from the web dashboard."
	// sessionsVisibleRows bounds the list so a busy hive cannot grow the box
	// past the terminal; the window scrolls with the cursor.
	sessionsVisibleRows = 10
)

// View renders the overlay's box, sized to its content and capped to width.
func (o SessionsOverlay) View(width int) string {
	contentWidth := min(76, max(1, width-6))
	var body strings.Builder
	body.WriteString(sessionsTitleStyle.Render("Inception sessions"))
	body.WriteString("\n")
	body.WriteString(sessionsNoteStyle.Render(sessionsScopeNote))
	body.WriteString("\n\n")
	if o.notice != "" {
		body.WriteString(sessionsErrorStyle.Render(o.notice))
		body.WriteString("\n\n")
	}
	body.WriteString(o.listBody(contentWidth))
	body.WriteString("\n\n")
	body.WriteString(sessionsNoteStyle.Render(o.footer()))
	return sessionsBoxStyle.Width(contentWidth).Render(body.String())
}

func (o SessionsOverlay) listBody(width int) string {
	switch {
	case o.listErr != "":
		return sessionsErrorStyle.Render(o.listErr)
	case !o.loaded:
		return "Loading sessions…"
	case !o.enabled:
		return sessionsDisabledNote
	case len(o.sessions) == 0:
		return sessionsEmptyNote
	}
	clip := lipgloss.NewStyle().Inline(true).MaxWidth(max(1, width))
	var out strings.Builder
	selected := o.indexOf(o.selectedID)
	start, end := o.window(selected)
	for i := start; i < end; i++ {
		s := o.sessions[i]
		cursor := "  "
		if i == selected {
			cursor = sessionsCursorStyle.Render("▸ ")
		}
		out.WriteString(clip.Render(cursor+sessionRow(s, o.pendingID == s.ID)) + "\n")
	}
	out.WriteString(sessionsNoteStyle.Render(fmt.Sprintf("%d of %d", selected+1, len(o.sessions))))
	if o.loading {
		out.WriteString(sessionsNoteStyle.Render("  refreshing…"))
	}
	return out.String()
}

// sessionRow is one list line. The id is always shown: it is what the attach
// is addressed to, and the only thing that tells two same-named sessions
// apart.
func sessionRow(s client.InceptionSession, attaching bool) string {
	name := s.Name
	if strings.TrimSpace(name) == "" {
		name = "(unnamed)"
	}
	if lipgloss.Width(name) > 24 {
		name = string([]rune(name)[:23]) + "…"
	}
	parts := []string{fmt.Sprintf("%-24s", name), s.ID, statusOrUnknown(s.Status)}
	if s.Vendor != "" {
		parts = append(parts, s.Vendor)
	}
	if s.Creator != "" {
		parts = append(parts, "by "+s.Creator)
	}
	if s.Running() {
		parts = append(parts, fmt.Sprintf("%d attached", s.Attached))
		// Only the keyboard holder's terminal is writable; everyone else's
		// attach is read-only, so say whose it is before they attach.
		switch {
		case s.KeyboardMine:
			parts = append(parts, "keyboard: you")
		case s.KeyboardHolder != "":
			parts = append(parts, "keyboard: "+s.KeyboardHolder)
		}
	}
	if attaching {
		parts = append(parts, "attaching…")
	}
	return strings.Join(parts, "  ")
}

func (o SessionsOverlay) window(selected int) (int, int) {
	n := len(o.sessions)
	if n <= sessionsVisibleRows {
		return 0, n
	}
	start := max(selected-sessionsVisibleRows/2, 0)
	if start+sessionsVisibleRows > n {
		start = n - sessionsVisibleRows
	}
	return start, start + sessionsVisibleRows
}

func (o SessionsOverlay) footer() string {
	switch {
	case o.Pending():
		return "attaching…"
	case o.loaded && len(o.sessions) > 0:
		return "j/k move  enter attach  r refresh  esc close"
	default:
		return "r refresh  esc close"
	}
}
