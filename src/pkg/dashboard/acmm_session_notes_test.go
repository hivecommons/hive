package dashboard

import (
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/issueshape"
	"github.com/hivecommons/hive/pkg/stagelabels"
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
	// The example path in each gap issue must itself satisfy that criterion,
	// or an agent following it literally leaves the gap open.
	examples := map[string]string{
		acmmSessionSummaryID:    ".claude/sessions/fix-login-timeout.md",
		acmmSessionContinuityID: ".claude/sessions/fix-login-timeout.md",
		acmmCorrectionCaptureID: ".claude/memory/corrections/fix-login-timeout.md",
	}
	for _, c := range universalCriteria {
		_, body := acmmIssueContent(&c)
		perPR := strings.Contains(body, "rather than appending an entry per PR to one shared file")
		example, want := examples[c.ID]
		if !want {
			if perPR {
				t.Errorf("%s gap issue carries the session-notes guidance it does not need", c.ID)
			}
			continue
		}
		if !perPR || !strings.Contains(body, "`"+example+"`") {
			t.Errorf("%s gap issue does not ask for per-PR notes at %s:\n%s", c.ID, example, body)
		}
		matched := false
		for _, p := range c.Patterns {
			if strings.HasSuffix(p, "/") && strings.HasPrefix(example, p) {
				matched = true
			}
		}
		if !matched {
			t.Errorf("%s example %s satisfies none of its patterns %v", c.ID, example, c.Patterns)
		}
	}
}

// hivecommons/hive#22269: CreateIssue refuses a body that still carries an
// angle-bracket template placeholder, so every ACMM gap issue body the
// dashboard builds must pass that guard, or "Open Issue" fails for it.
func TestACMMGapIssueBodiesPassPlaceholderGuard(t *testing.T) {
	for _, c := range universalCriteria {
		title, body := acmmIssueContent(&c)
		if span, ok := issueshape.UnsubstitutedTemplatePlaceholder(body); ok {
			t.Errorf("%s gap issue body carries placeholder %q that CreateIssue refuses", c.ID, span)
		}
		if span, ok := issueshape.UnsubstitutedTemplatePlaceholder(title); ok {
			t.Errorf("%s gap issue title carries placeholder %q that CreateIssue refuses", c.ID, span)
		}
	}
}

// The contributor-relay task prompt pushes into the same target repositories,
// so it carries the session-notes rules too.
func TestContributeTaskPromptCarriesSessionNotesRules(t *testing.T) {
	prompt := buildTaskPromptBody("acme/saiku", "acme/saiku#2569", "a title", "", "")
	for _, want := range []string{stagelabels.SessionNotesRule, stagelabels.SessionNotesRebaseRule} {
		if !strings.Contains(prompt, want) {
			t.Errorf("contributor task prompt missing %q", want)
		}
	}
}
