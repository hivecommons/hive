package escalation

import (
	"regexp"
	"strings"
)

// A PR the fix loop escalated at its cap is parked on needs-human, and no
// hive lane works a parked PR. When a hive agent's triage then names the
// exact fix (a hive-baseline-check.sh FIX_DIFF verdict plus concrete file
// lines), the hive grants ONE more fix dispatch carrying that diagnosis,
// instead of leaving the PR for a person to apply what the hive already
// worked out. Danathar/tududi#826 sat red for four hours after the quality
// agent wrote "whoever picks this up after the escalation: apply the two
// test fixes below and push" (hivecommons/hive#23854).
//
// The grant is deliberately narrow: only an escalation the hive raised
// itself (RaisedHere), never a needs-human a person applied; never on a PR
// parked for a person's decision; and once per escalation. The label stays
// on: a green head lifts it through the ordinary green un-park, and a still
// red head stays with the person, with no further dispatch and no re-park.

// diagnosedFixMaxRunes bounds the diagnosis text carried in the kick. It is
// larger than agentNoteMaxRunes because the fixer needs the named changes,
// not a summary of them.
const diagnosedFixMaxRunes = 6000

var (
	// fixDiffRE matches the baseline helper's PR-local verdict.
	fixDiffRE = regexp.MustCompile(`\bFIX_DIFF\b`)
	// fixLocationRE matches a concrete line-level location: path.ext:123, a
	// GitHub #L123 anchor, or "line 123" / "lines 12-20".
	fixLocationRE = regexp.MustCompile(`(?i)[\w./-]+\.[a-z0-9]{1,8}:\d+\b|#L\d+\b|\blines?\s+\d+`)
)

// NoteNamesFix reports whether an agent note is a diagnosis that names the
// fix: a FIX_DIFF verdict plus at least one concrete line-level location.
// Hidden markers are ignored.
func NoteNamesFix(body string) bool {
	text := noteHTMLCommentRE.ReplaceAllString(body, " ")
	return fixDiffRE.MatchString(text) && fixLocationRE.MatchString(text)
}

// recordDiagnosedFixLocked keeps a fix-naming diagnosis posted on a PR the
// hive escalated itself, while its one extra dispatch is still unspent. A
// later diagnosis before the dispatch replaces an earlier one.
func (s *Store) recordDiagnosedFixLocked(e *Entry, agent, body string) {
	if !e.Escalated || !e.RaisedHere || e.DiagnosedFixSent || e.ReporterTrustReason != "" {
		return
	}
	if !NoteNamesFix(body) {
		return
	}
	text := noteExcerptMax(body, diagnosedFixMaxRunes)
	if text == "" {
		return
	}
	e.DiagnosedFix = &AgentNote{SHA: e.CurRedSHA, Agent: strings.TrimSpace(agent), Text: text, At: s.now()}
}

// DiagnosedFixDue returns the diagnosis an escalated PR's one extra fix
// dispatch should carry, and whether that dispatch is still owed. It never
// spends the grant: call RecordDiagnosedFixSent once the kick is delivered.
func (s *Store) DiagnosedFixDue(repo string, number int) (AgentNote, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	if e == nil || e.DiagnosedFix == nil || e.DiagnosedFixSent {
		return AgentNote{}, false
	}
	if !e.Escalated || !e.RaisedHere || e.ReporterTrustReason != "" || e.AwaitingDecision {
		return AgentNote{}, false
	}
	return *e.DiagnosedFix, true
}

// RecordDiagnosedFixSent spends the escalated PR's one extra fix dispatch.
func (s *Store) RecordDiagnosedFixSent(repo string, number int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	if e == nil {
		return
	}
	e.DiagnosedFixSent = true
	e.DiagnosedFix = nil
	e.UpdatedAt = s.now()
	s.saveLocked()
}

// clearDiagnosedFix forgets a diagnosis and its grant when the PR leaves
// the escalation it was granted under.
func clearDiagnosedFix(e *Entry) {
	e.DiagnosedFix = nil
	e.DiagnosedFixSent = false
}
