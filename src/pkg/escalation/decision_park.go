package escalation

import (
	"regexp"
	"strings"
	"time"
)

// A red PR parked for a person's decision (stage/085-needs-decision) is
// still its fixer's to repair: the person decides on a branch that can merge.
// What must stop is re-dispatching the fixer to a head it already said it
// cannot fix until that decision is made. Danathar/goodreads-mcp#513 got six
// fix re-dispatches in five hours on one head after the scanner had written
// that the fix needed a test edit the owner's instruction ruled out, then an
// escalation that quoted only exit codes (hivecommons/hive#22265).

// AgentNote is a note a hive agent posted on a PR, recorded against the red
// head the ledger tracked when it arrived.
type AgentNote struct {
	SHA   string    `json:"sha"`
	Agent string    `json:"agent,omitempty"`
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
	// DecisionBlocked reports that the note says the head cannot be fixed
	// without a person's decision (NoteBlocksOnDecision).
	DecisionBlocked bool `json:"decision_blocked,omitempty"`
}

// agentNoteMaxRunes bounds the note text kept and quoted in the escalation
// comment.
const agentNoteMaxRunes = 1000

// decisionBlockedRE matches an agent saying it is held on a person's
// decision: "blocked on the owner's decision", "needs a maintainer
// decision", "a person must decide", or the `/hive decision …` reply it
// offers "to unblock" the head. Quoting a decision someone already gave
// ("per the owner's reply `/hive decision …`", "the owner's /hive decision
// unblocked this") does not match.
var decisionBlockedRE = regexp.MustCompile(`(?is)` +
	`\b(blocked|waiting|parked|held|stuck|paused)\s+(on|for|until)\s+(a|an|the|your|their|this|that)?\s*([\w'’-]+\s+){0,2}?(decision|ruling)\b` +
	`|\bneeds?\s+(a|an|the|your|their)\s+([\w'’-]+\s+){0,2}?(decision|ruling)\b` +
	`|\b(maintainer|owner|person|human|author|reviewer)s?\s+(must|needs?\s+to|has\s+to)\s+decide\b` +
	`|\bunblock\b[^\n]{0,120}/hive\s+decision\b` +
	`|/hive\s+decision\b[^\n]{0,1000}?\bto\s+unblock\b`)

// noteNegationRE matches a clause prefix that ends in a negation ("does
// not", "doesn't", "no longer", "never"), so "does not need a maintainer
// decision" or "no longer blocked on the owner's decision" is not read as a
// blocker. RE2 has no lookbehind, so the prefix is checked separately.
var noteNegationRE = regexp.MustCompile(`(?i)(\bnot|n't|\bno\s+longer|\bnever|\bno)\s*$`)

var (
	noteHTMLCommentRE = regexp.MustCompile(`(?s)<!--.*?-->`)
	noteBlankRunRE    = regexp.MustCompile(`\n{3,}`)
)

// NoteBlocksOnDecision reports whether an agent note says the PR's head
// cannot be fixed until a person decides something. Hidden markers are
// ignored, and a match negated in its own clause does not count, except for
// the `/hive decision` forms: there a negation ("I can't unblock this
// without your /hive decision") is part of the blocker.
func NoteBlocksOnDecision(body string) bool {
	text := noteHTMLCommentRE.ReplaceAllString(body, " ")
	for _, m := range decisionBlockedRE.FindAllStringIndex(text, -1) {
		if strings.Contains(strings.ToLower(text[m[0]:m[1]]), "/hive") || !negatedBefore(text[:m[0]]) {
			return true
		}
	}
	return false
}

// negatedBefore reports whether the clause that ends at the end of prefix
// ends in a negation. The clause starts after the last sentence or clause
// break.
func negatedBefore(prefix string) bool {
	if i := strings.LastIndexAny(prefix, ".;:,!?\n"); i >= 0 {
		prefix = prefix[i+1:]
	}
	return noteNegationRE.MatchString(prefix)
}

// noteExcerpt is the note as a person should read it in the escalation
// comment: hidden markers and the hive identity footer dropped, blank runs
// collapsed, capped at agentNoteMaxRunes.
func noteExcerpt(body string) string {
	return noteExcerptMax(body, agentNoteMaxRunes)
}

// noteExcerptMax is noteExcerpt capped at maxRunes.
func noteExcerptMax(body string, maxRunes int) string {
	body = noteHTMLCommentRE.ReplaceAllString(strings.ReplaceAll(body, "\r\n", "\n"), "")
	lines := strings.Split(body, "\n")
	kept := lines[:0]
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "🐝") || strings.HasPrefix(t, "<sub>") || strings.HasPrefix(t, "-- hive:") {
			continue
		}
		kept = append(kept, strings.TrimRight(line, " \t"))
	}
	text := strings.TrimSpace(noteBlankRunRE.ReplaceAllString(strings.Join(kept, "\n"), "\n\n"))
	// The identity footer opens with a horizontal rule; drop it once the
	// footer lines under it are gone.
	text = strings.TrimSpace(strings.TrimSuffix(text, "---"))
	if runes := []rune(text); len(runes) > maxRunes {
		text = strings.TrimSpace(string(runes[:maxRunes])) + "…"
	}
	return text
}

// observeDecisionPark folds this pass's park state into the entry. The park
// lifting means a person answered, so the fixer's report about the question
// they answered no longer holds re-dispatch back.
func (e *Entry) observeDecisionPark(parked bool) {
	if e.AwaitingDecision && !parked {
		e.DecisionBlockedSHA = ""
	}
	e.AwaitingDecision = parked
}

// decisionBlockedLocked reports whether the PR is parked for a decision and
// an agent reported the current red head blocked on it.
func decisionBlockedLocked(e *Entry) bool {
	return e.AwaitingDecision && e.CurRedSHA != "" && e.DecisionBlockedSHA == e.CurRedSHA
}

// RecordAgentNote records a note a hive agent posted on a PR the ledger
// tracks red, against its current red head. A note saying that head cannot
// be fixed without a person's decision marks the head decision-blocked. A PR
// the ledger does not track red is ignored: there is nothing to re-dispatch
// or escalate on it.
func (s *Store) RecordAgentNote(repo string, number int, agent, body string) {
	text := noteExcerpt(body)
	if text == "" {
		return
	}
	blocked := NoteBlocksOnDecision(body)
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.noteEntryLocked(repo, number)
	if e == nil || e.CurRedSHA == "" {
		return
	}
	e.AgentNote = &AgentNote{SHA: e.CurRedSHA, Agent: strings.TrimSpace(agent), Text: text, At: s.now(), DecisionBlocked: blocked}
	if blocked {
		e.DecisionBlockedSHA = e.CurRedSHA
	}
	s.recordDiagnosedFixLocked(e, agent, body)
	s.saveLocked()
}

// noteEntryLocked is the ledger entry for a note's PR. The ledger keys on the
// repo as the GitHub API spells it, while a relayed note carries the repo as
// the agent typed it, so a case-only mismatch still finds the entry.
func (s *Store) noteEntryLocked(repo string, number int) *Entry {
	if e := s.entries[Key(repo, number)]; e != nil {
		return e
	}
	want := Key(repo, number)
	for k, e := range s.entries {
		if strings.EqualFold(k, want) {
			return e
		}
	}
	return nil
}

// AgentNoteOn returns the latest agent note recorded on headSHA ("" means
// the red head the ledger currently tracks); false when there is none.
func (s *Store) AgentNoteOn(repo string, number int, headSHA string) (AgentNote, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	if e == nil || e.AgentNote == nil {
		return AgentNote{}, false
	}
	if headSHA == "" {
		headSHA = e.CurRedSHA
	}
	if headSHA == "" || e.AgentNote.SHA != headSHA {
		return AgentNote{}, false
	}
	return *e.AgentNote, true
}

// writeAgentNote renders the agent's latest note on the escalated head as a
// quote, so the person sees what the fixer is waiting on.
func writeAgentNote(b *strings.Builder, n *AgentNote) {
	if n == nil || n.Text == "" {
		return
	}
	who := "an agent"
	if n.Agent != "" {
		who = "`" + n.Agent + "`"
	}
	sha := n.SHA
	if len(sha) > 7 {
		sha = sha[:7]
	}
	when := ""
	if !n.At.IsZero() {
		when = ", " + n.At.UTC().Format("2006-01-02 15:04 UTC")
	}
	if n.DecisionBlocked {
		b.WriteString("**The fixer is waiting on a person's decision.** ")
	}
	b.WriteString("Latest note from " + who + " on head `" + sha + "`" + when + ":\n\n")
	for _, line := range strings.Split(n.Text, "\n") {
		if line == "" {
			b.WriteString(">\n")
			continue
		}
		b.WriteString("> " + line + "\n")
	}
	b.WriteString("\n")
}
