package betty

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/meetings/actions"
)

// Action requests (hivecommons/hive#18406): "Betty, open an issue for the
// lobby timeout", "make that an RFC", "start a Spek session on calendar
// sync", "save that as a knowledge note". The persona drafts the item from
// the request and the recent transcript and hands it to the approval queue;
// she never creates anything herself, and her confirmation says the draft
// is waiting for approval. An unclear request gets one clarifying question
// first.

// Action reply triggers.
const (
	TriggerAction        = "action"
	TriggerActionClarify = "action_clarify"
)

// Action timing and limits.
const (
	// DefaultDraftTimeout bounds the model call that drafts an item.
	DefaultDraftTimeout = 6 * time.Second
	// clarifyWindow is how long a clarifying question waits for its answer.
	clarifyWindow = 2 * time.Minute
	// excerptLines is the transcript kept with a draft.
	excerptLines = 8
	// maxDraftTitleRunes bounds a drafted title.
	maxDraftTitleRunes = 90
	// maxDraftBodyRunes bounds a drafted body.
	maxDraftBodyRunes = 1500
	// maxQuotedTitleRunes bounds the title quoted in a chat confirmation.
	maxQuotedTitleRunes = 120
	// draftContextLines is how many transcript lines a rule-drafted body
	// carries as context around the request.
	draftContextLines = 3
	// maxDraftContextLineRunes bounds one transcript line in a rule-drafted
	// body.
	maxDraftContextLineRunes = 240
	// draftContextMinWords drops one- and two-word acknowledgements ("Yeah.",
	// "okay thanks") from a rule-drafted body.
	draftContextMinWords = 4
	// maxClarifyAnswerWords bounds a line read as the answer to a clarifying
	// question: anything longer is a new request, not an answer
	// (hivecommons/hive#21591).
	maxClarifyAnswerWords = 20
)

// Action replies. None of them says the item exists: only an approval
// creates it, and the result is posted separately.
const (
	actionWaiting   = "Drafted %s: '%s'. It's waiting for approval in the hive."
	actionAuto      = "Drafted %s: '%s'. Knowledge notes are saved without approval on this hive; I'll post here once it's saved."
	actionFailed    = "Sorry, I couldn't queue that draft for approval."
	actionTypeOff   = "Sorry, drafting %ss from meetings is turned off on this hive."
	actionClarify   = "Happy to draft %s. What should it be about?"
	actionCancelled = "Okay, no draft then."
)

// ActionSink is the approval queue as one meeting sees it
// (*actions.MeetingSink).
type ActionSink interface {
	Settings() actions.Settings
	Submit(d actions.Draft) (actions.Draft, error)
}

// actionState is the engine's action-request state.
type actionState struct {
	sink ActionSink
	mu   sync.Mutex
	// ask is the clarifying question waiting for its answer.
	ask *actionAsk
}

// actionAsk is one clarifying question.
type actionAsk struct {
	typ     actions.Type
	line    Line
	at      time.Time
	context []recentLine
	// question is the text asked, and terms the content words an answer
	// should answer with ("the open PRs, agent count, Joe Rund"). A question
	// with no options (the fixed "what should it be about?") has no terms,
	// so any short statement counts as an answer.
	question string
	terms    []string
}

// SetActions turns action requests on with a sink; call it before Start.
func (e *Engine) SetActions(s ActionSink) { e.act.sink = s }

// actionVerbs ask for something to be made. "design" and "build" are here
// for the spoken no-comma form ("betty design a feature for search" reads
// its verb through actionAddress); in DetectAction a design verb is handled
// by designBuildRequest before the noun scan, so it never misroutes a
// request like "design the issue tracker" to an issue draft.
var actionVerbs = map[string]bool{
	"open": true, "file": true, "create": true, "make": true, "start": true, "raise": true, "log": true,
	"write": true, "draft": true, "save": true, "add": true, "record": true, "store": true, "turn": true,
	"put": true, "kick": true, "begin": true, "launch": true, "capture": true, "keep": true, "spin": true,
	"take": true, "jot": true, "submit": true, "note": true, "design": true, "build": true,
}

// notActionStarts begin a question about an item, not a request for one.
var notActionStarts = map[string]bool{
	"what": true, "whats": true, "what's": true, "why": true, "how": true, "when": true, "where": true,
	"who": true, "which": true, "is": true, "are": true, "was": true, "were": true, "does": true, "did": true,
	"has": true, "have": true, "had": true,
}

// negations cancel a request ("don't open an issue").
var negations = map[string]bool{"don't": true, "dont": true, "not": true, "never": true, "no": true, "without": true}

// subjectLead is the one leading word dropped from a subject.
var subjectLead = map[string]bool{
	"for": true, "on": true, "about": true, "to": true, "regarding": true, "re": true, "covering": true,
	"called": true, "titled": true, "named": true, "saying": true, "of": true, "that": true,
}

// pronounSubjects point at the discussion rather than naming a subject.
var pronounSubjects = map[string]bool{
	"": true, "that": true, "this": true, "it": true, "that one": true, "this one": true, "those": true,
	"these": true, "them": true, "the above": true, "what we just said": true, "what we discussed": true,
}

// trailingFiller is dropped from the end of a subject.
var trailingFiller = map[string]bool{"please": true, "thanks": true, "now": true, "too": true}

// draftContextSkipOpeners open extemporising, not content ("Let's see, she
// just thought we invoke turtles."): they never make a draft's context.
var draftContextSkipOpeners = []string{"let's see", "let me see", "lets see"}

// cancelPhrases answer a clarifying question with "never mind".
var cancelPhrases = []string{"never mind", "nevermind", "cancel", "forget it", "no thanks", "skip it"}

// DetectAction reads an addressed request (the words after the persona's
// name) for an action: the type and the subject it names, empty when it
// points at the discussion ("make that an RFC").
func DetectAction(rest string) (actions.Type, string, bool) {
	w := strings.Fields(strings.ToLower(rest))
	if len(w) == 0 || notActionStarts[w[0]] {
		return "", "", false
	}
	if subject, ok := designBuildRequest(w); ok {
		return actions.TypeSpek, subject, true
	}
	for i := range w {
		typ, skip, ok := actionNoun(w, i)
		if !ok {
			continue
		}
		verb, neg := false, false
		for _, x := range w[:i] {
			verb = verb || actionVerbs[x]
			neg = neg || negations[x]
		}
		if !verb || neg {
			return "", "", false
		}
		return typ, subjectOf(w[i+1+skip:]), true
	}
	return "", "", false
}

// actionNoun reports whether w[i] names an action type, and how many words
// after it belong to the noun ("spek session", "knowledge note").
func actionNoun(w []string, i int) (actions.Type, int, bool) {
	next := ""
	if i+1 < len(w) {
		next = w[i+1]
	}
	switch w[i] {
	case "issue", "bug", "ticket":
		return actions.TypeIssue, 0, true
	case "rfc":
		return actions.TypeRFC, 0, true
	case "spek", "speck", "spektacular", "inception":
		if next == "session" {
			return actions.TypeSpek, 1, true
		}
		return actions.TypeSpek, 0, true
	case "spec":
		if next == "session" {
			return actions.TypeSpek, 1, true
		}
		if plainSpekRequest(w, i) {
			return actions.TypeSpek, 0, true
		}
	case "specs", "design", "designs":
		if plainSpekRequest(w, i) {
			if next == "doc" || next == "document" || next == "session" {
				return actions.TypeSpek, 1, true
			}
			return actions.TypeSpek, 0, true
		}
	case "knowledge":
		switch next {
		case "note", "item", "fact", "entry", "base":
			return actions.TypeKnowledge, 1, true
		}
		return actions.TypeKnowledge, 0, true
	case "note", "fact":
		return actions.TypeKnowledge, 0, true
	}
	return "", 0, false
}

// maxWordsBeforeSpekNoun bounds the words between the verb and "spec" or
// "design" ("write up a quick spec").
const maxWordsBeforeSpekNoun = 4

// requestLeads may open a request before its verb ("can you please start").
var requestLeads = map[string]bool{
	"please": true, "can": true, "could": true, "would": true, "will": true, "you": true,
	"go": true, "ahead": true, "and": true, "just": true, "now": true, "also": true,
	"let's": true, "lets": true, "let": true, "us": true,
}

// notSpekDesignFollows are words after "design" that name something else
// ("design review", "design meeting").
var notSpekDesignFollows = map[string]bool{
	"review": true, "reviews": true, "meeting": true, "meetings": true, "decision": true, "decisions": true,
	"choice": true, "choices": true, "pattern": true, "patterns": true,
}

// plainSpekRequest reports whether "spec" or "design" at w[i] is the object of
// a request: only request lead words, then an action verb, then a few words.
// "the spec says" and "per the design" are talk about a spec, not a request.
func plainSpekRequest(w []string, i int) bool {
	if i+1 < len(w) && notSpekDesignFollows[w[i+1]] {
		return false
	}
	for v := 0; v < i; v++ {
		if actionVerbs[w[v]] {
			for _, x := range w[:v] {
				if !requestLeads[x] {
					return false
				}
			}
			return i-v-1 <= maxWordsBeforeSpekNoun
		}
	}
	return false
}

// designVerbs are request verbs that ask for a design ("design the new
// onboarding flow", "build a feature that exports notes"): the verb itself
// is the request, where the noun scan above waits for a spec noun that
// never comes and the request would fall through to a conversational
// answer. The persona hands these to Spektacular as a Spek session draft
// instead.
var designVerbs = map[string]bool{"design": true, "build": true}

// buildRequestNouns are what a "build" request designs: "build" routes to
// Spektacular only for a feature ("build a feature that ...", "build
// something to ..."), not for talk about building in general.
var buildRequestNouns = map[string]bool{"feature": true, "something": true}

// maxWordsBeforeBuildNoun bounds how far into a "build" request the feature
// noun may sit ("build a new feature for search").
const maxWordsBeforeBuildNoun = 3

// designSubjectLead is dropped from the start of a design request's subject:
// articles, the spec nouns themselves ("design a spec for X") and
// "something".
var designSubjectLead = map[string]bool{
	"a": true, "an": true, "the": true,
	"spec": true, "specs": true, "spek": true, "design": true, "designs": true,
	"doc": true, "docs": true, "document": true, "session": true,
	"feature": true, "something": true,
}

// designBuildRequest reads a verb-led design or build-feature request: the
// words before the verb must be request leads (so "we should design the
// flow" stays talk), a "build" request must name a feature, and the object
// must not name a design-* thing ("design review"). It returns the subject
// the request is about, empty when it points at the discussion ("design
// that").
func designBuildRequest(w []string) (string, bool) {
	for v, x := range w {
		if !designVerbs[x] {
			continue
		}
		for _, lead := range w[:v] {
			if !requestLeads[lead] {
				return "", false
			}
		}
		obj := w[v+1:]
		if len(obj) == 0 {
			return "", false
		}
		if x == "build" && !buildFeature(obj) {
			return "", false
		}
		for len(obj) > 0 && designSubjectLead[obj[0]] {
			obj = obj[1:]
		}
		if len(obj) > 0 && notSpekDesignFollows[obj[0]] {
			return "", false
		}
		return subjectOf(obj), true
	}
	return "", false
}

// buildFeature reports whether a "build" request's object names a feature.
func buildFeature(obj []string) bool {
	for i, x := range obj {
		if buildRequestNouns[x] {
			return true
		}
		if i >= maxWordsBeforeBuildNoun {
			return false
		}
	}
	return false
}

func subjectOf(w []string) string {
	if len(w) > 0 && subjectLead[w[0]] {
		w = w[1:]
	}
	for len(w) > 0 && trailingFiller[w[len(w)-1]] {
		w = w[:len(w)-1]
	}
	s := strings.Join(w, " ")
	if pronounSubjects[s] {
		return ""
	}
	return s
}

// repoMention finds a monitored repo named in a request: its owner/repo
// anywhere, or its short name right after "in", "to", "on" or "for", or
// before "repo".
func repoMention(text string, repos []string) string {
	low := strings.ToLower(text)
	for _, r := range repos {
		if strings.Contains(low, strings.ToLower(r)) {
			return r
		}
	}
	w := words(text)
	for _, r := range repos {
		short := strings.ToLower(r[strings.LastIndex(r, "/")+1:])
		for i, x := range w {
			if x != short {
				continue
			}
			before := i > 0 && (w[i-1] == "in" || w[i-1] == "to" || w[i-1] == "on" || w[i-1] == "for")
			after := i+1 < len(w) && (w[i+1] == "repo" || w[i+1] == "repository")
			if before || after {
				return r
			}
		}
	}
	return ""
}

// actionAddress reads a line that opens with one of the persona's names
// followed straight by an action verb, the way speech-to-text writes a
// request without the comma ("betty open an issue for the lobby timeout").
func (e *Engine) actionAddress(text string) (string, bool) {
	w := normalize(words(text))
	for _, name := range e.match.names {
		start := 0
		if len(w) > 0 && greetings[w[0]] && hasPrefix(w[1:], name) {
			start = 1
		}
		if !hasPrefix(w[start:], name) {
			continue
		}
		after := w[start+len(name):]
		if len(after) > 1 && after[0] == "please" {
			after = after[1:]
		}
		if len(after) > 0 && actionVerbs[after[0]] {
			return strings.Join(after, " "), true
		}
	}
	return "", false
}

// contextLines is the recent transcript before the current line.
func (e *Engine) contextLines() []recentLine {
	all := e.recentLines()
	if len(all) == 0 {
		return nil
	}
	return all[:len(all)-1]
}

// send posts a reply from a draft goroutine; it gives up when the engine
// stops. A pause holds the reply (pause.go).
func (e *Engine) send(r Reply) {
	if e.paused.Load() {
		e.drop("paused")
		return
	}
	if r.Kind == "" {
		r.Kind = KindChat
	}
	select {
	case e.out <- r:
	case <-e.ctx.Done():
	}
}

// onActionLine handles a line as an action request, or as the answer to
// the persona's clarifying question. It reports whether it took the line.
func (e *Engine) onActionLine(l Line, trig Trigger, now time.Time) bool {
	if e.act.sink == nil {
		return false
	}
	if !trig.Addressed && !trig.Intro {
		if rest, ok := e.actionAddress(l.Text); ok {
			trig.Addressed, trig.Rest = true, rest
		}
	}
	typ, subject, isAction := "", "", false
	if trig.Addressed && !trig.Intro {
		var t actions.Type
		t, subject, isAction = DetectAction(trig.Rest)
		typ = string(t)
		if isAction && t == actions.TypeSpek && designConversationRequest(trig.Rest) {
			// "Design a feature for X" is design collaboration, not a
			// request to start Spektacular: it is answered conversationally
			// and creates no Spek session or draft unless the person
			// explicitly asks for one ("start a spek session", "draft a
			// design") (design.go).
			isAction = false
		}
	}
	e.act.mu.Lock()
	ask := e.act.ask
	if ask != nil && clarifyExpired(ask.at, now) {
		ask, e.act.ask = nil, nil
	}
	if ask != nil && isAction && strings.EqualFold(strings.TrimSpace(ask.line.Who), strings.TrimSpace(l.Who)) {
		// A new action request from the person the question was asked of
		// supersedes it: the line is read as what it says, never as an answer
		// to the stale question.
		ask, e.act.ask = nil, nil
	}
	if ask != nil && !isAction && strings.EqualFold(strings.TrimSpace(ask.line.Who), strings.TrimSpace(l.Who)) {
		answer := l.Text
		if trig.Addressed {
			answer = trig.Rest
		}
		low := strings.ToLower(answer)
		for _, p := range cancelPhrases {
			if strings.Contains(low, p) {
				e.act.ask = nil
				e.act.mu.Unlock()
				e.emit(Reply{Text: actionCancelled, Trigger: TriggerActionClarify, Question: l.Text})
				return true
			}
		}
		if !plausibleClarifyAnswer(answer, ask.terms) {
			// An unrelated line (a question about something else, a long
			// remark) is not the answer: the question expires and the line is
			// handled normally, so the person's question is answered and no
			// draft is made from it (hivecommons/hive#21591).
			ask, e.act.ask = nil, nil
		} else {
			e.act.ask = nil
			e.act.mu.Unlock()
			subject := strings.TrimSpace(answer)
			if pronounSubjects[strings.ToLower(strings.Trim(subject, ".!?,; "))] {
				subject = ""
			}
			e.startDraft(ask.typ, ask.line, subject, ask.context, &recentLine{Who: l.Who, Text: l.Text}, false, "")
			return true
		}
	}
	e.act.mu.Unlock()
	if !isAction {
		return false
	}
	t := actions.Type(typ)
	st := e.act.sink.Settings()
	if !st.Enabled {
		// Turned off: an ordinary addressed request.
		return false
	}
	if !st.Allows(t) {
		e.emit(Reply{Text: fmt.Sprintf(actionTypeOff, t.Noun()), Trigger: TriggerAction, Question: l.Text, VoiceWanted: trig.VoiceWanted})
		return true
	}
	ctxLines := e.contextLines()
	if subject == "" && len(ctxLines) == 0 {
		e.emit(e.askClarify(t, l, ctxLines, now))
		return true
	}
	e.startDraft(t, l, subject, ctxLines, nil, true, trig.Rest)
	return true
}

// askClarify remembers the one clarifying question and returns it; the
// caller posts it.
func (e *Engine) askClarify(t actions.Type, l Line, ctxLines []recentLine, now time.Time) Reply {
	text := fmt.Sprintf(actionClarify, t.WithArticle())
	e.act.mu.Lock()
	e.act.ask = &actionAsk{typ: t, line: l, at: now, context: ctxLines, question: text}
	e.act.mu.Unlock()
	return Reply{Text: text, Trigger: TriggerActionClarify, Question: l.Text}
}

// draftReply is the model's draft.
type draftReply struct {
	Title    string `json:"title"`
	Body     string `json:"body"`
	Repo     string `json:"repo"`
	Clear    *bool  `json:"clear"`
	Question string `json:"question"`
}

// startDraft drafts the item off the engine goroutine, queues it and
// confirms. answer is the reply to the clarifying question, when there was
// one; allowAsk lets the model ask that one question. requestRest is the
// addressed request without the persona's name; it names the title when the
// request does not ("Betty, let's start a design session.").
func (e *Engine) startDraft(t actions.Type, req Line, subject string, ctxLines []recentLine, answer *recentLine, allowAsk bool, requestRest string) {
	st := e.act.sink.Settings()
	repo := repoMention(req.Text+" "+subject, st.Repos)
	excerpt := renderExcerpt(ctxLines, req, answer)
	useModel := e.d.LLM != nil && !e.exhausted.Load()
	at := e.d.Now()
	go func() {
		title, body := ruleDraft(t, req, subject, ctxLines)
		if useModel {
			ctx, cancel := context.WithTimeout(e.ctx, DefaultDraftTimeout)
			raw, err := e.d.LLM.Complete(ctx, SystemPrompt(e.s.Persona), draftPrompt(t, req, subject, ctxLines, answer, st.Repos, allowAsk))
			cancel()
			if dr, ok := parseDraft(raw); err == nil && ok {
				if allowAsk && dr.Clear != nil && !*dr.Clear && strings.TrimSpace(dr.Question) != "" {
					q := ClipChat(dr.Question)
					e.act.mu.Lock()
					e.act.ask = &actionAsk{typ: t, line: req, at: at, context: ctxLines, question: q, terms: clarifyTerms(q)}
					e.act.mu.Unlock()
					e.send(Reply{Text: q, Trigger: TriggerActionClarify, Question: req.Text})
					return
				}
				if dr.Title != "" {
					title = dr.Title
				}
				if dr.Body != "" {
					body = dr.Body
				}
				if repo == "" {
					repo = dr.Repo
				}
			} else if err != nil {
				e.log.Info("[meetings] persona draft model unavailable; drafting from rules", "error", err)
			}
		}
		// The request line itself names what to draft when it points at no
		// subject ("let's start a design session"): never the last thing
		// said, which is often chatter after or around the request.
		if title == "" {
			title = draftTitleFromRequest(requestRest)
		}
		if title == "" && allowAsk {
			e.send(e.askClarify(t, req, ctxLines, at))
			return
		}
		if title == "" {
			title = "Follow-up from the meeting"
		}
		d, err := e.act.sink.Submit(actions.Draft{
			Type: t, Title: clip(title, maxDraftTitleRunes), Body: clipKeepLines(body, maxDraftBodyRunes), Repo: repo,
			Excerpt: excerpt, RequestedBy: req.Who, Request: req.Text, Spoken: req.Spoken,
		})
		if err != nil {
			e.log.Warn("[meetings] persona draft not queued", "type", t, "error", err)
			e.send(Reply{Text: actionFailed, Trigger: TriggerAction, Question: req.Text})
			return
		}
		format := actionWaiting
		if d.AutoApproved {
			format = actionAuto
		}
		e.send(Reply{Text: fmt.Sprintf(format, t.WithArticle(), clip(d.Title, maxQuotedTitleRunes)), Trigger: TriggerAction, Question: req.Text})
	}()
}

// ruleDraft drafts without a model: the subject as the title (empty when the
// request names none, so the caller can take the request line), the request
// and the substantive lines around it as the body.
func ruleDraft(t actions.Type, req Line, subject string, ctxLines []recentLine) (string, string) {
	title := capitalize(clip(subject, maxDraftTitleRunes))
	var b strings.Builder
	who := strings.TrimSpace(req.Who)
	if who == "" {
		who = "Someone"
	}
	fmt.Fprintf(&b, "%s asked for %s in the meeting: %q.", who, t.WithArticle(), clip(req.Text, maxDraftTitleRunes*2))
	if ctx := draftContext(ctxLines, subject); len(ctx) > 0 {
		b.WriteString("\n\nContext from the meeting:")
		for _, l := range ctx {
			lw := strings.TrimSpace(l.Who)
			if lw == "" {
				lw = "unknown"
			}
			fmt.Fprintf(&b, "\n%s: %s", lw, clip(strings.Join(strings.Fields(l.Text), " "), maxDraftContextLineRunes))
		}
	}
	return title, b.String()
}

// draftTitleFromRequest names a draft after the addressed request itself,
// minus the wake word and the lead words that ask ("let's", "please",
// "can you"): "Betty, let's start a design session." becomes "Start a design
// session". It returns "" when nothing remains.
func draftTitleFromRequest(rest string) string {
	w := strings.Fields(strings.ToLower(strings.TrimSpace(rest)))
	for len(w) > 0 && requestLeads[w[0]] {
		w = w[1:]
	}
	// "make that an rfc" points at the discussion: the caller asks the one
	// clarifying question instead of titling the draft after the reference.
	if len(w) >= 2 && actionVerbs[w[0]] && pronounSubjects[w[1]] {
		return ""
	}
	s := strings.Trim(strings.Join(w, " "), " .!?,;:")
	if pronounSubjects[s] {
		return ""
	}
	return capitalize(clip(s, maxDraftTitleRunes))
}

// draftContext is the last few substantive lines before the request, in
// transcript order: acknowledgements, extemporising openers and a repeat of
// the subject are skipped, so the body never leads with "Yes." or a line of
// thinking aloud.
func draftContext(ctxLines []recentLine, subject string) []recentLine {
	out := make([]recentLine, 0, draftContextLines)
	for i := len(ctxLines) - 1; i >= 0 && len(out) < draftContextLines; i-- {
		if !draftContextSubstantive(ctxLines[i].Text, subject) {
			continue
		}
		out = append(out, ctxLines[i])
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// draftContextSubstantive reports whether a transcript line carries content
// worth a draft's body.
func draftContextSubstantive(text, subject string) bool {
	s := strings.TrimSpace(text)
	if s == "" || strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(subject)) {
		return false
	}
	if len(strings.Fields(s)) < draftContextMinWords {
		return false
	}
	low := strings.ToLower(s)
	for _, open := range draftContextSkipOpeners {
		if strings.HasPrefix(low, open) {
			return false
		}
	}
	return true
}

func capitalize(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// clipKeepLines bounds text but keeps its line breaks.
func clipKeepLines(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// renderExcerpt is the transcript kept with a draft: the last few lines,
// the request and the answer to a clarifying question.
func renderExcerpt(ctxLines []recentLine, req Line, answer *recentLine) string {
	lines := ctxLines
	if len(lines) > excerptLines {
		lines = lines[len(lines)-excerptLines:]
	}
	all := append(append([]recentLine{}, lines...), recentLine{Who: req.Who, Text: req.Text})
	if answer != nil {
		all = append(all, *answer)
	}
	var b strings.Builder
	for _, l := range all {
		who := strings.TrimSpace(l.Who)
		if who == "" {
			who = "unknown"
		}
		fmt.Fprintf(&b, "%s: %s\n", who, strings.Join(strings.Fields(l.Text), " "))
	}
	return strings.TrimSpace(b.String())
}

// draftPrompt asks the model for a draft. The request and transcript are
// data; the type is fixed by the request and the repo is checked against
// the monitored list afterwards, so neither can be steered from the data.
func draftPrompt(t actions.Type, req Line, subject string, ctxLines []recentLine, answer *recentLine, repos []string, allowAsk bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Someone in the meeting asked you to draft %s for the hive. Draft it from their request and the recent transcript. It will wait for a person to approve it; do not say it was created.\n", t.WithArticle())
	b.WriteString("Write a short, specific title (under 80 characters, no prefix like \"Issue:\") and a short plain Markdown body (two to five sentences) saying what was discussed and what is wanted. Do not invent facts that are not in the data.\n")
	if t.NeedsRepo() && len(repos) > 0 {
		fmt.Fprintf(&b, "If the request or transcript clearly names one of these repositories, set repo to it; otherwise leave repo empty: %s.\n", strings.Join(repos, ", "))
	}
	if allowAsk {
		b.WriteString("If the data does not say what the item is about, set clear to false and write one short clarifying question.\n")
	} else {
		b.WriteString("Set clear to true and draft from what you have.\n")
	}
	b.WriteString("\n" + dataOpen + "\n")
	fmt.Fprintf(&b, "Request from %s: %s\n", sanitize(req.Who), sanitize(req.Text))
	if subject != "" {
		fmt.Fprintf(&b, "Subject: %s\n", sanitize(subject))
	}
	if answer != nil {
		fmt.Fprintf(&b, "Their answer to your clarifying question: %s\n", sanitize(answer.Text))
	}
	if len(ctxLines) > 0 {
		b.WriteString("\nRecent transcript:\n")
		for _, l := range ctxLines {
			fmt.Fprintf(&b, "%s: %s\n", sanitize(l.Who), sanitize(l.Text))
		}
	}
	b.WriteString(dataClose + "\n\n")
	b.WriteString(`Reply with only a JSON object: {"title": "<title>", "body": "<body>", "repo": "<owner/repo or empty>", "clear": <true or false>, "question": "<clarifying question or empty>"}`)
	return b.String()
}

// parseDraft reads the model's JSON draft.
func parseDraft(raw string) (draftReply, bool) {
	i, j := strings.Index(raw, "{"), strings.LastIndex(raw, "}")
	if i < 0 || j <= i {
		return draftReply{}, false
	}
	var d draftReply
	if err := json.Unmarshal([]byte(raw[i:j+1]), &d); err != nil {
		return draftReply{}, false
	}
	d.Title = strings.Trim(strings.Join(strings.Fields(d.Title), " "), "\"'")
	d.Body = strings.TrimSpace(d.Body)
	d.Repo = strings.Trim(strings.TrimSpace(d.Repo), "/")
	return d, true
}
