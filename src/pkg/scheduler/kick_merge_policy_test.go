package scheduler

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The Danathar/goodreads-mcp#488 case: the scanner recommended re-adding
// .claude/** to human_merge_paths because it could not see the repo's merge
// policy or that the owner had removed those paths on purpose. A kick for a
// repo now carries the effective values and who last changed each one.
func TestKickMergePolicy_ShowsEffectivePolicyAndChangeHistory(t *testing.T) {
	s := kickLayoutScheduler(t)
	s.cfg.AutoMerge.HumanMergePaths = map[string][]string{
		"test-org/console": {".claude/settings.json", ".claude/hooks/**"},
		"test-org/other":   {"secret/other-repo/**"},
	}
	s.cfg.AutoMerge.HumanMergePinOnly = map[string]config.PinOnlyException{
		"test-org/console": {
			Enabled:        true,
			Paths:          []string{".github/workflows/**"},
			Kinds:          []string{"action-sha"},
			TrustedAuthors: []string{"dependabot[bot]"},
		},
	}
	s.cfg.AutoMerge.RequiredChecks = []string{"build", "unit-tests"}

	changed := time.Date(2026, 11, 23, 14, 5, 0, 0, time.UTC)
	saved := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	s.SetMergePolicyHistoryLookup(func() MergePolicyHistory {
		var h MergePolicyHistory
		h.Record(MergePolicyHumanMergePaths, "Test-Org/Console", changed, "Repo Owner")
		h.Record(MergePolicyHumanMergePaths, "test-org/console", changed.Add(-72*time.Hour), "someone-older")
		h.Record(MergePolicyRequiredChecks, MergePolicyHiveWide, changed.Add(-24*time.Hour), "ops-lead")
		h.Record(MergePolicyHumanMergePaths, "test-org/other", saved, "not-this-repo")
		h.LastSave = &MergePolicyChange{At: saved, By: "Repo Owner"}
		return h
	})

	msg := kickLayoutMessage(t, s, makeIssue("test-org/console", 488, "Agent audit trail check fails", "fast", 5, nil, false))

	section := mergePolicySectionOf(t, msg)
	for _, want := range []string{
		"test-org/console",
		".claude/settings.json",
		".claude/hooks/**",
		"human_merge_pin_only: on",
		".github/workflows/**",
		"action-sha",
		"dependabot[bot]",
		"required_checks: build, unit-tests",
		"last changed 2026-11-23T14:05:00Z by Repo Owner",
		"last changed 2026-11-22T14:05:00Z by ops-lead",
		"2026-11-30T09:00:00Z",
		"deliberate",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("merge policy section missing %q:\n%s", want, section)
		}
	}
	for _, unwanted := range []string{"someone-older", "secret/other-repo/**", "not-this-repo"} {
		if strings.Contains(section, unwanted) {
			t.Errorf("merge policy section must not carry %q:\n%s", unwanted, section)
		}
	}
}

func TestKickMergePolicy_NothingConfigured(t *testing.T) {
	s := kickLayoutScheduler(t)
	s.SetMergePolicyHistoryLookup(func() MergePolicyHistory { return MergePolicyHistory{} })

	section := mergePolicySectionOf(t, kickLayoutMessage(t, s, makeIssue("test-org/console", 7, "x", "fast", 5, nil, false)))
	for _, want := range []string{
		"test-org/console",
		"human_merge_paths: none",
		"human_merge_pin_only: off",
		"required_checks: not declared",
		"no recorded change",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("merge policy section missing %q:\n%s", want, section)
		}
	}
}

// Without a history lookup (unit tests, tools that build kicks offline) the
// seam stays out, so the kick layout and size budgets are unchanged.
func TestKickMergePolicy_NoLookupNoSection(t *testing.T) {
	s := kickLayoutScheduler(t)
	s.cfg.AutoMerge.HumanMergePaths = map[string][]string{"test-org/console": {"CODEOWNERS"}}
	msg := kickLayoutMessage(t, s, makeIssue("test-org/console", 7, "x", "fast", 5, nil, false))
	if strings.Contains(msg, mergePolicyKickHeader) {
		t.Fatalf("no lookup installed, yet the kick carries the merge policy section:\n%s", msg)
	}
}

// An email-like identity is never printed, even if a lookup hands one over:
// agents cite who changed a setting on public GitHub.
func TestKickMergePolicy_EmailIdentityRendersUnknown(t *testing.T) {
	s := kickLayoutScheduler(t)
	at := time.Date(2026, 11, 23, 14, 5, 0, 0, time.UTC)
	s.SetMergePolicyHistoryLookup(func() MergePolicyHistory {
		var h MergePolicyHistory
		h.Record(MergePolicyHumanMergePaths, "test-org/console", at, "ops@example.com")
		h.Record(MergePolicyHumanMergePinOnly, "test-org/console", at, "carol")
		h.LastSave = &MergePolicyChange{At: at, By: "ops@example.com"}
		return h
	})
	section := mergePolicySectionOf(t, kickLayoutMessage(t, s, makeIssue("test-org/console", 7, "x", "fast", 5, nil, false)))
	if strings.Contains(section, "@example.com") {
		t.Fatalf("merge policy section exposes an email:\n%s", section)
	}
	for _, want := range []string{"last changed 2026-11-23T14:05:00Z by unknown", "last changed 2026-11-23T14:05:00Z by carol"} {
		if !strings.Contains(section, want) {
			t.Errorf("merge policy section missing %q:\n%s", want, section)
		}
	}
}

func mergePolicySectionOf(t *testing.T, msg string) string {
	t.Helper()
	start := strings.Index(msg, mergePolicyKickHeader)
	if start < 0 {
		t.Fatalf("kick has no %q section:\n%s", mergePolicyKickHeader, msg)
	}
	section := msg[start:]
	if end := strings.Index(section, "\n\n"); end >= 0 {
		section = section[:end]
	}
	return section
}
