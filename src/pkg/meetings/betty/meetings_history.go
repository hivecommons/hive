package betty

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/meetings"
)

// Meeting history ("Betty, what happened in the last meeting?", "what did
// we decide about the rollout?"). The hive's own meeting store answers: the
// records it keeps of every meeting (when it ran, its platform, its state)
// and, when the operator allows it, the notes the attendee took. Everything
// is read in-process; nothing is fetched and nothing is written, and a
// meeting still running is never "the last meeting".

// MeetingsHistorySource is the Snippet.Source of the meeting history.
const MeetingsHistorySource = "meeting history"

// Meeting history bounds.
const (
	// maxMeetingsListed bounds the meetings named in one answer.
	maxMeetingsListed = 5
	// maxMeetingHistoryRunes bounds the whole history snippet.
	maxMeetingHistoryRunes = 1600
	// maxMeetingNotesRunes bounds one meeting's notes inside the snippet.
	maxMeetingNotesRunes = 900
	// meetingNotesDepth is how many recent meetings' notes are read to find
	// the one a question is about.
	meetingNotesDepth = 3
)

// meetingHistoryStrongWords alone mark a question as being about past
// meetings. meetingHistoryDecideWords ask what a meeting concluded; they
// need no meeting word because "what did we decide" said to the attendee is
// about the meetings the hive was in.
var (
	meetingHistoryStrongWords = []string{
		"last meeting", "previous meeting", "past meeting", "earlier meeting", "yesterday s meeting",
		"meeting notes", "meeting history", "recent meetings", "what meetings", "which meetings",
		"meetings have we had", "meetings did we have", "meetings did you attend", "the meeting about",
	}
	meetingHistoryDecideWords = []string{
		"what did we decide", "what did you decide", "what was decided", "did we decide", "we decide",
		"decisions from", "decisions in", "decision from", "any decisions", "what decisions",
		"what happened in the meeting", "what happened in the last", "what did i miss",
		"what did we discuss", "what was discussed", "recap of the meeting", "recap of the last",
		"summary of the meeting", "summary of the last",
	}
)

// IsMeetingHistoryQuestion reports whether text asks about the hive's past
// meetings: their notes, their decisions or what happened in them.
func IsMeetingHistoryQuestion(text string) bool {
	plain := plainText(NormalizeDomain(text))
	return hasPhrase(plain, meetingHistoryStrongWords) || hasPhrase(plain, meetingHistoryDecideWords)
}

// meetingHistoryDecision reports whether the question asks what a meeting
// concluded, so the notes' Decisions section is preferred.
func meetingHistoryDecision(text string) bool {
	return hasPhrase(plainText(text), meetingHistoryDecideWords)
}

// MeetingsRetriever answers questions about the hive's past meetings from
// the meeting store. List is required; Notes is optional and nil unless the
// operator turned meetings.persona.meeting_history_notes on: by default one
// meeting's notes are never quoted to another meeting's participants
// (hivecommons/hive#18799), so without it she answers from the records
// alone and says the notes are not recalled.
type MeetingsRetriever struct {
	// List returns the stored meetings, any order, any state.
	List func() []meetings.Meeting
	// Notes returns one meeting's stored notes by meeting id; nil means the
	// hive does not recall meeting notes into answers.
	Notes func(meetingID string) (string, bool)
	// Now is the clock for ages; nil means time.Now.
	Now func() time.Time
}

// Name implements Retriever.
func (MeetingsRetriever) Name() string { return "meetings" }

// meetingHistoryGuide keeps the spoken answer short, like the one-item
// lookup's (hivestatus.go).
const meetingHistoryGuide = " Answer in at most three short sentences: which meeting and when, and what was decided or noted in it."

// Retrieve implements Retriever.
func (m MeetingsRetriever) Retrieve(ctx context.Context, query string, terms []string, _ int) []Snippet {
	if m.List == nil || ctx.Err() != nil || !IsMeetingHistoryQuestion(query) {
		return nil
	}
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	past := m.pastMeetings()
	if len(past) == 0 {
		return []Snippet{{Source: MeetingsHistorySource, Title: "No past meetings",
			Text: "The hive's meeting store holds no ended meeting yet, so there is no past meeting to speak of. Nothing here needs research."}}
	}
	var b strings.Builder
	b.WriteString("Past meetings the hive attended, newest first:")
	for i, mt := range past {
		if i == maxMeetingsListed {
			b.WriteString("; and " + strconv.Itoa(len(past)-i) + " more")
			break
		}
		if i > 0 {
			b.WriteString(";")
		}
		b.WriteString(" " + meetingHistoryLabel(mt) + " (" + meetingHistoryState(mt, now) + ")")
	}
	b.WriteString(".")
	if text, label, ok := m.notesFor(past, query, terms); ok {
		b.WriteString(" Notes from " + label + ": " + clip(text, maxMeetingNotesRunes))
	} else if m.Notes != nil {
		b.WriteString(" These meetings' notes are stored but hold nothing usable for this question.")
	} else {
		b.WriteString(" Each meeting's notes are stored in the hive, but they are not recalled into answers on this hive; the records carry only when each meeting ran, on which platform, and how it ended.")
	}
	return []Snippet{{Source: MeetingsHistorySource, Title: "Past meetings", Text: clip(b.String(), maxMeetingHistoryRunes) + meetingHistoryGuide}}
}

// pastMeetings is the stored meetings that have ended, newest first: a
// meeting still running (including the one asking) is not a past meeting.
func (m MeetingsRetriever) pastMeetings() []meetings.Meeting {
	var past []meetings.Meeting
	for _, mt := range m.List() {
		if mt.State.Terminal() {
			past = append(past, mt)
		}
	}
	sort.SliceStable(past, func(i, j int) bool { return past[i].CreatedAt.After(past[j].CreatedAt) })
	return past
}

// notesFor is the notes that answer the question: of the most recent
// meetings, the one whose notes mention most of the question's terms, or
// the newest when the terms match none. A question about decisions gets the
// notes' Decisions section when there is one.
func (m MeetingsRetriever) notesFor(past []meetings.Meeting, query string, terms []string) (text, label string, ok bool) {
	if m.Notes == nil {
		return "", "", false
	}
	n := len(past)
	if n > meetingNotesDepth {
		n = meetingNotesDepth
	}
	best, bestScore := -1, -1
	for i := 0; i < n; i++ {
		body, have := m.Notes(past[i].ID)
		if !have {
			continue
		}
		score := 0
		for _, t := range terms {
			if t != "" && strings.Contains(strings.ToLower(body), strings.ToLower(t)) {
				score++
			}
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return "", "", false
	}
	body, _ := m.Notes(past[best].ID)
	if meetingHistoryDecision(query) || termsNameDecisions(terms) {
		if section := meetingNotesSection(body, "Decisions"); section != "" {
			body = section
		}
	}
	if strings.TrimSpace(body) == "" {
		return "", "", false
	}
	return body, meetingHistoryLabel(past[best]), true
}

// termsNameDecisions reports whether one of the question's terms is a
// decision word, so the Decisions section is preferred even when the
// question's phrasing alone does not say it.
func termsNameDecisions(terms []string) bool {
	for _, t := range terms {
		if strings.Contains(strings.ToLower(t), "decis") {
			return true
		}
	}
	return false
}

// meetingNotesSection is one "## <name>" section of rendered meeting notes
// (live.RenderNotesBy), without the heading. Empty when there is none.
func meetingNotesSection(body, name string) string {
	var lines []string
	in := false
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		heading := strings.TrimSpace(line)
		if strings.HasPrefix(heading, "## ") {
			if in {
				break
			}
			in = strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(heading, "##")), name)
			continue
		}
		if in {
			lines = append(lines, line)
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// meetingHistoryLabel is how one meeting is named in an answer: its title
// (or platform) and the day it ran, as spoken ("December 2, 2026").
func meetingHistoryLabel(mt meetings.Meeting) string {
	name := strings.TrimSpace(mt.Title)
	if name == "" {
		name = strings.TrimSpace(strings.ReplaceAll(mt.Platform, "_", " "))
	}
	if name == "" {
		name = "a meeting"
	}
	if mt.CreatedAt.IsZero() {
		return name
	}
	return name + ", " + mt.CreatedAt.Format("January 2, 2006")
}

// meetingHistoryState words how a meeting ended, with its age.
func meetingHistoryState(mt meetings.Meeting, now func() time.Time) string {
	state := "ended"
	switch mt.State {
	case meetings.StateHandedOff:
		state = "ended, its transcript handed to the inbox"
	case meetings.StatePurged:
		state = "ended, its transcript since removed"
	case meetings.StateFailed:
		state = "failed to start or join"
	case meetings.StateBlocked:
		state = "was blocked and never ran"
	}
	if !mt.CreatedAt.IsZero() && now().After(mt.CreatedAt) {
		state += " " + meetingHistoryAge(now().Sub(mt.CreatedAt)) + " ago"
	}
	return state
}

// meetingHistoryAge words a duration for speech: "under a minute", "4
// minutes", "2 hours", "3 days" (the dashboard's hiveStatusAge, local so
// this package needs no dashboard dependency).
func meetingHistoryAge(d time.Duration) string {
	plural := func(n int, unit string) string {
		if n == 1 {
			return fmt.Sprintf("%d %s", n, unit)
		}
		return fmt.Sprintf("%d %ss", n, unit)
	}
	const day = 24 * time.Hour
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return plural(int(d.Minutes()), "minute")
	case d < day:
		return plural(int(d.Hours()), "hour")
	}
	return plural(int(d/day), "day")
}
