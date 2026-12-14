package dashboard

import (
	"net/http"
	"strconv"
)

// Meeting knowledge gaps API (meetings.persona.gaps): questions the meeting
// persona could not answer, recorded as gaps the hive fills. The Meetings
// panel reads GET /api/meetings/gaps for the open count and the most recent
// gaps. pkg/dashboard never imports pkg/meetings; the store arrives through
// MeetingsGapsService, which cmd/hive implements.
//
// The loop is tuned by meetings.persona.gaps.enabled (default on),
// meetings.persona.gaps.max_rows (the store cap) and
// meetings.persona.gaps.issue_repo (where the gap issues are filed).

// Gap summary limits.
const (
	// gapSummaryDefault is how many recent gaps the panel gets by default.
	gapSummaryDefault = 20
	// gapSummaryMax bounds the requested list.
	gapSummaryMax = 200
)

// MeetingsGapsService is the gap store as the dashboard sees it.
type MeetingsGapsService interface {
	// Summary returns the counts by status and the most recent gaps, newest
	// first, at most limit of them.
	Summary(limit int) (any, error)
}

type meetingsGapsHolder struct{ svc MeetingsGapsService }

// SetMeetingsGapsService installs the gap store (nil removes it).
func (s *Server) SetMeetingsGapsService(svc MeetingsGapsService) {
	s.meetingsGaps.Store(&meetingsGapsHolder{svc: svc})
}

func (s *Server) meetingsGapsService(w http.ResponseWriter) (MeetingsGapsService, bool) {
	h := s.meetingsGaps.Load()
	if h == nil || h.svc == nil {
		jsonError(w, "meeting knowledge gaps are not enabled on this hive (meetings.persona.gaps)", http.StatusServiceUnavailable)
		return nil, false
	}
	return h.svc, true
}

func (s *Server) registerMeetingsGapsRoutes() {
	s.mux.HandleFunc("GET /api/meetings/gaps", s.handleMeetingsGaps)
}

// handleMeetingsGaps is the Meetings panel's knowledge-gap view: the counts
// by status and the most recent gaps.
func (s *Server) handleMeetingsGaps(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireMeetingsScheduleRole(w, r); !ok {
		return
	}
	svc, ok := s.meetingsGapsService(w)
	if !ok {
		return
	}
	limit := gapSummaryDefault
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = min(n, gapSummaryMax)
		}
	}
	out, err := svc.Summary(limit)
	if err != nil {
		s.meetingsError(w, r, err)
		return
	}
	jsonResponse(w, out)
}
