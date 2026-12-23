package github

import "testing"

// A repeated decision park stays one ask even when its wording reports a
// broken build (#26428): a second issue would be parked too.
func TestIssueRequestWatcher_ParkedBuildBreakAskFoldsIntoParkedTwin(t *testing.T) {
	req := parkedAskRequest()
	req.Body = "The image build fails on main: the token may not write `deploy/merge-helper.yaml`. A maintainer applies the change by hand."
	m := runParkedAsk(t, openTwin{
		number: 800, author: testBot,
		labels: []string{"agent/ci-maintainer", NeedsDecisionStageLabel},
		title:  "[ci-maintainer] Deploy file change needs a maintainer",
		body:   "The token may not write `deploy/merge-helper.yaml`.",
	}, req)

	if m.created != 0 {
		t.Fatalf("created %d issue(s), want 0: the repeated ask belongs on parked issue #800", m.created)
	}
	if len(m.commentedOn) != 1 || m.commentedOn[0] != 800 {
		t.Fatalf("comments posted on %v, want exactly one on #800", m.commentedOn)
	}
}
