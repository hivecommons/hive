package dashboard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
)

// Desktop companion meetings (hivecommons/hive#18596). The companion app
// captures a person's own meeting client audio and microphone after a
// consent prompt and streams it here as a live meeting Betty takes part in.
// Every route needs an owner or read-write session; a companion meeting can
// be used only by the person who started it (owners may use any). The
// meetings feature arrives through MeetingsService; companion support is the
// optional CompanionMeetingsService on the same value.

// CompanionStartRequest is POST /api/companion/meetings.
type CompanionStartRequest struct {
	Title          string `json:"title"`
	App            string `json:"app"`
	HostName       string `json:"host_name"`
	ConsentVersion string `json:"consent_version"`
	// ConsentAttested is the person's confirmation that the participants
	// were told and agreed.
	ConsentAttested bool `json:"consent_attested"`
	// SpeechAllowed is the person's opt-in, for this meeting only, to let
	// Betty speak through their microphone after a spoken AI disclosure.
	SpeechAllowed bool `json:"speech_allowed,omitempty"`
}

// CompanionMeetingsService is the companion side of the meetings feature.
type CompanionMeetingsService interface {
	// CompanionInfo is what the companion needs before a capture: the
	// consent notice and its version, the PCM format and the chunk limit.
	CompanionInfo() any
	StartCompanion(ctx context.Context, req CompanionStartRequest, user string) (any, error)
	CompanionAudio(ctx context.Context, id, user string, asOwner bool, channel string, seq int, pcm []byte) (any, error)
	// CompanionSegment relays one transcribed utterance in place of the
	// audio chunk it was cut from (hivecommons/hive#25916): the person
	// chose "Transcribe on this computer and send text, not audio".
	CompanionSegment(ctx context.Context, id, user string, asOwner bool, channel string, seq int, seg CompanionSegmentRequest) (any, error)
	CompanionReplies(ctx context.Context, id, user string, asOwner bool, after int64) (any, error)
	// CompanionSpeech relays the companion's report on one spoken clip the
	// replies poll handed it (hivecommons/hive#28571): a companion say
	// settles only on that report.
	CompanionSpeech(ctx context.Context, id, user string, asOwner bool, clipID int64, status, reason string) (any, error)
	EndCompanion(ctx context.Context, id, user string, asOwner bool) (any, error)
}

// CompanionSegmentRequest is the body of POST
// /api/companion/meetings/{id}/segments: one transcribed utterance the
// companion's local model produced, in place of the audio chunk it was cut
// from. Times are in milliseconds on the channel's audio clock.
type CompanionSegmentRequest struct {
	StartMS     int64  `json:"start_ms"`
	EndMS       int64  `json:"end_ms"`
	SpeechEndMS *int64 `json:"speech_end_ms,omitempty"`
	Text        string `json:"text"`
}

// CompanionTurnService is the optional check behind the companion's
// additive smart-turn signal (hivecommons/hive#22308). CompanionTurn
// resolves companion meeting id for user, answering the same errors as the
// other companion calls (ErrMeetingNotFound for an unknown meeting); it
// must not end a turn or change the meeting. A service without it accepts
// every well-formed hint.
type CompanionTurnService interface {
	CompanionTurn(ctx context.Context, id, user string, asOwner bool, channel string, seq int, probability float64) error
}

// ErrMeetingForbidden is another person's companion meeting.
var ErrMeetingForbidden = errors.New("this companion meeting belongs to someone else")

// ErrMeetingUnavailable means companion meetings cannot run on this hive.
var ErrMeetingUnavailable = errors.New("companion meetings are not available on this hive")

// CompanionGapError is an out-of-order audio chunk.
type CompanionGapError struct{ Expected int }

func (e *CompanionGapError) Error() string {
	return fmt.Sprintf("chunk out of order; expected seq %d", e.Expected)
}

// companionMaxChunkBytes bounds one audio chunk body read here; the
// meetings service applies the exact limit it reports in CompanionInfo.
const companionMaxChunkBytes = 131072

func (s *Server) registerCompanionRoutes() {
	s.mux.HandleFunc("GET /api/companion/info", s.handleCompanionInfo)
	s.mux.HandleFunc("POST /api/companion/meetings", s.handleCompanionStart)
	s.mux.HandleFunc("POST /api/companion/meetings/{id}/audio", s.handleCompanionAudio)
	s.mux.HandleFunc("POST /api/companion/meetings/{id}/segments", s.handleCompanionSegment)
	s.mux.HandleFunc("GET /api/companion/meetings/{id}/replies", s.handleCompanionReplies)
	s.mux.HandleFunc("POST /api/companion/meetings/{id}/speech", s.handleCompanionSpeech)
	s.mux.HandleFunc("POST /api/companion/meetings/{id}/end", s.handleCompanionEnd)
	s.mux.HandleFunc("POST /api/companion/meetings/{id}/turn", s.handleCompanionTurn)
}

// companionService admits owner or read-write and returns the companion
// side of the meetings feature, answering the error itself otherwise.
func (s *Server) companionService(w http.ResponseWriter, r *http.Request) (CompanionMeetingsService, bool) {
	if !requireInboxPlaybackRole(w, r) {
		return nil, false
	}
	svc, ok := s.meetingsService(w)
	if !ok {
		return nil, false
	}
	cs, ok := svc.(CompanionMeetingsService)
	if !ok {
		jsonError(w, ErrMeetingUnavailable.Error(), http.StatusServiceUnavailable)
		return nil, false
	}
	return cs, true
}

// requestIsOwner reports a verified owner.
func requestIsOwner(r *http.Request) bool {
	return isOwnerRole(r.Header.Get("X-Hive-Role")) && r.Header.Get(ownerRoleVerifiedHeader) == "true"
}

func (s *Server) companionError(w http.ResponseWriter, r *http.Request, err error) {
	var gap *CompanionGapError
	switch {
	case errors.As(err, &gap):
		expected := gap.Expected
		jsonStatusResponse(w, http.StatusConflict, inboxRecordingError{Error: err.Error(), ExpectedSeq: &expected})
	case errors.Is(err, ErrMeetingForbidden):
		jsonError(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, ErrMeetingUnavailable):
		jsonError(w, err.Error(), http.StatusServiceUnavailable)
	default:
		s.meetingsError(w, r, err)
	}
}

func (s *Server) handleCompanionInfo(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.companionService(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, cs.CompanionInfo())
}

func (s *Server) handleCompanionStart(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.companionService(w, r)
	if !ok {
		return
	}
	var req CompanionStartRequest
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	req.Title, req.App, req.HostName = sanitizeString(req.Title), sanitizeString(req.App), sanitizeString(req.HostName)
	ctx, cancel := context.WithTimeout(r.Context(), meetingsCallTimeout)
	defer cancel()
	m, err := cs.StartCompanion(ctx, req, requestUser(r))
	if err != nil {
		s.companionError(w, r, err)
		return
	}
	s.auditFromRequest(r, "meeting_companion_start", auditDetail("app", req.App, "consent_version", req.ConsentVersion), "")
	w.Header().Set("Cache-Control", "no-store")
	jsonStatusResponse(w, http.StatusCreated, m)
}

// handleCompanionAudio stores chunk ?channel=call|mic&seq=N: the body is
// raw 16 kHz mono s16le PCM. Chunks are accepted in order per channel; a
// gap answers 409 with expected_seq and a resend is acknowledged again.
func (s *Server) handleCompanionAudio(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.companionService(w, r)
	if !ok {
		return
	}
	defer closeHTTPBody(r.Body)
	channel := r.URL.Query().Get("channel")
	seq, err := strconv.Atoi(r.URL.Query().Get("seq"))
	if err != nil || seq < 0 {
		jsonError(w, "seq must be a non-negative integer", http.StatusBadRequest)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, companionMaxChunkBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			jsonError(w, fmt.Sprintf("a chunk must be at most %d bytes", companionMaxChunkBytes), http.StatusRequestEntityTooLarge)
			return
		}
		jsonError(w, "reading chunk: "+err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), meetingsCallTimeout)
	defer cancel()
	res, err := cs.CompanionAudio(ctx, strings.TrimSpace(r.PathValue("id")), requestUser(r), requestIsOwner(r), channel, seq, data)
	if err != nil {
		s.companionError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, res)
}

// handleCompanionSegment relays text segment ?channel=call|mic&seq=N
// (hivecommons/hive#25916): the body is one transcribed utterance
// {start_ms, end_ms, speech_end_ms?, text} the companion transcribed on the
// person's own computer, in place of the audio chunk it was cut from, for
// people who chose "Transcribe on this computer and send text, not audio".
// The seq counters are per channel and independent of the audio route's; a
// gap answers 409 with expected_seq and a resend is acknowledged again. A
// Quorum with QUORUM_COMPANION_TEXT_SEGMENTS off answers 404, which passes
// through so the companion records that this hive takes no text segments
// and stops sending.
func (s *Server) handleCompanionSegment(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.companionService(w, r)
	if !ok {
		return
	}
	channel := r.URL.Query().Get("channel")
	seq, err := strconv.Atoi(r.URL.Query().Get("seq"))
	if err != nil || seq < 0 {
		jsonError(w, "seq must be a non-negative integer", http.StatusBadRequest)
		return
	}
	var seg CompanionSegmentRequest
	if err := decodeBody(r, &seg); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), meetingsCallTimeout)
	defer cancel()
	res, err := cs.CompanionSegment(ctx, strings.TrimSpace(r.PathValue("id")), requestUser(r), requestIsOwner(r), channel, seq, seg)
	if err != nil {
		s.companionError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, res)
}

// handleCompanionReplies returns Betty's lines after ?after=N and the
// meeting's state.
func (s *Server) handleCompanionReplies(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.companionService(w, r)
	if !ok {
		return
	}
	var after int64
	if raw := r.URL.Query().Get("after"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			jsonError(w, "after must be a non-negative integer", http.StatusBadRequest)
			return
		}
		after = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), meetingsCallTimeout)
	defer cancel()
	res, err := cs.CompanionReplies(ctx, strings.TrimSpace(r.PathValue("id")), requestUser(r), requestIsOwner(r), after)
	if err != nil {
		s.companionError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, res)
}

// handleCompanionSpeech takes the companion's report on a spoken clip
// ?id=N&status=played|failed[&reason=R] (hivecommons/hive#28571): after the
// replies poll handed the window a speech clip, its play mode rendered it
// (or failed), and this report settles the say the clip came from — only a
// played report is success, so hive's spoken-else-chat fallback applies to
// every other outcome. A clip the companion's own barge-in trigger stopped
// is reported failed with reason barge_in so that line settles too. The
// answer relays what the meetings service recorded, Quorum's accepted false
// for an id that is not the clip in progress among it.
func (s *Server) handleCompanionSpeech(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.companionService(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	clipID, err := strconv.ParseInt(q.Get("id"), 10, 64)
	if err != nil || clipID < 0 {
		jsonError(w, "id must be a non-negative integer", http.StatusBadRequest)
		return
	}
	status := q.Get("status")
	if status != "played" && status != "failed" {
		jsonError(w, "status must be played or failed", http.StatusBadRequest)
		return
	}
	reason := q.Get("reason")
	if reason != "" && status != "failed" {
		jsonError(w, "reason is only valid with status failed", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), meetingsCallTimeout)
	defer cancel()
	res, err := cs.CompanionSpeech(ctx, strings.TrimSpace(r.PathValue("id")), requestUser(r), requestIsOwner(r), clipID, status, reason)
	if err != nil {
		s.companionError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, res)
}

func (s *Server) handleCompanionEnd(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.companionService(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	ctx, cancel := context.WithTimeout(r.Context(), meetingsCallTimeout)
	defer cancel()
	m, err := cs.EndCompanion(ctx, id, requestUser(r), requestIsOwner(r))
	if err != nil {
		s.companionError(w, r, err)
		return
	}
	s.auditFromRequest(r, "meeting_companion_end", auditDetail("meeting", id), "")
	jsonResponse(w, m)
}

// handleCompanionTurn accepts the companion's additive smart-turn signal
// ?channel=call|mic&seq=N&probability=P (quorum-companion#100): the
// probability that the speaker on channel finished their turn at chunk seq.
// The hint is only recorded in the log and answered 204; it never ends a
// turn. The per-hint record stays at Debug, which a default hive (info
// level) drops, so the route also counts every answer per channel and
// outcome on /metrics (metrics_meetings_companion.go) and the meetings
// manager logs the first hint of a meeting at Info (#29257). Q2 is decided
// (hivecommons/hive#21411): the model runs in the companion, off by
// default, and whether to act on the hint waits on the consented
// real-speech scorecard of quorum-companion#194.
func (s *Server) handleCompanionTurn(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.companionService(w, r)
	if !ok {
		return
	}
	counters := globalCompanionTurnCounters()
	q := r.URL.Query()
	channel := q.Get("channel")
	if channel != "call" && channel != "mic" {
		counters.record(channel, companionTurnInvalid)
		jsonError(w, "channel must be call or mic", http.StatusBadRequest)
		return
	}
	seq, err := strconv.Atoi(q.Get("seq"))
	if err != nil || seq < 0 {
		counters.record(channel, companionTurnInvalid)
		jsonError(w, "seq must be a non-negative integer", http.StatusBadRequest)
		return
	}
	probability, err := strconv.ParseFloat(q.Get("probability"), 64)
	if err != nil || math.IsNaN(probability) || probability < 0 || probability > 1 {
		counters.record(channel, companionTurnInvalid)
		jsonError(w, "probability must be a number from 0 to 1", http.StatusBadRequest)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if ts, ok := cs.(CompanionTurnService); ok {
		ctx, cancel := context.WithTimeout(r.Context(), meetingsCallTimeout)
		defer cancel()
		if err := ts.CompanionTurn(ctx, id, requestUser(r), requestIsOwner(r), channel, seq, probability); err != nil {
			counters.record(channel, companionTurnRefused)
			s.companionError(w, r, err)
			return
		}
	}
	counters.record(channel, companionTurnAccepted)
	if s.logger != nil {
		s.logger.Debug("[meetings] companion turn hint", "meeting", id, "channel", channel, "seq", seq, "probability", probability)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
