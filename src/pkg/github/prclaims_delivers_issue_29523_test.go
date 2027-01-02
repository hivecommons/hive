package github

import (
	"testing"
)

// ── #29523 §5: "Delivers issue" is a closing claim, not a dead link ──────────
//
// vexa#161's merged PR body said "Delivers issue: <url>" instead of a closing
// keyword. GitHub does not auto-close on the idiom, and the claim grammar did
// not know it, so the issue the PR delivered stayed open and was closed by
// hand — the sixth instance of the family. These tests fail on the parent
// commit: the URL form matched nothing at all (URLs are stripped before the
// closing keyword runs), and the bare-reference form matched no keyword.

func TestParseClaimedIssuesDeliversIssue(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []ClaimedRef
	}{
		{
			name: "the vexa#161 form",
			text: "Delivers issue: https://github.com/vexa/vexa/issues/161",
			want: []ClaimedRef{{Repo: "vexa/vexa", Issue: 161}},
		},
		{
			name: "colon-less URL form",
			text: "Delivers issue https://github.com/vexa/vexa/issues/161",
			want: []ClaimedRef{{Repo: "vexa/vexa", Issue: 161}},
		},
		{
			name: "inflected and articled",
			text: "Delivered an issue: https://forge.example.com/vexa/vexa/issues/161",
			want: []ClaimedRef{{Repo: "vexa/vexa", Issue: 161}},
		},
		{
			name: "bare reference form",
			text: "Delivers issue: #161",
			want: []ClaimedRef{{Repo: "documentation", Issue: 161}},
		},
		{
			name: "bare reference without colon",
			text: "Delivers issue #161",
			want: []ClaimedRef{{Repo: "documentation", Issue: 161}},
		},
		{
			name: "cross-repo bare reference",
			text: "Delivers issue: vexa/vexa#161",
			want: []ClaimedRef{{Repo: "vexa/vexa", Issue: 161}},
		},
		{
			name: "a PR link is not an issue link",
			text: "Delivers issue: https://github.com/vexa/vexa/pull/161",
			want: nil,
		},
		{
			name: "an unattached issue URL is not a claim",
			text: "See https://github.com/vexa/vexa/issues/161 for background.",
			want: nil,
		},
		{
			name: "a title-shaped deliver phrase is not a claim",
			text: "Delivers issue tracker overhaul (#123)",
			want: nil,
		},
		{
			name: "prose between the idiom and the reference blocks the claim",
			text: "Delivers the dashboard for issue #123",
			want: nil,
		},
		{
			name: "the idiom quoted in a code span is an example, not a claim",
			text: "Agents must write `Delivers issue: https://github.com/vexa/vexa/issues/161` nowhere.",
			want: nil,
		},
		{
			name: "the idiom quoted in a fence is an example, not a claim",
			text: "```\nDelivers issue: https://github.com/vexa/vexa/issues/161\n```",
			want: nil,
		},
		{
			name: "deliver about something else is not a claim",
			text: "Delivers the report to the dashboard. #161 is unrelated.",
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseClaimedIssues(tt.text, "documentation")
			if len(got) != len(tt.want) {
				t.Fatalf("ParseClaimedIssues(%q) = %+v, want %+v", tt.text, got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("claim[%d] = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

// TestFindClosingKeywordReferenceDeliversIssue pins the close-propagation
// decision: a PR whose body carries the idiom claims the issue it names, in
// the issue's own repository and only there.
func TestFindClosingKeywordReferenceDeliversIssue(t *testing.T) {
	const body = "Delivers issue: https://github.com/vexa/vexa/issues/161"
	if _, ok := FindClosingKeywordReference(body, "vexa/vexa", "vexa/vexa", 161); !ok {
		t.Errorf("FindClosingKeywordReference(delivers-issue URL) = false, want true")
	}
	if _, ok := FindClosingKeywordReference(body, "vexa/vexa", "other/repo", 161); ok {
		t.Errorf("FindClosingKeywordReference(delivers-issue URL, other repo) = true, want false")
	}
	if _, ok := FindClosingKeywordReference(body, "vexa/vexa", "vexa/vexa", 162); ok {
		t.Errorf("FindClosingKeywordReference(delivers-issue URL, other number) = true, want false")
	}
}

// TestCloseOnMergePRClaimsDeliversIssue exercises the merged-PR close path the
// idiom leaked through: closeOnMergePRClaimsIssue is what decides a merged PR
// closes the issue it delivered. The branch carries no issue number so the
// branch-name claim path cannot answer for the grammar.
func TestCloseOnMergePRClaimsDeliversIssue(t *testing.T) {
	pr := testPR(9, "vexa-agent", "Delivers issue: https://github.com/vexa/vexa/issues/161",
		"Implemented the requested change.", "vexa/delivers-change")
	if !closeOnMergePRClaimsIssue(pr, "vexa/vexa", "vexa/vexa", 161) {
		t.Errorf("closeOnMergePRClaimsIssue(delivers-issue PR) = false, want true")
	}
	if closeOnMergePRClaimsIssue(pr, "vexa/vexa", "vexa/vexa", 162) {
		t.Errorf("closeOnMergePRClaimsIssue(delivers-issue PR, other issue) = true, want false")
	}
}
