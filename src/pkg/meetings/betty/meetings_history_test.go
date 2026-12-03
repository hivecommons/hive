package betty

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/meetings"
)

func TestIsMeetingHistoryQuestion(t *testing.T) {
	for text, want := range map[string]bool{
		"Betty, what happened in the last meeting?":       true,
		"what did we decide about the rollout":            true,
		"what was decided in the previous meeting":        true,
		"do you remember the meeting notes":               true,
		"which meetings have we had this month":           true,
		"give me a recap of the last meeting":             true,
		"what did I miss yesterday":                       true,
		"Betty, how many open issues are there?":          false,
		"let's schedule a meeting for tomorrow":           false,
		"can you take notes on this action item":          false,
		"Betty, what is the capital of France?":           false,
		"what happened in the meeting you did not attend": true,
		"any decisions from the quorum call":              true,
		"what did we discuss about the staging cluster":   true,
	} {
		if got := IsMeetingHistoryQuestion(text); got != want {
			t.Errorf("IsMeetingHistoryQuestion(%q) = %v, want %v", text, got, want)
		}
	}
}

// meetingHistoryFixture is one store's worth of meetings: a live meeting
// (never a past one), an ended meeting from two days ago and an older one.
func meetingHistoryFixture() ([]meetings.Meeting, func() time.Time) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	return []meetings.Meeting{
		{ID: "mtg-live", Title: "Current call", State: meetings.StateLive, CreatedAt: now.Add(-30 * time.Minute)},
		{ID: "mtg-old", Title: "Infra sync", Platform: meetings.PlatformGoogleMeet, State: meetings.StatePurged, CreatedAt: now.AddDate(0, 0, -12)},
		{ID: "mtg-last", Title: "Quorum RFC", Platform: meetings.PlatformZoom, State: meetings.StateEnded, CreatedAt: now.AddDate(0, 0, -2)},
	}, func() time.Time { return now }
}

func TestMeetingsRetriever(t *testing.T) {
	list, now := meetingHistoryFixture()
	notes := `Notes Betty took in Quorum RFC.

## Summary

- We walked the quorum contract v1.

## Decisions

- The relay ships behind a flag.
- Notes stay in the hive.

## Actions

- Andy opens the PR.
`
	r := MeetingsRetriever{
		List: func() []meetings.Meeting { return list },
		Notes: func(id string) (string, bool) {
			if id == "mtg-last" {
				return notes, true
			}
			return "", false
		},
		Now: now,
	}
	if r.Name() != "meetings" {
		t.Fatal(r.Name())
	}
	hits := r.Retrieve(context.Background(), "Betty, the last meeting's notes please", nil, retrieveLimit)
	if len(hits) != 1 || hits[0].Source != MeetingsHistorySource {
		t.Fatalf("hits %+v", hits)
	}
	text := hits[0].Text
	for _, want := range []string{"newest first", "Quorum RFC, November 30, 2026", "Infra sync, November 20, 2026", "Current call"} {
		if want == "Current call" {
			if strings.Contains(text, want) {
				t.Fatal("a live meeting is not a past meeting")
			}
			continue
		}
		if !strings.Contains(text, want) {
			t.Errorf("answer misses %q: %s", want, text)
		}
	}
	if !strings.Contains(text, "Notes from Quorum RFC") || !strings.Contains(text, "quorum contract") {
		t.Errorf("answer carries the last meeting's notes: %s", text)
	}
	if hits := r.Retrieve(context.Background(), "how does the cert rotation work?", nil, retrieveLimit); hits != nil {
		t.Fatalf("an unrelated question gets nothing: %+v", hits)
	}
}

func TestMeetingsRetrieverDecisionsSection(t *testing.T) {
	list, now := meetingHistoryFixture()
	notes := `Notes Betty took in Quorum RFC.

## Summary

- We walked the quorum contract v1.

## Decisions

- The relay ships behind a flag.
`
	r := MeetingsRetriever{
		List:  func() []meetings.Meeting { return list },
		Notes: func(id string) (string, bool) { return notes, id == "mtg-last" },
		Now:   now,
	}
	hits := r.Retrieve(context.Background(), "Betty, what did we decide in the last meeting?", nil, retrieveLimit)
	if len(hits) != 1 {
		t.Fatalf("hits %+v", hits)
	}
	if !strings.Contains(hits[0].Text, "The relay ships behind a flag.") {
		t.Errorf("a decisions question gets the Decisions section: %s", hits[0].Text)
	}
	if strings.Contains(hits[0].Text, "quorum contract v1") {
		t.Errorf("the Summary section stays out of a decisions answer: %s", hits[0].Text)
	}
}

func TestMeetingsRetrieverTermsPickMeeting(t *testing.T) {
	list, now := meetingHistoryFixture()
	r := MeetingsRetriever{
		List: func() []meetings.Meeting { return list },
		Notes: func(id string) (string, bool) {
			switch id {
			case "mtg-last":
				return "## Summary\n\n- Quorum contract walk.", true
			case "mtg-old":
				return "## Summary\n\n- The infra budget was cut.", true
			}
			return "", false
		},
		Now: now,
	}
	hits := r.Retrieve(context.Background(), "what happened in the last meeting about the budget?", []string{"budget"}, retrieveLimit)
	if len(hits) != 1 {
		t.Fatalf("hits %+v", hits)
	}
	if !strings.Contains(hits[0].Text, "infra budget") {
		t.Errorf("the question's terms pick the meeting they are about: %s", hits[0].Text)
	}
}

func TestMeetingsRetrieverNoNotesRecall(t *testing.T) {
	list, now := meetingHistoryFixture()
	r := MeetingsRetriever{List: func() []meetings.Meeting { return list }, Now: now}
	hits := r.Retrieve(context.Background(), "what happened in the last meeting?", nil, retrieveLimit)
	if len(hits) != 1 {
		t.Fatalf("hits %+v", hits)
	}
	if !strings.Contains(hits[0].Text, "not recalled into answers") {
		t.Errorf("without the notes reader she says the notes are not recalled: %s", hits[0].Text)
	}
	empty := MeetingsRetriever{List: func() []meetings.Meeting { return nil }, Now: now}
	hits = empty.Retrieve(context.Background(), "what happened in the last meeting?", nil, retrieveLimit)
	if len(hits) != 1 || !strings.Contains(hits[0].Text, "no ended meeting") {
		t.Fatalf("an empty store says so: %+v", hits)
	}
	if (MeetingsRetriever{}).Retrieve(context.Background(), "what happened in the last meeting?", nil, retrieveLimit) != nil {
		t.Fatal("no list function, nothing")
	}
}

func TestMeetingNotesSection(t *testing.T) {
	body := "Header line.\n\n## Decisions\n\n- First.\n- Second.\n\n## Actions\n\n- Third.\n"
	if got := meetingNotesSection(body, "decisions"); got != "- First.\n- Second." {
		t.Fatalf("Decisions section = %q", got)
	}
	if got := meetingNotesSection(body, "Actions"); got != "- Third." {
		t.Fatalf("Actions section = %q", got)
	}
	if got := meetingNotesSection(body, "Questions"); got != "" {
		t.Fatalf("a missing section is empty, got %q", got)
	}
}
