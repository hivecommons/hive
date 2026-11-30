package dashboard

import (
	"slices"
	"strings"
	"testing"
)

// hivecommons/hive#20678: the session criteria must not reward only one
// shared file that every PR appends to; the per-PR layout passes too, and the
// gap issue asks for it.
func TestACMMSessionCriteriaAcceptPerPRLayout(t *testing.T) {
	byID := map[string]ACMMCriterion{}
	for _, c := range universalCriteria {
		byID[c.ID] = c
	}
	for _, id := range []string{acmmSessionSummaryID, acmmSessionContinuityID} {
		c, ok := byID[id]
		if !ok {
			t.Fatalf("criterion %s missing", id)
		}
		if !slices.Contains(c.Patterns, ".claude/sessions/") {
			t.Errorf("%s patterns %v do not accept the per-PR .claude/sessions/ layout", id, c.Patterns)
		}
		if !slices.Contains(c.Patterns, ".claude/session-summary.md") {
			t.Errorf("%s dropped the existing session-summary.md pattern: %v", id, c.Patterns)
		}
	}
	if c := byID[acmmCorrectionCaptureID]; !slices.Contains(c.Patterns, ".claude/memory/") {
		t.Errorf("%s must accept any file under .claude/memory/: %v", acmmCorrectionCaptureID, c.Patterns)
	}
}

func TestACMMSessionGapIssueAsksForPerPRNotes(t *testing.T) {
	for _, c := range universalCriteria {
		_, body := acmmIssueContent(&c)
		perPR := strings.Contains(body, ".claude/sessions/<pr-number>.md")
		switch c.ID {
		case acmmSessionSummaryID, acmmSessionContinuityID, acmmCorrectionCaptureID:
			if !perPR || !strings.Contains(body, "rather than appending an entry per PR to one shared file") {
				t.Errorf("%s gap issue does not ask for per-PR notes:\n%s", c.ID, body)
			}
		default:
			if perPR {
				t.Errorf("%s gap issue carries the session-notes guidance it does not need", c.ID)
			}
		}
	}
}
