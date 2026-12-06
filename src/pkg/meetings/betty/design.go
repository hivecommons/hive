package betty

import (
	"fmt"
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
	// maxDesignNotes bounds the running design notes.
	maxDesignNotes = 12
	// maxDesignNoteRunes bounds one design note, cut at a sentence or word
	// boundary, never mid-sentence.
	maxDesignNoteRunes = 240
	// DefaultDesignThreadIdle is how long after a design turn a follow-up
	// still belongs to the design conversation when the persona setting is
	// unset (meetings.persona.design_thread_idle_s). Past it the design
	// context and notes are no longer attached to a later question: the
	// live 1:1 battery (2026-12-04) answered a weather follow-up with "it's
	// unrelated to the claim-feature design we just closed out" because a
	// 30-minute window kept the closed design thread alive.
	DefaultDesignThreadIdle = 180 * time.Second
	// minDesignLineWords drops acknowledgements ("yeah", "ok") from the
	// design context.
	minDesignLineWords = 3
	// maxDesignSummarySentences and maxDesignSummaryChars bound the
	// composed design summary. It is longer than a chat answer on purpose:
	// the agreed items must all be named, and the summary ends on a whole
	// sentence instead of the 300-character chat cut ("... chat-message
	// claims need." in the battery).
	maxDesignSummarySentences = 16
	maxDesignSummaryChars     = 1500
	// minDesignConfirmationWords is the least a confirmation of her
	// question must add to be recorded as a decision ("Yes, both paths" is
	// too thin to be a decision on its own).
	minDesignConfirmationWords = 3
	// designDecisionPrefix marks a note captured as a decision the person
	// made, from their own answer rather than the model's summary. The
	// summary states every decision note first, then anything still open
	// (hivecommons/hive#21470: the battery's summary carried one open
	// question and no decision).
	designDecisionPrefix = "Decision: "
	// designOpenPrefix marks a note recording something the discussion has
	// not settled yet.
	designOpenPrefix = "Open question:"
	// minDesignStatementWords is the least an answer to her question must
	// have to be recorded as a decision when it is not a confirmation or an
	// option pick ("yes" alone decides nothing worth recording).
	minDesignStatementWords = 2
)

// designState is the meeting's design conversation: its recent lines and
// its running notes. It is loop-owned engine state.
type designState struct {
	lines    []recentLine
	notes    []string
	activeAt time.Time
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

// active reports whether a design turn happened within the idle window:
// past it, a later question is a new request, not a design follow-up.
func (d *designState) active(now time.Time, idle time.Duration) bool {
	if idle <= 0 {
		idle = DefaultDesignThreadIdle
	}
	return !d.activeAt.IsZero() && now.Sub(d.activeAt) <= idle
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

// addNote appends one design note, keeping the notes bounded. A note is cut
// at a sentence or word boundary, never mid-word, and a note already
// recorded is not added twice.
func (d *designState) addNote(note string) {
	note = trimDesignNote(note, maxDesignNoteRunes)
	if note == "" {
		return
	}
	for _, have := range d.notes {
		if strings.EqualFold(have, note) {
			return
		}
	}
	d.notes = append(d.notes, note)
	if len(d.notes) > maxDesignNotes {
		d.notes = d.notes[len(d.notes)-maxDesignNotes:]
	}
}

// trimDesignNote bounds note at a boundary: the last complete sentence that
// fits, else the last word boundary, closed with an ellipsis so a cut note
// reads as unfinished instead of ending in a false half-sentence.
func trimDesignNote(note string, maxRunes int) string {
	note = strings.Join(strings.Fields(note), " ")
	r := []rune(note)
	if maxRunes <= 0 {
		return ""
	}
	if len(r) <= maxRunes {
		return note
	}
	cut := 0
	for i := 0; i < maxRunes; i++ {
		if (r[i] == '.' || r[i] == '!' || r[i] == '?') && (i+1 == len(r) || r[i+1] == ' ') {
			cut = i + 1
		}
	}
	if cut > 0 {
		return strings.TrimSpace(string(r[:cut]))
	}
	out := strings.TrimRight(string(r[:maxRunes-1]), " \t,;:-")
	if i := strings.LastIndexAny(out, " "); i > 0 {
		out = out[:i]
	}
	return strings.TrimRight(out, " \t,;:-") + "…"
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
// thread that is still live (a question, a confirmation of her question, or
// an answer to hers). A direct lookup (the hive's own state, the weather) is
// never a design turn, even mid-thread, and a weather follow-up belongs to
// the weather thread, not the design one.
func (e *Engine) designTurn(p *pending, now time.Time) bool {
	if !p.addressed || p.trig.Intro {
		return false
	}
	if IsHiveStatusQuestion(p.trig.Rest) {
		return false
	}
	if designIntent(p.line.Text) {
		return true
	}
	// A weather question is a direct lookup, never a design turn, and a
	// weather follow-up ("what about the weekend") belongs to the weather
	// thread even while a design thread is recent.
	if weatherQuestion(p.trig.Rest) {
		return false
	}
	if e.weatherThreadActive(now) && (weatherDayFollowUp(p.trig.Rest) != "" || weatherCorrection(p.trig.Rest)) {
		return false
	}
	if !e.design.active(now, e.s.DesignThreadIdle) {
		return false
	}
	// Mid-thread: a question, a confirmation of what she proposed, or a
	// short statement answering the question she just asked, continues the
	// design.
	if _, ok := designConfirmation(p.line.Text); ok {
		return true
	}
	// A line is an answer to her question only when it reads like one: the
	// same window and shape rules as the action clarify (answer.go). An
	// unrelated question is still a design turn because it asks about the
	// design, never because a stale question was left open.
	return e.isQuestion(p) || (clarifyPending(e.askedBackAt, now) && plausibleClarifyAnswer(p.line.Text, nil))
}

// designAffirmations open a line that confirms what she proposed: her
// questions in the design battery were answered with "Yes, they should be
// able to claim from a slash command and from a chat message", which the
// running notes missed entirely.
var designAffirmations = []string{
	"yes", "yeah", "yep", "yup", "right", "correct", "exactly", "agreed",
	"i agree", "that's right", "thats right", "sounds good", "that works",
	"works for me", "let's do that", "lets do that", "go with that", "sure",
}

// designConfirmation reports whether text confirms what she proposed and
// returns the rest of the line, with the affirmation dropped, in its
// original casing.
func designConfirmation(text string) (rest string, ok bool) {
	t := strings.TrimSpace(text)
	low := strings.ToLower(t)
	for _, a := range designAffirmations {
		if low != a && !strings.HasPrefix(low, a+" ") && !strings.HasPrefix(low, a+",") && !strings.HasPrefix(low, a+".") {
			continue
		}
		rest = strings.TrimSpace(strings.TrimLeft(t[len(a):], ",. "))
		return rest, true
	}
	return "", false
}

// designOrdinals are the words that pick one of the options she laid out
// ("B", "the second one, slash first").
var designOrdinals = map[string]bool{
	"first": true, "second": true, "third": true, "fourth": true, "last": true,
	"1st": true, "2nd": true, "3rd": true, "4th": true,
	"1": true, "2": true, "3": true, "4": true,
}

// designOptionPick reports whether text picks one of the options she
// offered, and returns the pick in the person's own words. A short line
// naming a letter ("B", "option B", "B please") or an ordinal ("the second
// one, slash first") is a decision, whether or not it repeats her keywords.
func designOptionPick(text string) (pick string, ok bool) {
	t := strings.TrimSpace(text)
	w := words(t)
	if len(w) == 0 {
		return "", false
	}
	// A bare letter pick, only in a short line so a word that happens to be
	// one letter ("a") elsewhere is not read as an option.
	if len(w) <= 3 {
		for _, x := range w {
			if len(x) == 1 && x[0] >= 'a' && x[0] <= 'd' {
				return strings.ToUpper(x), true
			}
		}
	}
	for _, x := range w {
		if designOrdinals[x] {
			return t, true
		}
	}
	return "", false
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

// designSummaryText is the agreed design from the running notes: the
// deterministic answer to "summarize what we agreed", so it never depends
// on a lookup that has nothing to find. Decisions come first, each stated
// as a whole sentence, then the rest of the discussion, then what is still
// open: the battery's summary carried one open question and none of the
// four decisions the meeting had made (hivecommons/hive#21470).
func (e *Engine) designSummaryText() string {
	return clipSummary(e.designSummaryBody(), maxDesignSummarySentences, maxDesignSummaryChars)
}

// designSummaryVoice is the spoken form of the summary: the same order
// (decisions first), clipped to whole sentences inside the spoken caps. The
// session posts the full text in chat beside it, so the rest is genuinely
// in chat when it says so.
func (e *Engine) designSummaryVoice() string {
	return clipSummary(speakable(e.designSummaryBody()), VoiceMaxSentences, VoiceMaxChars)
}

// designSummaryBody is every note as a sentence, decisions first, then the
// rest of the discussion, then what is still open.
func (e *Engine) designSummaryBody() string {
	decisions, statements, open := e.design.designSummaryGroups()
	var b strings.Builder
	b.WriteString("Here's the design so far: ")
	first := true
	for _, group := range [][]string{decisions, statements, open} {
		for _, n := range group {
			n = ensureSentence(n)
			if n == "" {
				continue
			}
			if !first {
				b.WriteString(" ")
			}
			b.WriteString(n)
			first = false
		}
	}
	return strings.TrimSpace(b.String())
}

// designSummaryGroups splits the running notes into decisions, other
// statements and open questions, each in the order it was recorded.
func (e *designState) designSummaryGroups() (decisions, statements, open []string) {
	for _, n := range e.notes {
		switch {
		case designIsDecision(n):
			decisions = append(decisions, n)
		case designIsOpen(n):
			open = append(open, n)
		default:
			statements = append(statements, n)
		}
	}
	return decisions, statements, open
}

// designIsDecision reports whether a note records a decision the person
// made.
func designIsDecision(note string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(note)), strings.ToLower(designDecisionPrefix))
}

// designIsOpen reports whether a note records something still open: her
// model notes prefix it, and a note ending in a question is open too.
func designIsOpen(note string) bool {
	n := strings.TrimSpace(note)
	if strings.HasPrefix(strings.ToLower(n), strings.ToLower(designOpenPrefix)) {
		return true
	}
	return strings.HasSuffix(n, "?")
}

// ensureSentence closes a note that has no terminal punctuation with a
// period, so notes join into whole sentences.
func ensureSentence(note string) string {
	note = strings.TrimSpace(note)
	if note == "" {
		return ""
	}
	r := []rune(note)
	if strings.ContainsRune(".!?…", r[len(r)-1]) {
		return note
	}
	return note + "."
}

// clipSummary keeps whole sentences that fit maxSentences and maxChars: it
// only ever cuts between sentences, so a summary never ends mid-sentence.
// A single sentence longer than maxChars is cut at a word boundary instead.
func clipSummary(text string, maxSentences, maxChars int) string {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return ""
	}
	var out strings.Builder
	start, seen := 0, 0
	for i := 0; i < len(text); i++ {
		if text[i] != '.' && text[i] != '!' && text[i] != '?' {
			continue
		}
		if i+1 != len(text) && text[i+1] != ' ' {
			continue
		}
		candidate := strings.TrimSpace(text[start : i+1])
		joined := candidate
		if out.Len() > 0 {
			joined = out.String() + " " + candidate
		}
		if seen+1 > maxSentences || len([]rune(joined)) > maxChars {
			break
		}
		out.Reset()
		out.WriteString(joined)
		seen++
		start = i + 2
	}
	if out.Len() == 0 {
		return clipWords(text, maxChars)
	}
	return out.String()
}

// designNoAnswer is the design turn's line when the model gave no answer:
// she reasons from the notes she has, or asks for the one constraint that
// would unblock her. It is never "I'm not sure".
func (e *Engine) designNoAnswer(now time.Time) string {
	e.design.activeAt = now
	if e.design.hasNotes() {
		return e.designSummaryText()
	}
	return "I don't have an answer from a model right now, but I can still help: tell me the constraints and I'll lay out the options."
}

// recordDesignTurn updates the running design notes after a design answer:
// the decision the person made this turn (in their own words), then the
// model's own note when it gave one, else the turn as a short Q/A line.
func (e *Engine) recordDesignTurn(p *pending, a answered, text string, now time.Time) {
	if !p.design {
		return
	}
	e.design.activeAt = now
	if a.err != nil {
		// A failed turn records no design note.
		return
	}
	// A decision the person made this turn is recorded in their words,
	// whether or not the model also wrote a note, so a later summary names
	// it. It is a confirmation of what she proposed, a pick among the
	// options she laid out, or a statement answering the question she just
	// asked (hivecommons/hive#21470: "Yes, they should be able to claim
	// from a slash command and from a chat message" was lost).
	if d := designDecisionFrom(p); d != "" {
		e.design.addNote(designDecisionPrefix + d)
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
	e.design.addNote(fmt.Sprintf("%s: %s", trimDesignNote(q, maxDesignNoteRunes/3), text))
}

// designDecisionFrom is the decision the person made this turn, in their
// own words, or "" when the turn decided nothing. A confirmation of her
// proposal, a pick among her options, or a statement that answers the
// question she just asked is a decision even when it repeats none of her
// keywords.
func designDecisionFrom(p *pending) string {
	text := designAnswerText(p)
	if rest, ok := designConfirmation(text); ok && len(words(rest)) >= minDesignConfirmationWords {
		return rest
	}
	if IsQuestion(text) {
		return ""
	}
	if pick, ok := designOptionPick(text); ok {
		if len(words(pick)) == 1 {
			return "picked " + pick
		}
		return pick
	}
	if p.answerToQuestion && len(words(text)) >= minDesignStatementWords {
		return text
	}
	return ""
}

// designAnswerText is the person's answer in their own words, with the name
// she was addressed by dropped and the line's punctuation kept ("Betty, the
// second one, slash first" is the same pick as "the second one, slash
// first").
func designAnswerText(p *pending) string {
	raw := strings.TrimSpace(p.line.Text)
	rest := strings.TrimSpace(p.trig.Rest)
	if rest == "" {
		return raw
	}
	same := func(a, b string) bool {
		return strings.EqualFold(strings.Join(words(a), " "), strings.Join(words(b), " "))
	}
	// Drop a single-word address prefix ("Betty, ").
	if i := strings.Index(raw, ","); i > 0 && len(words(raw[:i])) == 1 && same(raw[i+1:], rest) {
		return strings.TrimSpace(raw[i+1:])
	}
	if same(raw, rest) {
		return raw
	}
	return rest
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
