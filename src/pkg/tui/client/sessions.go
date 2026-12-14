package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// This file is the TUI's read of the dashboard's Inception sessions — the
// named CLI-agent terminal sessions operators start from the web dashboard
// (pkg/dashboard/api_sessions.go) — and the attach to one of them through the
// same /terminal proxy agent terminals use (terminal.go). It discovers and
// attaches only: creating, renaming, closing or publishing a session stays in
// the web dashboard.

const (
	// SessionTmuxPrefix mirrors pkg/dashboard's sessionTmuxPrefix: the tmux
	// session for Inception session <id> is "hive-sess-<id>". A session-bound
	// handoff code opens exactly that ?arg= and nothing else, so DialSession
	// builds the name from the id rather than trusting a display field.
	SessionTmuxPrefix = "hive-sess-"

	// SessionStatusRunning is the only status with a terminal to attach to;
	// preparing, ended, failed and deleting sessions have none.
	SessionStatusRunning = "running"
)

// InceptionSession is one row of GET /api/sessions, trimmed to what the TUI
// shows and needs to attach. ID is the identity: names are free text and need
// not be unique, so nothing addresses a session by Name.
type InceptionSession struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Group          string `json:"group"`
	Vendor         string `json:"vendor"`
	Creator        string `json:"creator"`
	Status         string `json:"status"`
	Attached       int    `json:"attached"`
	Shared         bool   `json:"shared"`
	KeyboardHolder string `json:"keyboard_holder"`
	KeyboardMine   bool   `json:"keyboard_mine"`
}

// Running reports whether the session has a live terminal to attach to.
func (s InceptionSession) Running() bool { return s.Status == SessionStatusRunning }

// Label is the session's display name, falling back to its id for a session
// that was never named.
func (s InceptionSession) Label() string {
	if name := strings.TrimSpace(s.Name); name != "" {
		return name
	}
	return s.ID
}

// SessionList is GET /api/sessions. Enabled is false when the hive has
// sessions turned off (the endpoint then answers 200 with an empty list), which
// the TUI must not report as "no sessions".
type SessionList struct {
	Enabled  bool               `json:"enabled"`
	Sessions []InceptionSession `json:"sessions"`
}

// Sessions lists the Inception sessions the caller may see. The server filters
// by visibility (creator, owner, or shared), so an empty list on an enabled
// hive means "none visible to you", not necessarily "none at all".
func (c *Client) Sessions(ctx context.Context) (SessionList, error) {
	var list SessionList
	if err := c.getJSON(ctx, "/api/sessions", &list); err != nil {
		return SessionList{}, err
	}
	return list, nil
}

// DialSession opens the terminal of Inception session id through the
// dashboard's /terminal proxy.
//
// Unlike DialTerminal it always mints the handoff code first, and a failed
// mint is final: the code is BOUND to this session id (handleCreateTerminalHandoff
// answers 404 for a session that is gone or not visible and 409 for one that
// is no longer running), so the mint is the server's own check that the chosen
// session still exists — and the bound code cannot open any other session,
// whatever its name. Errors come back as *APIError so the caller can tell a
// vanished session (IsSessionGone) from a refused credential.
func (c *Client) DialSession(ctx context.Context, id string) (*TerminalSession, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("attach session: session id is required")
	}
	code, err := c.createTerminalHandoff(ctx, map[string]string{"session": id})
	if err != nil {
		return nil, err
	}
	return c.dialTerminalWS(ctx, SessionTmuxPrefix+id, code)
}

// IsSessionGone reports whether err is the dashboard saying the chosen session
// is no longer attachable: 404 (removed, or sessions switched off) or 409 (it
// stopped running). Either way the list the operator chose from is stale.
func IsSessionGone(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusConflict
}
