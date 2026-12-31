package dashboard

import (
	"net/http"
	"strings"
	"time"
)

// Stdio client build sighting (#12318). Split out of server.go, which is over
// its file-size ratchet baseline (hivecommons/hive#20019) and cannot grow; the
// User-Agent parser these methods share with the admin-mcp endpoint is
// parseStdioBuildFromUserAgent (admin_mcp.go).

// RecordStdioBuild records the last-seen stdio client build and the time it was seen (#12318).
func (s *Server) RecordStdioBuild(build string, at time.Time) {
	if s == nil {
		return
	}
	build = strings.TrimSpace(build)
	if build == "" {
		return
	}
	s.stdioBuildMu.Lock()
	s.lastSeenStdio = build
	s.lastSeenStdioAt = at
	s.stdioBuildMu.Unlock()
}

// RecordStdioFromRequest inspects the User-Agent header of an incoming request
// and records the stdio build sighting if sent by a stdio client (#12318).
// It is hooked into /api/version, /api/status and /api/status/summary because
// the stdio hive-admin-mcp binary serves its read tools from those REST paths
// through hivectl.Client and never calls /api/admin/mcp itself. Only a
// validated hive-admin-mcp/<version>+<short> UA is recorded (see
// parseStdioBuildFromUserAgent), so dashboard sessions and the hivectl CLI
// polling the same paths cannot clobber a genuine sighting.
func (s *Server) RecordStdioFromRequest(r *http.Request) {
	if s == nil || r == nil {
		return
	}
	if ua := r.Header.Get("User-Agent"); ua != "" {
		if build := parseStdioBuildFromUserAgent(ua); build != "" {
			s.RecordStdioBuild(build, time.Now().UTC())
		}
	}
}

// LastSeenStdio returns the recorded last-seen stdio build and sighting timestamp (#12318).
func (s *Server) LastSeenStdio() (string, time.Time) {
	if s == nil {
		return "", time.Time{}
	}
	s.stdioBuildMu.RLock()
	defer s.stdioBuildMu.RUnlock()
	return s.lastSeenStdio, s.lastSeenStdioAt
}
