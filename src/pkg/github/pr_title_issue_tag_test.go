package github

import (
	"regexp"
	"testing"
)

// prIssueGateTagRE is the pattern the hive's own PR Issue gate fails a title
// on (issueTagInStr in src/pkg/prgate/verdict.go).
var prIssueGateTagRE = regexp.MustCompile(`#[0-9]+\b`)

// The first six titles are taken from the hive-authored PRs the hive's own PR
// Issue status held at stage 070 on 2026-12-22 (hivecommons/hive#26247).
func TestStripPRTitleIssueTags_IncidentTitlesPassThePRIssueGate(t *testing.T) {
	cases := []struct{ input, want string }{
		{
			input: "🌱 shell gate: lint ratchet and wired-or-declared inventory over production shell scripts (#26040)",
			want:  "🌱 shell gate: lint ratchet and wired-or-declared inventory over production shell scripts",
		},
		{
			input: "🐛 fix: log startrec heartbeat persist failures instead of discarding them (#26098)",
			want:  "🐛 fix: log startrec heartbeat persist failures instead of discarding them",
		},
		{
			input: "✨ hub: spoke charters reach the fleet view, with a hub override (#26148)",
			want:  "✨ hub: spoke charters reach the fleet view, with a hub override",
		},
		{
			input: "📖 docs: record declined disposition of v7 containment guardrails RFC #12815 in roadmap",
			want:  "📖 docs: record declined disposition of v7 containment guardrails RFC 12815 in roadmap",
		},
		{
			input: "📖 re-open scale-envelope stewardship: large-board evidence recorded, decisions tracked on #26159",
			want:  "📖 re-open scale-envelope stewardship: large-board evidence recorded, decisions tracked on 26159",
		},
		{
			input: "📖 roadmap: link constellation follow-ups tracker for remaining RFC #5691 slices",
			want:  "📖 roadmap: link constellation follow-ups tracker for remaining RFC 5691 slices",
		},
		{
			input: "⚠️ feat!: drop v1 (#1, #2)",
			want:  "⚠️ feat!: drop v1",
		},
	}
	for _, tc := range cases {
		got := StripPRTitleIssueTags(tc.input)
		if got != tc.want {
			t.Errorf("StripPRTitleIssueTags(%q) = %q, want %q", tc.input, got, tc.want)
		}
		if prIssueGateTagRE.MatchString(got) {
			t.Errorf("StripPRTitleIssueTags(%q) = %q still has an issue tag the PR Issue gate fails", tc.input, got)
		}
	}
}

// Titles outside the emoji convention, and titles with no issue tag, are
// returned unchanged: other repositories keep their own title convention.
func TestStripPRTitleIssueTags_LeavesOtherTitlesAlone(t *testing.T) {
	cases := []string{
		"fix(ci): retry GHCR (#12)",
		"ci: probe the shortcut redirect destinations in the live availability check (#487)",
		"🐛 fix: polkit defaults",
		"📖 docs: explain exit 77",
		"🌱 chore: keep #hashtag",
		"",
	}
	for _, input := range cases {
		if got := StripPRTitleIssueTags(input); got != input {
			t.Errorf("StripPRTitleIssueTags(%q) = %q, want it unchanged", input, got)
		}
	}
}
