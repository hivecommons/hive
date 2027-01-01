package stagelabels

import "strings"

// Reading the current stage off a label set: the migration-safe
// comparisons (CarriesStageAtLeast, IssueCoveredByPR), the retired
// spellings (Renames) and Current itself, which reconciles a built-in
// stage against a workflow-declared number band (200–299).

// CarriesStageAtLeast reports whether labels carry a current stage label at
// or past min. It is the migration-safe replacement for "has the
// covered-by-PR label": a PR-covered issue carries 040 (or, from an older
// build, a PR stage past it that Enforce clamps back on its next pass).
func CarriesStageAtLeast(labels []string, min Stage) bool {
	cur := Current(labels)
	return cur != None && (!IsWorkflowStageNumber(cur.Number()) || IsWorkflowStageNumber(min.Number())) && !cur.Before(min)
}

// CoversIssue reports whether s, read off an ISSUE, says an open PR covers
// it: 040 covered-by-pr itself, or a PR-only stage an older build mirrored
// onto the issue (Enforce clamps it back to 040 on its next pass). It is
// For(IssueItem) == CoveredByPR, so the parking stages drop out by identity,
// not by number: 045 is the issue's own park, and 085 asked of an issue
// clamps to 045. A number test (>= 040) cannot tell them apart, and called
// every parked issue covered.
func (s Stage) CoversIssue() bool {
	return s.For(IssueItem) == CoveredByPR
}

// IssueCoveredByPR reports whether any label in labels is a stage (current
// spelling or a Renames entry) that CoversIssue. Each label is read on its
// own, so an issue carrying 040 next to a stale park label mid-migration
// still reads as covered. Labels are normalized (lowercased and trimmed)
// before matching, consistent with Current.
func IssueCoveredByPR(labels []string) bool {
	for _, l := range labels {
		if Current([]string{l}).CoversIssue() {
			return true
		}
	}
	return false
}

// Owned reports whether label belongs to a hive-owned family this package
// reconciles (including the retired labels it replaces). Labels are normalized
// (lowercased and trimmed) before matching, so owned-ness is case-insensitive.
func Owned(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	return strings.HasPrefix(l, Prefix) || strings.HasPrefix(l, RolePrefix) || strings.HasPrefix(l, AuthorPrefix) || IsLegacy(l)
}

// Renames maps retired stage label spellings to their current name. The
// reconciler renames the GitHub label in place (one PATCH per repo) so every
// item carrying the old name keeps its stage through the upgrade, and
// Current reads the old spelling as the new stage until then. Keys are
// normalized (lowercased) for case-insensitive matching.
var Renames = map[string]Stage{
	"stage/090-needs-human": ReadyForHumanMerge,
	// #12713 briefly renamed 072 to `stage/072-needs-author`; that spelling
	// was withdrawn when 071 took the "needs author" meaning for human PRs.
	"stage/072-needs-author": ReturnedToContributor,
}

// Current returns the stage a label set carries, or None. A `stage/NNN-*`
// label is read by its number (StageOfLabel), so a workflow model's own
// slug in a built-in number band carries that stage (#19611). A built-in
// stage takes precedence over a workflow stage during reconciliation.
// Within either group, the furthest along wins. Labels are normalized
// (lowercased and trimmed) before matching, so Current and IssueCoveredByPR
// agree on case handling.
func Current(labels []string) Stage {
	builtin, workflow := None, None
	for _, l := range labels {
		s, ok := StageOfLabel(l)
		if !ok {
			continue
		}
		if IsWorkflowStageNumber(s.Number()) {
			if workflow.Before(s) {
				workflow = s
			}
		} else if builtin.Before(s) {
			builtin = s
		}
	}
	if builtin != None {
		return builtin
	}
	return workflow
}
