package stageengine

import "testing"

// A partial cover has two spellings: with the pull request's number once that
// pull request has a stage, and without it before. Both are partial
// (hivecommons/hive#27225).
func TestReasonIsPartialCover(t *testing.T) {
	cases := []struct {
		reason string
		want   bool
	}{
		{"open PR addresses part of it (references it without a closing keyword)", true},
		{"open PR #317 addresses part of it (references it without a closing keyword; PR at 050-review-pending)", true},
		{"open PR #317 addresses part of it (references it without a closing keyword; PR at 050-review-pending); waiting on 1 open child issue(s)", true},
		{"open PR covers it", false},
		{"open PR #317 covers it (PR at 060-reviewed)", false},
		{"open PR #no-number addresses part of it", false},
		{"never-merge PR #197 references it (a draft or a never-merge marker); the issue is still workable", false},
		{"", false},
	}
	for _, c := range cases {
		if got := ReasonIsPartialCover(c.reason); got != c.want {
			t.Errorf("ReasonIsPartialCover(%q) = %v, want %v", c.reason, got, c.want)
		}
	}
}
