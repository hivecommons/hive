package live

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/meetings"
	"github.com/hivecommons/hive/pkg/meetings/betty"
)

// A reply the engine already spoke sentence by sentence is recorded as a
// spoken reply, never said again, and its links still go to chat.
func TestStreamedReplyIsRecordedNotSaidAgain(t *testing.T) {
	h, s, _ := voiceSession(t, Policy{ChatPostsPerMinute: 6, VoiceOnAddress: true})
	rep := betty.Reply{
		Kind: betty.KindVoice, Trigger: betty.TriggerAddressed,
		Text:        "It ships Friday. The build is green.",
		Spoken:      "It ships Friday.",
		VoiceWanted: true, Streamed: true,
		Links: []betty.Link{{Label: "Release notes", URL: "https://example.test/notes"}},
	}
	s.onPersonaReply(context.Background(), rep)
	posts, says := h.mt.got()
	if len(says) != 0 {
		t.Fatalf("said again: %q", says)
	}
	// One post, the links line; a Streamed reply without StreamRest is not
	// copied to chat.
	if len(posts) != 1 || posts[0] != "Links for my answer:\nRelease notes: https://example.test/notes" {
		t.Fatalf("posts %q", posts)
	}
	tr, err := h.store.Transcript(h.m.ID)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, ev := range tr {
		if !ev.IsReply() || ev.Reply == nil || ev.Reply.Trigger != betty.TriggerAddressed {
			continue
		}
		found = true
		if ev.Text != rep.Text {
			t.Fatalf("record %q", ev.Text)
		}
		if !ev.Reply.Delivered || ev.Reply.Kind != meetings.ReplyKindVoice {
			t.Fatalf("recorded as %+v", ev.Reply)
		}
	}
	if !found {
		t.Fatalf("the answer was not recorded: %+v", tr)
	}
}

// An answer that went past the spoken caps says so and posts its full text in
// chat once.
func TestStreamedReplyRestGoesToChat(t *testing.T) {
	h, s, _ := voiceSession(t, Policy{ChatPostsPerMinute: 6, VoiceOnAddress: true})
	rep := betty.Reply{
		Kind: betty.KindVoice, Trigger: betty.TriggerAddressed,
		Text:        "It ships Friday. The build is green. Details follow.",
		Spoken:      "It ships Friday. The details are in chat.",
		VoiceWanted: true, Streamed: true, StreamRest: true,
	}
	s.onPersonaReply(context.Background(), rep)
	posts, says := h.mt.got()
	if len(says) != 0 {
		t.Fatalf("said again: %q", says)
	}
	if len(posts) != 1 || posts[0] != rep.Text {
		t.Fatalf("posts %q, want the full answer in chat", posts)
	}
}
