package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#20678: every agent that can push is told to keep per-PR
// session notes out of shared files and never to delete another session's
// notes; an agent that cannot push is not told how to commit at all.
func TestGHAuthCarriesSessionNotesRulesForPushers(t *testing.T) {
	full := modeKickScheduler(t, "ISSUES_AND_PRS", 4).ghAuthInstructionsFor("scanner")
	for _, want := range []string{stagelabels.SessionNotesRule, stagelabels.SessionNotesRebaseRule} {
		if !strings.Contains(full, want) {
			t.Errorf("pushing agent's ${GH_AUTH} missing session-notes rule %q", want)
		}
	}
	noPush := modeKickScheduler(t, "ISSUES_ONLY", 4).ghAuthInstructionsFor("scanner")
	if strings.Contains(noPush, stagelabels.SessionNotesRule) {
		t.Errorf("an agent that cannot push must not get commit guidance:\n%s", noPush)
	}
}

func TestRebaseResolveKeepsOtherSessionsNotes(t *testing.T) {
	for _, trusted := range []bool{false, true} {
		got := rebaseResolveInstructions("v5", 1, 2, trusted)
		if !strings.Contains(got, stagelabels.SessionNotesRebaseRule) {
			t.Errorf("rebase-resolve (trusted=%v) missing the session-notes rule: %s", trusted, got)
		}
	}
}
