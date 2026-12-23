package stageengine

import "testing"

// ReasonCoveringPR is how a dashboard row riding its covering PR finds that
// PR in the recorded reason, so the issue can report the PR as its blocker
// rather than a second human gate.
func TestReasonCoveringPR(t *testing.T) {
	cases := []struct {
		reason string
		want   int
	}{
		{"open PR #15090 covers it (PR at 060-reviewed)", 15090},
		{"open PR #7 covers it (PR at 085-needs-decision)", 7},
		{"open PR #99 addresses part of it (references it without a closing keyword; PR at 050-review-pending)", 99},
		{"open PR covers it", 0},
		// hivecommons/hive#25907: the never-merge reason names its PR but is
		// not a cover, so no row may ride it as a blocker.
		{"never-merge PR #197 references it (a draft or a never-merge marker); the issue is still workable", 0},
		{"parked on a person: stage/045-needs-decision", 0},
		{"", 0},
		{"open PR #0 covers it", 0},
		{"open PR #no-number covers it", 0},
	}
	for _, c := range cases {
		if got := ReasonCoveringPR(c.reason); got != c.want {
			t.Errorf("ReasonCoveringPR(%q) = %d, want %d", c.reason, got, c.want)
		}
	}
}
