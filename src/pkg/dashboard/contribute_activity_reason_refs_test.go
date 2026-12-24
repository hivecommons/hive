package dashboard

import "testing"

// A no-PR run's reason on the Live activity feed keeps a reference to an issue
// or pull request in the task's own repository as "#N". Before, the feed scrub
// turned the link into the literal "[link]" and "owner/repo#N" into
// "[project]#N", so "already covered by [link]" named nothing.
func TestCompletedActivityReasonKeepsOwnRepoRefs(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	hub := s.contributeHub
	const task = "issue acme/widgets#1: fix the widget"
	cases := []struct{ name, reason, task, want string }{
		{"pull request link in the task's repository", "already covered by https://github.com/acme/widgets/pull/42", task, "already covered by #42"},
		{"owner/repo#N in the task's repository", "already covered by acme/widgets#42", task, "already covered by #42"},
		{"two links, a pull request and an issue", "https://github.com/acme/widgets/pull/42 and https://github.com/acme/widgets/issues/43", task, "#42 and #43"},
		{"repository name in another letter case", "already covered by https://github.com/Acme/Widgets/pull/42", task, "already covered by #42"},
		{"a token next to the link is still redacted", "token=abc123 and https://github.com/acme/widgets/pull/42", task, "token=[redacted] and #42"},
		{"link to another repository stays hidden", "waiting on https://github.com/other/repo/pull/7", task, "waiting on [link]"},
		{"owner/repo#N of another repository stays hidden", "waiting on other/repo#7", task, "waiting on [project]#7"},
		{"a repository whose name only starts the same stays hidden", "https://github.com/acme/widgets-extra/pull/42", task, "[link]"},
		{"a task that names no repository hides every link", "already covered by https://github.com/acme/widgets/pull/42", "ct-1798049240", "already covered by [link]"},
		{"a plain #N is unchanged", "already covered by my open #41; bob's #42 also touches it", task, "already covered by my open #41; bob's #42 also touches it"},
	}
	for _, tc := range cases {
		hub.addCompletedActivity("", completionVerdictNoWorkNeeded, tc.reason, 0, "reason-refs-user", "", "claude", "m", "", "", tc.task)
		all := hub.RecentActivity()
		if got := all[len(all)-1].Reason; got != tc.want {
			t.Errorf("%s: feed reason = %q, want %q", tc.name, got, tc.want)
		}
	}
}
