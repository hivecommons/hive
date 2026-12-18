package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// ── Inception sessions overlay (#23380) ─────────────────────────────────────
//
// `S` lists the Inception sessions GET /api/sessions returns and attaches to
// the chosen one through the same remote-terminal bridge `a` uses for a remote
// agent (attach_remote.go). Sessions are always attached through the
// dashboard: they run inside the hive under their own tmux servers, so a local
// `tmux attach` has nothing to find even on a co-located install.
//
// The attach is addressed by session ID end to end — overlay cursor, handoff
// body, bound code, ?arg= — never by display name, which need not be unique.

// sessionsListMsg is a list call's result for one overlay.
type sessionsListMsg struct {
	overlayID uint64
	list      client.SessionList
	err       error
}

// sessionAttachReadyMsg is a session dial's result: a connected bridge, or the
// error that stopped it before the TUI suspended.
type sessionAttachReadyMsg struct {
	overlayID uint64
	session   client.InceptionSession
	remote    *remoteAttach
	err       error
}

// sessionAttachDoneMsg arrives after the operator detaches (or the session
// ends) and Bubble Tea has restored the terminal.
type sessionAttachDoneMsg struct {
	overlayID uint64
	session   client.InceptionSession
	err       error
}

func (m model) openSessions() (tea.Model, tea.Cmd) {
	m.sessionsSeq++
	m.sessionsID = m.sessionsSeq
	overlay := panes.NewSessionsOverlay()
	m.sessions = &overlay
	m.footerStatus = ""
	return m, m.fetchSessions(m.sessionsID)
}

func (m model) fetchSessions(overlayID uint64) tea.Cmd {
	return func() tea.Msg {
		list, err := m.api.Sessions(context.Background())
		return sessionsListMsg{overlayID: overlayID, list: list, err: err}
	}
}

// reloadSessions marks the open overlay as refreshing and re-reads the list.
func (m model) reloadSessions() (model, tea.Cmd) {
	next := m.sessions.Reload()
	m.sessions = &next
	return m, m.fetchSessions(m.sessionsID)
}

// updateSessions consumes EVERY key while the overlay is open, like the other
// overlays: no letter reaches the frame underneath.
func (m model) updateSessions(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		if m.sessions.Pending() {
			// The dial is in flight; its result must land on this overlay.
			return m, nil
		}
		m.sessions = nil
		return m, nil
	case "j", "down":
		next := m.sessions.Move(1)
		m.sessions = &next
		return m, nil
	case "k", "up":
		next := m.sessions.Move(-1)
		m.sessions = &next
		return m, nil
	case "r":
		if m.sessions.Pending() || m.sessions.Loading() {
			return m, nil
		}
		return m.reloadSessions()
	case "enter":
		// attachPending is shared with `a`: an agent attach still preparing
		// must not race a session attach for the terminal.
		if m.attachPending {
			return m, nil
		}
		next, session, ok := m.sessions.BeginAttach()
		m.sessions = &next
		if !ok {
			return m, nil
		}
		m.attachPending = true
		return m, prepareSessionAttach(m.sessionsID, session, m.api)
	default:
		return m, nil
	}
}

// prepareSessionAttach dials the chosen session before the TUI suspends, so a
// vanished session or a refused credential stays in the overlay instead of
// flashing the terminal.
func prepareSessionAttach(overlayID uint64, session client.InceptionSession, api *client.Client) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), attachDialTimeout)
		defer cancel()
		conn, err := api.DialSession(ctx, session.ID)
		if err != nil {
			return sessionAttachReadyMsg{overlayID: overlayID, session: session, err: err}
		}
		bridge := &remoteAttach{
			tmuxName: client.SessionTmuxPrefix + session.ID,
			title:    "Inception session " + strconv.Quote(session.Label()),
			session:  conn,
			target:   api.BaseURL(),
		}
		return sessionAttachReadyMsg{overlayID: overlayID, session: session, remote: bridge}
	}
}

func (m model) handleSessionsList(msg sessionsListMsg) (tea.Model, tea.Cmd) {
	if m.sessions == nil || m.sessionsID != msg.overlayID {
		return m, nil
	}
	var next panes.SessionsOverlay
	if msg.err != nil {
		next = m.sessions.SetListError(msg.err)
	} else {
		next = m.sessions.SetList(msg.list)
	}
	m.sessions = &next
	return m, nil
}

func (m model) handleSessionAttachReady(msg sessionAttachReadyMsg) (tea.Model, tea.Cmd) {
	current := m.sessions != nil && m.sessionsID == msg.overlayID
	if msg.err != nil {
		m.attachPending = false
		if !current {
			return m, nil
		}
		next := m.sessions.EndAttach(sessionAttachFailureStatus(msg.session, msg.err))
		m.sessions = &next
		if client.IsSessionGone(msg.err) {
			// The list the operator chose from is stale; show the current one.
			return m.reloadSessions()
		}
		return m, nil
	}
	if !current {
		// Unreachable while esc is refused during a pending attach, but a
		// connection nobody will drive must not be left open.
		m.attachPending = false
		_ = msg.remote.session.Close()
		return m, nil
	}
	overlayID, session := msg.overlayID, msg.session
	return m, tea.Exec(msg.remote, func(err error) tea.Msg {
		return sessionAttachDoneMsg{overlayID: overlayID, session: session, err: err}
	})
}

// handleSessionAttachDone is the return to the TUI. The overlay is still open
// (it is where the operator came from), so it re-reads the list — attach
// counts and statuses moved while they were away — and the fleet is refreshed
// as after any attach.
func (m model) handleSessionAttachDone(msg sessionAttachDoneMsg) (tea.Model, tea.Cmd) {
	m.attachPending = false
	notice := ""
	if msg.err != nil {
		notice = fmt.Sprintf("Session %s: %v — your last keystrokes may not have arrived",
			panes.SessionRef(msg.session), msg.err)
	}
	if m.sessions == nil || m.sessionsID != msg.overlayID {
		if notice != "" {
			m.footerStatus = notice
		}
		return m, m.poll()
	}
	next := m.sessions.EndAttach(notice)
	m.sessions = &next
	var reload tea.Cmd
	m, reload = m.reloadSessions()
	return m, tea.Batch(reload, m.poll())
}

// sessionAttachFailureStatus phrases a failed session dial. The three outcomes
// the operator acts on differently are kept apart: the session vanished
// between list and attach (404 removed / 409 stopped), the credential is
// missing (401), or it does not reach this session (403).
func sessionAttachFailureStatus(session client.InceptionSession, err error) string {
	ref := panes.SessionRef(session)
	var apiErr *client.APIError
	status := 0
	if errors.As(err, &apiErr) {
		status = apiErr.StatusCode
	}
	switch {
	case status == http.StatusNotFound:
		return "Session " + ref + " no longer exists — it was removed before attach"
	case status == http.StatusConflict:
		return "Session " + ref + " stopped running before attach"
	case client.IsUnauthorized(err):
		return "Attach failed: authentication required — set " + client.TokenEnv + " or " + client.CookieEnv
	case client.IsForbidden(err):
		return "Attach to session " + ref + " denied for this credential"
	}
	return "Attach to session " + ref + " failed: " + err.Error()
}
