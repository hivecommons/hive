package live

import (
	"context"

	"github.com/hivecommons/hive/pkg/meetings/betty"
)

// Streaming spoken answers (betty/stream.go). The session gives the persona
// its queued say and records a reply that was already spoken sentence by
// sentence while the model generated it.

// wireStreamSpeak gives the persona the session's streaming speech path: a
// sentence of a spoken answer is passed to the meeting's queued say as soon
// as it is generated. The ordinary policy gates still apply: voice off or
// voice_on_address off refuses the sentence, and Manager.SayQueued enforces
// live state, consent and the AI disclosure.
func (s *session) wireStreamSpeak() {
	qs, ok := s.r.opts.Meetings.(queuedSayer)
	if !ok {
		return
	}
	s.persona.SetStreamSpeak(func(ctx context.Context, text string) bool {
		if reason, _ := s.voiceOff(); reason != "" {
			return false
		}
		cctx, cancel := context.WithTimeout(ctx, s.r.opts.CallTimeout)
		defer cancel()
		_, err := qs.SayQueued(cctx, s.id, text)
		return err == nil
	})
}

// completeStreamed records a reply whose sentences were already spoken while
// the model generated them. The session does not say it again: it is
// recorded as a spoken reply, its links are posted in chat, and the full text
// follows in chat when the answer went past the spoken caps.
func (s *session) completeStreamed(ctx context.Context, rep betty.Reply, text string) {
	s.cancelAcks()
	s.state.PersonaReplies++
	s.voice.queued(s.now(), rep.Spoken)
	s.finish(ctx, &line{rep: rep, text: text}, outcome{channel: betty.KindVoice, text: text})
	if rep.StreamRest {
		cp := &line{rep: rep, text: text, rate: rateAnswer, quiet: true}
		cp.rep.Kind, cp.rep.Spoken, cp.rep.Trigger = betty.KindChat, "", TriggerChatCopy
		s.sendChat(ctx, cp, text, false)
	}
	s.save()
}
