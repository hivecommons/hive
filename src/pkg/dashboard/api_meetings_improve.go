package dashboard

import (
	"net/http"
)

// Betty improvement (meetings.persona.improve): a compact view of the
// continual-improvement loop. Owner or read-write, like the rest of the
// Meeting attendee settings. pkg/dashboard never imports pkg/meetings; the
// loop arrives through MeetingsImproveFunc (cmd/hive implements it), so the
// view is passed through as JSON as-is.

// MeetingsImproveFunc returns the compact improvement view.
type MeetingsImproveFunc func() (any, error)

// SetMeetingsImproveSource installs the improvement view (nil removes it).
func (s *Server) SetMeetingsImproveSource(fn MeetingsImproveFunc) {
	s.meetingsAttendee.mu.Lock()
	defer s.meetingsAttendee.mu.Unlock()
	s.meetingsAttendee.improve = fn
}

func (s *Server) registerMeetingsImproveRoutes() {
	s.mux.HandleFunc("GET /api/meetings/improve", s.handleMeetingsImprove)
}

func (s *Server) handleMeetingsImprove(w http.ResponseWriter, r *http.Request) {
	if !s.meetingsPersonaConfigReady(w, r) {
		return
	}
	s.meetingsAttendee.mu.Lock()
	fn := s.meetingsAttendee.improve
	s.meetingsAttendee.mu.Unlock()
	if fn == nil {
		jsonError(w, "Betty improvement is off on this hive (meetings.persona.improve)", http.StatusServiceUnavailable)
		return
	}
	out, err := fn()
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	jsonResponse(w, out)
}
