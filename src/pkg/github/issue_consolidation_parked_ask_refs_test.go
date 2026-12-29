package github

import (
	"strings"
	"testing"
)

// stoppedChecksAsk is a scanner decision park that cites no file, only the
// pull requests the problem holds up.
func stoppedChecksAsk() IssueRequest {
	return IssueRequest{
		Repo: "o/r", Agent: "scanner", NeedsDecision: true,
		Title: "[scanner] Automated checks have stopped starting on this project",
		Body:  "No workflow run was created since midnight. #953 and #954 have no test results. Open the Actions tab and look for a banner.",
	}
}

const stoppedChecksTwinBody = "The newest workflow run is from 00:12. #953 (opened 00:49) and #954 (opened 03:15) have zero check runs. Two runs on #951 are still queued."

// Danathar/tududi got four parked issues in three hours for one outage (#955,
// #957, #964, #965). None cited a file, so the exact file-set fold of #26428
// never applied. A repeated ask that shares two item references with its own
// lane's parked issue is added to that issue as a comment.
func TestIssueRequestWatcher_ParkedAskWithoutFilesFoldsOnSharedRefs(t *testing.T) {
	m := runParkedAsk(t, openTwin{
		number: 955, author: testBot,
		labels: []string{"agent/scanner", NeedsDecisionStageLabel},
		title:  "[scanner] Automated tests have stopped starting on new pull requests",
		body:   stoppedChecksTwinBody,
	}, stoppedChecksAsk())

	if m.created != 0 {
		t.Fatalf("created %d issue(s), want 0: the repeated ask belongs on parked issue #955", m.created)
	}
	if len(m.commentedOn) != 1 || m.commentedOn[0] != 955 {
		t.Fatalf("comments posted on %v, want exactly one on #955", m.commentedOn)
	}
	for _, want := range []string{"Automated checks have stopped starting", "o/r#953, o/r#954"} {
		if !strings.Contains(m.commentBodies[0], want) {
			t.Errorf("the comment on #955 does not contain %q:\n%s", want, m.commentBodies[0])
		}
	}
}

// The fold above is narrow. Every case here must still file a new issue and
// leave issue #955 without a comment.
func TestIssueRequestWatcher_ParkedAskWithoutFilesStillFilesWhenTheTwinDiffers(t *testing.T) {
	const title = "[scanner] Automated tests have stopped starting on new pull requests"
	parked := []string{"agent/scanner", NeedsDecisionStageLabel}
	plain := stoppedChecksAsk()
	plain.NeedsDecision = false
	withFile := stoppedChecksAsk()
	withFile.Body += " The trigger is in `deploy/ci.yaml`."
	cases := []struct {
		name string
		twin openTwin
		req  IssueRequest
	}{
		{"only one shared reference", openTwin{number: 955, author: testBot, labels: parked, title: title, body: "#953 has zero check runs; #951 is queued."}, stoppedChecksAsk()},
		{"same numbers in another repository", openTwin{number: 955, author: testBot, labels: parked, title: title, body: "o/other#953 and o/other#954 have zero check runs."}, stoppedChecksAsk()},
		{"the request is not a decision park", openTwin{number: 955, author: testBot, labels: parked, title: title, body: stoppedChecksTwinBody}, plain},
		{"the request cites a file", openTwin{number: 955, author: testBot, labels: parked, title: title, body: stoppedChecksTwinBody}, withFile},
		{"the twin cites a file", openTwin{number: 955, author: testBot, labels: parked, title: title, body: stoppedChecksTwinBody + " See `deploy/ci.yaml`."}, stoppedChecksAsk()},
		{"the twin belongs to another lane", openTwin{number: 955, author: testBot, labels: []string{"agent/outreach", NeedsDecisionStageLabel}, title: title, body: stoppedChecksTwinBody}, stoppedChecksAsk()},
		{"a person filed the twin", openTwin{number: 955, author: "alice", labels: parked, title: title, body: stoppedChecksTwinBody}, stoppedChecksAsk()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := runParkedAsk(t, tc.twin, tc.req)
			if m.created != 1 {
				t.Fatalf("created %d issue(s), want 1: this twin must not take the fold", m.created)
			}
			for _, n := range m.commentedOn {
				if n == 955 {
					t.Fatalf("a comment was posted on #955, want none (comments on %v)", m.commentedOn)
				}
			}
		})
	}
}
