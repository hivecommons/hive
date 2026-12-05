package dashboard

import (
	"net/http"

	"github.com/hivecommons/hive/pkg/hub/spoke"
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

// MeetingsImproveHeartbeatFunc returns the loop's hub heartbeat summary.
type MeetingsImproveHeartbeatFunc func() *spoke.HeartbeatImprove

// SetMeetingsImproveHeartbeat installs the heartbeat summary source (nil
// removes it).
func (s *Server) SetMeetingsImproveHeartbeat(fn MeetingsImproveHeartbeatFunc) {
	s.meetingsAttendee.mu.Lock()
	defer s.meetingsAttendee.mu.Unlock()
	s.meetingsAttendee.improveHeartbeat = fn
}

// ImproveHeartbeat builds the Betty improvement block of the hub heartbeat:
// nil while the loop is off, which the hub reads as "no data".
func (s *Server) ImproveHeartbeat() *spoke.HeartbeatImprove {
	if s == nil {
		return nil
	}
	s.meetingsAttendee.mu.Lock()
	fn := s.meetingsAttendee.improveHeartbeat
	s.meetingsAttendee.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn()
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
