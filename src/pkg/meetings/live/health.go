package live

import (
	"context"
	"time"

	"github.com/hivecommons/hive/pkg/meetings/betty"
)

// Per-meeting health (live meeting test: TTS, transcription and the model
// each failed with no signal to the room or the operator). The session
// derives one Health record per tick from what it observed — the persona's
// last model failure, whether the say call is failing, whether transcription
// stopped, and whether Quorum lost the meeting and recovered it — and the
// panel shows a one-line note when anything is degraded.

// DefaultTranscribeSilence is how long after the last final segment
// transcription is presumed down. It only fires when a segment was heard
// before: a meeting that never transcribed is not a regression this loop
// can tell from a silent room.
const DefaultTranscribeSilence = 4 * time.Minute

// healthNote builds the panel note from the components.
func healthNote(h Health) string {
	switch {
	case h.Model == HealthDegraded:
		return "Betty's model is unreachable right now; her answers may be limited."
	case h.Quorum == HealthDegraded:
		return "The meeting service connection was lost; reconnecting."
	case h.STT == HealthDegraded:
		return "Transcription looks down; type in chat if you need her."
	case h.TTS == HealthDegraded:
		return "Speech is unavailable; her answers are going to chat."
	}
	return ""
}

// refreshHealth updates the meeting's health record and emits an event when
// the note changed. It runs on the session goroutine.
func (s *session) refreshHealth(ctx context.Context) {
	h := s.computeHealth()
	note := healthNote(h)
	h.Note = note
	prev := ""
	if s.state.Health != nil {
		prev = s.state.Health.Note
	}
	s.state.Health = &h
	if note != prev {
		s.emit(Event{Kind: EventHealth, Reason: note})
		s.save()
	}
	s.maybeTranscribeNotice(ctx, h)
}

// computeHealth reads the meeting's current components.
func (s *session) computeHealth() Health {
	h := Health{}
	if s.persona != nil {
		ph := s.persona.Health()
		h.Model = ph.Model
	}
	if s.voiceOK {
		h.TTS = HealthOK
		if s.ttsFailing {
			h.TTS = HealthDegraded
		}
	}
	if s.sttNoticed {
		h.STT = HealthDegraded
	} else if s.sawSegment {
		h.STT = HealthOK
	}
	if m, err := s.r.opts.Meetings.Get(s.id); err == nil {
		switch {
		case m.Resumable || m.StreamLost > m.StreamResumed:
			h.Quorum = HealthDegraded
		case m.StreamResumed > 0:
			h.Quorum = HealthOK
		}
	}
	return h
}

// maybeTranscribeNotice posts the one-line transcription-outage notice once
// per meeting, and clears it when a segment arrives again.
func (s *session) maybeTranscribeNotice(ctx context.Context, h Health) {
	if h.STT != HealthDegraded || s.sttNoticeSent || s.persona == nil {
		return
	}
	s.sttNoticeSent = true
	s.sayLine(ctx, TriggerTranscribeNotice, false, betty.TranscribeNoticeLine(s.persona.Language()))
}

// noteSegment records that a final segment was heard, so a later silence is
// an outage rather than a quiet room.
func (s *session) noteSegment() {
	s.sawSegment, s.lastSegmentAt = true, s.now()
	if s.sttNoticed {
		s.sttNoticed = false
		s.log().Info("[meetings] transcription is back")
	}
}

// checkTranscribeSilence marks transcription down once no final segment has
// been heard for TranscribeSilence after at least one was. It runs on the
// session's tick.
func (s *session) checkTranscribeSilence() {
	if !s.sawSegment || s.lastSegmentAt.IsZero() {
		return
	}
	silence := s.r.opts.TranscribeSilence
	if silence <= 0 {
		silence = DefaultTranscribeSilence
	}
	if s.now().Sub(s.lastSegmentAt) < silence {
		return
	}
	if !s.sttNoticed {
		s.sttNoticed = true
		s.log().Warn("[meetings] no final transcript segment for a while; transcription looks down",
			"last_segment", s.lastSegmentAt.UTC().Format(time.RFC3339))
	}
}

// markTTS records whether the last spoken delivery worked, for the panel.
// It runs on the session goroutine (outbound.go's after callback).
func (s *session) markTTS(ok bool) {
	s.voiceOK = true
	s.ttsFailing = !ok
}

// TriggerTranscribeNotice marks hive's own one-line transcription notice.
const TriggerTranscribeNotice = "transcribe_notice"
