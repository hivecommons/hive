package live

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/meetings"
	"github.com/hivecommons/hive/pkg/meetings/betty"
)

// A transient say failure marks speech degraded and puts the answer in chat
// with a short "in chat" note; the next good say clears it.
func TestSpeechDegradedFallsBackToChatAndShowsInHealth(t *testing.T) {
	h, s, _ := voiceSession(t, Policy{ChatPostsPerMinute: 6, VoiceOnAddress: true})
	h.mt.fail(nil, errors.New("tts down"))
	s.send(context.Background(), &line{rep: voiceReply("It ships Friday."), text: "It ships Friday.", voice: true, rate: rateAnswer})
	posts, says := h.mt.got()
	if len(says) != 0 || len(posts) != 1 || !strings.Contains(posts[0], "It ships Friday.") {
		t.Fatalf("posts %q says %q", posts, says)
	}
	if !strings.Contains(posts[0], "chat") {
		t.Fatalf("the chat fallback must say it went to chat: %q", posts[0])
	}
	s.refreshHealth(context.Background())
	if hh := s.state.Health; hh == nil || hh.TTS != HealthDegraded || !strings.Contains(hh.Note, "Speech") {
		t.Fatalf("health %+v", hh)
	}
	// Speech works again: health clears.
	h.mt.fail(nil, nil)
	s.send(context.Background(), &line{rep: voiceReply("It ships Friday."), text: "It ships Friday.", voice: true, rate: rateAnswer})
	s.refreshHealth(context.Background())
	if hh := s.state.Health; hh == nil || hh.TTS != HealthOK || hh.Note != "" {
		t.Fatalf("health after recovery %+v", hh)
	}
}

// A transcription stall after a segment was heard is noticed once per
// meeting, in chat, and cleared when a segment comes back.
func TestTranscriptionSilenceNoticesOnce(t *testing.T) {
	clk := &stepClock{now: time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)}
	h := newHarness(t, Policy{ChatPostsPerMinute: 20}, func(o *Options) {
		o.Now = clk.Now
		o.TranscribeSilence = time.Minute
		o.ResearchCheckEvery = 20 * time.Millisecond
		o.Persona = func(meetings.Meeting) *betty.Engine {
			return betty.New(betty.SettingsFrom(config.MeetingsPersonaConfig{}.Resolve()), betty.Deps{})
		}
	})
	h.live()
	// At least one final segment: transcription worked.
	h.line(meetings.EventSegment, "Ana", "hello everyone", true)
	h.eventually("transcription healthy", func() bool {
		hh := h.state().Health
		return hh != nil && hh.STT == HealthOK
	})
	// Then silence past the threshold.
	clk.add(2 * time.Minute)
	h.eventually("transcription degraded", func() bool {
		hh := h.state().Health
		return hh != nil && hh.STT == HealthDegraded
	})
	h.eventually("transcription notice posted", h.posted("transcript"))
	// Transcription returns: no longer degraded.
	h.line(meetings.EventSegment, "Ana", "we are back", true)
	h.eventually("transcription healthy again", func() bool {
		hh := h.state().Health
		return hh != nil && hh.STT == HealthOK
	})
	// A later stall again degrades health, but the notice is once per
	// meeting.
	clk.add(2 * time.Minute)
	h.eventually("transcription degraded again", func() bool {
		hh := h.state().Health
		return hh != nil && hh.STT == HealthDegraded
	})
	posts, _ := h.mt.got()
	if n := strings.Count(strings.Join(posts, "\n"), "transcript"); n != 1 {
		t.Fatalf("the transcript notice must go out once per meeting, got %d in %q", n, posts)
	}
}

func TestHealthNoteOrderAndEmpty(t *testing.T) {
	cases := []struct {
		h    Health
		want string
	}{
		{Health{}, ""},
		{Health{Model: HealthOK, TTS: HealthOK, STT: HealthOK, Quorum: HealthOK}, ""},
		{Health{Model: HealthDegraded}, "model"},
		{Health{Quorum: HealthDegraded}, "meeting service"},
		{Health{STT: HealthDegraded}, "Transcription"},
		{Health{TTS: HealthDegraded}, "Speech"},
	}
	for _, c := range cases {
		got := healthNote(c.h)
		if c.want == "" && got != "" {
			t.Errorf("%+v note %q, want empty", c.h, got)
		}
		if c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%+v note %q, want %q", c.h, got, c.want)
		}
	}
}
