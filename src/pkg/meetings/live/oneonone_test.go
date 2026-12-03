package live

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/meetings"
	"github.com/hivecommons/hive/pkg/meetings/betty"
)

// statusMeetings is a Meetings that can also list participants.
type statusMeetings struct {
	*fakeMeetings
	participants []meetings.Person
}

func (s *statusMeetings) Status(context.Context, string) (meetings.StatusResult, error) {
	return meetings.StatusResult{State: meetings.StateLive, Participants: s.participants}, nil
}

// The session polls the meeting's participant list and feeds it to the
// persona: one human makes a 1:1, announced and answering unnamed lines.
func TestParticipantPollDrivesOneOnOne(t *testing.T) {
	llm := &personaLLM{}
	resolved := config.MeetingsPersonaConfig{}.Resolve()
	s := betty.SettingsFrom(resolved)
	s.AckDelay = 0
	s.AnswerWait, s.MinGap = personaWait, 0
	drops := &dropLog{m: map[string]int{}}
	h := newHarness(t, Policy{ChatPostsPerMinute: 20}, func(o *Options) {
		o.Persona = func(meetings.Meeting) *betty.Engine {
			return betty.New(s, betty.Deps{LLM: llm, Retrievers: []betty.Retriever{hitRetriever{}}, OnDrop: drops.add})
		}
		o.IsLeave = meetings.NewLeaveMatcher(resolved.LeavePhrases).Match
		o.ResearchCheckEvery = 50 * time.Millisecond
	})
	h.drops = drops
	sm := &statusMeetings{fakeMeetings: h.mt, participants: []meetings.Person{{Name: "Ana"}}}
	h.r.opts.Meetings = sm
	h.live()
	h.eventually("1:1 note", h.posted("just us now"))
	h.line(meetings.EventChat, "Ana", "when does the release ship?", false)
	h.eventually("unnamed line answered", h.posted("The release ships Friday."))
}
