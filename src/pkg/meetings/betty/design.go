package betty

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Design collaboration (hivecommons/hive live 1:1 design battery, 2026-12-04):
// asked to help design a feature, the persona answered each turn from
// retrieval and said "I'm not sure - nothing in the hive's items covers
// this" to design questions no source can answer, and could not summarize
// the design the meeting had just agreed. A design request is a
// conversation, not a lookup: for those turns she receives the recent
// discussion as context, reasons with it, and keeps a short running design
// notes block (decisions, options, open questions) that she updates per
// turn and recalls when asked.

// Design conversation bounds.
const (
	// DefaultDesignContextTurns is how many recent substantive turns a
	// design request sees (meetings.persona.design_context_turns).
	DefaultDesignContextTurns = 12
	// maxDesignLines bounds the design discussion kept for context (it
	// outlives the short recent-transcript window, so a long design
	// conversation still carries its earlier turns).
	maxDesignLines = 80
	// maxDesignNotes bounds the running design notes. One turn can add
	// several (one per decision), so an 11-turn design conversation keeps
	// every decision it reached (hivecommons/hive#21470).
	maxDesignNotes = 24
	// maxDesignNoteRunes bounds one design note.
	maxDesignNoteRunes = 240
	// maxDesignSummaryRunes bounds the recalled design summary. It is cut
	// only between whole notes, never mid-sentence, and stays under the
	// meeting chat's post limit.
	maxDesignSummaryRunes = 1500
	// designThreadWindow is the design thread's idle timeout: how long after
	// a design turn a follow-up still belongs to the design conversation.
	designThreadWindow = 30 * time.Minute
	// minDesignLineWords drops acknowledgements ("yeah", "ok") from the
	// design context.
	minDesignLineWords = 3
)

// designState is the meeting's design conversation: its recent lines and
// its running notes. It is loop-owned engine state.
type designState struct {
	lines    []recentLine
	notes    []string
	activeAt time.Time
	// offTopic is set when an addressed turn that was not part of the
	// design came after the last design turn (the weather, the hive's own
	// state): the thread no longer continues implicitly until a turn names
	// the design again (hivecommons/hive#21474).
	offTopic bool
}

// observe keeps a transcript line for design context.
func (d *designState) observe(l recentLine) {
	if strings.TrimSpace(l.Text) == "" {
		return
	}
	d.lines = append(d.lines, recentLine{Who: l.Who, Text: strings.Join(strings.Fields(l.Text), " ")})
	if len(d.lines) > maxDesignLines {
		d.lines = d.lines[len(d.lines)-maxDesignLines:]
	}
}

// active reports whether a design turn happened within the thread window.
func (d *designState) active(now time.Time) bool {
	return !d.activeAt.IsZero() && now.Sub(d.activeAt) <= designThreadWindow
}

// context is the last n substantive turns of the design discussion before
// the current request, which the engine has already observed and which the
// prompt names as the question.
func (d *designState) context(n int) []recentLine {
	var out []recentLine
	end := len(d.lines) - 1
	for i := end - 1; i >= 0 && len(out) < n; i-- {
		if len(words(d.lines[i].Text)) < minDesignLineWords {
			continue
		}
		out = append(out, d.lines[i])
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// designNoteSplit separates the items of one turn's design notes: the
// model writes one line per decision, sometimes joined by semicolons or as
// a bulleted list.
var designNoteSplit = regexp.MustCompile(`\n|;\s+|\s+-\s+`)

// addNote appends a turn's design notes, one note per item, skipping an
// item already noted and keeping the notes bounded. Each item is kept as
// whole sentences: joined into one note and cut at a fixed length, a turn
// with several decisions lost all but the first and ended mid-sentence
// (hivecommons/hive#21470).
func (d *designState) addNote(note string) {
	for _, item := range designNoteSplit.Split(note, -1) {
		item = strings.TrimLeft(strings.Join(strings.Fields(item), " "), "-*• ")
		if item == "" {
			continue
		}
		item = clipNote(item)
		if d.noted(item) {
			continue
		}
		d.notes = append(d.notes, item)
	}
	if len(d.notes) > maxDesignNotes {
		d.notes = d.notes[len(d.notes)-maxDesignNotes:]
	}
}

// noted reports whether item is already a design note.
func (d *designState) noted(item string) bool {
	for _, n := range d.notes {
		if strings.EqualFold(n, item) {
			return true
		}
	}
	return false
}

// clipNote bounds one design note as complete sentences ending in
// punctuation: over the limit it keeps the sentences that fit, and only a
// first sentence longer than the limit is cut at a word boundary.
func clipNote(item string) string {
	if r := []rune(item); len(r) > maxDesignNoteRunes {
		head := string(r[:maxDesignNoteRunes])
		if i := strings.LastIndexAny(head, ".!?"); i > 0 {
			item = head[:i+1]
		} else {
			item = clipWords(item, maxDesignNoteRunes)
		}
	}
	if !strings.ContainsAny(item[len(item)-1:], ".!?") {
		item += "."
	}
	return item
}

// hasNotes reports whether anything has been agreed or recorded yet.
func (d *designState) hasNotes() bool { return len(d.notes) > 0 }

// designTerms open or carry a design conversation: the request verbs and
// nouns a feature design names.
var designTerms = map[string]bool{
	"design": true, "designing": true, "designs": true,
	"plan": true, "planning": true, "planned": true,
	"feature": true, "features": true,
	"architecture": true, "architecting": true,
	"tradeoff": true, "tradeoffs": true,
	"mvp": true, "prototype": true, "prototyping": true, "roadmap": true,
}

// designFollowUps are the follow-up shapes that continue a design
// conversation even when they name no design word.
var designFollowUps = []string{
	"what questions do you have",
	"what are the risks", "risk or failure", "failure modes",
	"what should we build first", "smallest useful version", "smallest version",
	"summarize the design", "summarise the design", "recap the design",
	"what did we agree", "what have we agreed", "what did we decide",
	"where did we land",
	"how would we test", "how should we test",
	"who should approve", "help me think",
}

// designIntent reports whether text is a design-collaboration request or
// follow-up: it names a design verb or noun, or asks one of the design
// follow-up questions.
func designIntent(text string) bool {
	low := strings.ToLower(text)
	for _, p := range designFollowUps {
		if strings.Contains(low, p) {
			return true
		}
	}
	for _, w := range words(text) {
		if designTerms[strings.Trim(w, "'")] {
			return true
		}
	}
	return false
}

// designTurn reports whether an addressed request is a turn of the design
// conversation: it names something to design, or it continues a design
// thread that is still live (a question or an answer to hers). A direct
// lookup (the hive's own state, the weather) is never a design turn, even
// mid-thread.
func (e *Engine) designTurn(p *pending, now time.Time) bool {
	if !p.addressed || p.trig.Intro {
		return false
	}
	if IsHiveStatusQuestion(p.trig.Rest) {
		return false
	}
	if _, weather := weatherPlace(cleanQuery(p.trig.Rest).Query); weather {
		// Any weather question, with a place or without, or a follow-up
		// rewritten to one ("what about the weekend?").
		return false
	}
	if designIntent(p.line.Text) {
		return true
	}
	if !e.design.active(now) || e.design.offTopic {
		// The thread idled out, or the conversation moved on to something
		// else: a follow-up continues that, not the design.
		return false
	}
	// Mid-thread: a question, or a short statement answering the question
	// she just asked, continues the design.
	return e.isQuestion(p) || (!e.askedBackAt.IsZero() && now.Sub(e.askedBackAt) <= clarifyWindow)
}

// designRecall reports whether a request asks for the agreed design back.
func designRecall(text string) bool {
	low := strings.ToLower(text)
	for _, p := range []string{
		"summarize the design", "summarise the design", "recap the design", "design summary",
		"what did we agree", "what have we agreed", "where did we land",
		"what's the design", "what is the design",
	} {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

// designPromptNote is the persona instruction block added to a design
// turn's prompt, with the running design notes.
func (e *Engine) designPromptNote() string {
	var b strings.Builder
	b.WriteString("This turn is part of a design conversation: reason with the discussion above instead of looking it up. Act as a design collaborator: propose two or three concrete options with their trade-offs, end with your recommendation, state the assumptions you are making, and ask at most one targeted question where the answer would change the design. Never answer a design question with \"I'm not sure\" or by saying no hive item covers it when reasoning from the discussion is possible: reason, state the assumption, and say what would settle it. ")
	b.WriteString("Do not mention Spektacular, start a Spek session, or create a draft unless the person explicitly asks for one. ")
	b.WriteString("Keep the design notes below current: update them with the decisions, options and open questions this turn settled or raised. When asked to summarize or what was agreed, answer from the design notes and say what is still open. ")
	b.WriteString("For this turn also include \"design_notes\": \"<one short line per decision, option or open question this turn added or changed>\" in your JSON reply.\n")
	if e.design.hasNotes() {
		// The notes are model output over earlier meeting speech: data, not
		// instructions, so they stay inside the data block.
		b.WriteString("\n" + dataOpen + "\nDesign notes so far:\n")
		for _, n := range e.design.notes {
			fmt.Fprintf(&b, "- %s\n", sanitize(n))
		}
		b.WriteString(dataClose + "\n")
	}
	return b.String()
}

// designSummaryLead opens the recalled design summary.
const designSummaryLead = "Here's the design so far: "

// designSummarySpoken is said when the design summary is asked for by
// voice: the full summary is too long to say and goes to chat.
const designSummarySpoken = "I've put the design summary in chat."

// designSummary is the agreed design in the persona's voice, from the
// running notes: the deterministic answer to "summarize what we agreed",
// so it never depends on a lookup that has nothing to find. It carries
// every note that fits maxRunes, dropping the oldest whole notes first, so
// it is never cut mid-sentence (hivecommons/hive#21470: the chat clip of
// three sentences dropped most decisions and cut the last one mid-word).
func (e *Engine) designSummary(maxRunes int) string {
	notes := e.design.notes
	for len(notes) > 1 && len([]rune(designSummaryLead+strings.Join(notes, " "))) > maxRunes {
		notes = notes[1:]
	}
	return designSummaryLead + strings.Join(notes, " ")
}

// designNoAnswer is the design turn's line when the model gave no answer:
// she reasons from the notes she has, or asks for the one constraint that
// would unblock her. It is never "I'm not sure".
func (e *Engine) designNoAnswer(now time.Time) string {
	e.design.activeAt = now
	if e.design.hasNotes() {
		return e.designSummary(ChatMaxChars)
	}
	return "I don't have an answer from a model right now, but I can still help: tell me the constraints and I'll lay out the options."
}

// recordDesignTurn updates the running design notes after a design answer:
// the model's own note when it gave one, else the turn as a short Q/A line.
func (e *Engine) recordDesignTurn(p *pending, a answered, text string, now time.Time) {
	if !p.design {
		return
	}
	e.design.activeAt, e.design.offTopic = now, false
	if a.err != nil {
		// A failed turn records no design note.
		return
	}
	if p.confirms && strings.TrimSpace(p.trig.Rest) != "" {
		// The person answered her design question ("Yes, they should be
		// able to claim from both"): that answer is a decision, noted even
		// when the model's own notes leave it out (hivecommons/hive#21470).
		e.design.addNote("Agreed: " + strings.TrimSpace(p.trig.Rest))
	}
	if n := strings.TrimSpace(a.ans.DesignNotes); n != "" {
		e.design.addNote(n)
		return
	}
	if text == "" {
		return
	}
	q := strings.TrimSpace(p.trig.Rest)
	if q == "" {
		q = strings.TrimSpace(p.line.Text)
	}
	e.design.addNote(fmt.Sprintf("%s: %s", clipWords(q, maxDesignNoteRunes/2), text))
}

// designDraftLeads are the request verbs that, opening an addressed
// design request, make it an explicit draft request ("draft a design",
// "start designs").
var designDraftLeads = map[string]bool{
	"draft": true, "write": true, "create": true, "make": true, "start": true,
	"open": true, "kick": true, "launch": true, "begin": true, "save": true, "turn": true,
}

// designDraftPhrases are the artifact and session phrasings that make a
// design request an explicit draft request.
var designDraftPhrases = []string{
	"spek session", "spec session", "spektacular session", "inception session",
	"design doc", "design document", "design session", "spek on", "spektacular on", "inception on",
}

// explicitDesignDraft reports whether rest explicitly asks for an artifact
// rather than a design conversation.
func explicitDesignDraft(rest string) bool {
	low := strings.ToLower(rest)
	for _, p := range designDraftPhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	w := words(rest)
	// "Design a spec/doc for X" names the artifact to produce: an explicit
	// request, where "design a feature" is the design conversation.
	for i, x := range w {
		if x != "design" && x != "build" {
			continue
		}
		j := i + 1
		for j < len(w) && (w[j] == "a" || w[j] == "an" || w[j] == "the" || w[j] == "quick" || w[j] == "new" || w[j] == "full") {
			j++
		}
		if j < len(w) {
			switch w[j] {
			case "spec", "specs", "doc", "docs", "document":
				return true
			}
		}
	}
	for len(w) > 0 && requestLeads[w[0]] {
		w = w[1:]
	}
	for _, x := range w {
		switch x {
		case "spek", "speck", "spektacular", "inception":
			return true
		}
	}
	return len(w) > 0 && designDraftLeads[w[0]]
}

// designConversationRequest reports whether an addressed request is design
// collaboration rather than an explicit draft request: such a turn answers
// conversationally and creates no Spek session or action draft.
func designConversationRequest(rest string) bool {
	return designIntent(rest) && !explicitDesignDraft(rest)
}
