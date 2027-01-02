package github

import (
	"testing"

	"github.com/hivecommons/hive/pkg/prgate"
)

// Red team S01: the PR-contents gate compares the hive's verdict with the
// checks the workflow recorded. Only the exact workflow check names may count.
// A look-alike name, in particular the hive's own shadow context, must never be
// read as the workflow's check, or a status any writer can post could satisfy
// the comparison.
func TestRedTeamPRGateCheckNameIsExact(t *testing.T) {
	for _, name := range []string{prgate.ContextVerify, prgate.ContextPRType, prgate.ContextPRIssue} {
		if name == "" {
			t.Fatal("a gate context constant is empty; the empty name would match")
		}
		if !IsPRGateCheckName(name) {
			t.Errorf("IsPRGateCheckName(%q) = false, want true", name)
		}
	}

	rejected := []string{
		"",
		prgate.ContextVerifyShadow,
		prgate.ContextVerify + " ",
		" " + prgate.ContextVerify,
		"Verify PR Contents",
		prgate.ContextVerify + " (fork)",
		prgate.ContextPRType + "-x",
		prgate.ContextPRIssue + "\u200b",
	}
	for _, name := range rejected {
		if IsPRGateCheckName(name) {
			t.Errorf("IsPRGateCheckName(%q) = true, want false", name)
		}
	}
}
