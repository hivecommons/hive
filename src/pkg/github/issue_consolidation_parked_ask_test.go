package github

import (
	"context"
	"strings"
	"testing"
)

// parkedAskRequest is the request every test in this file files: a
// ci-maintainer decision park about one file.
func parkedAskRequest() IssueRequest {
	return IssueRequest{
		Repo: "o/r", Agent: "ci-maintainer", NeedsDecision: true,
		Title: "[ci-maintainer] Merge helper fails every run because one approved change edits a deploy file",
		Body:  "Scheduled merge-helper runs on main fail: the helper's token may not write `deploy/merge-helper.yaml`. A maintainer merges the change by hand.",
	}
}

// runParkedAsk serves one open issue, files req through the watcher once and
// returns what the mock GitHub saw.
func runParkedAsk(t *testing.T, twin openTwin, req IssueRequest) *consolidationMock {
	t.Helper()
	m := &consolidationMock{}
	srv := consolidationMockServer(t, []openTwin{twin}, m)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.appBotLogin = testBot
	c.SetAgentIssueDecisionPolicy("escalate")
	if _, err := WriteIssueRequest(withIssueDir(t), req); err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())
	return m
}

// One decision, one owner ask: a lane that parks a failure on a maintainer
// must not file the same ask again while its earlier park over the same file
// is still open. projectbluefin/server got five such issues for one failing
// scheduled workflow (#766, #800, #826, #861, #873), because a parked issue
// never took the file-set fold. The repeated ask is folded into the parked
// issue as a comment.
func TestIssueRequestWatcher_ParkedAskFoldsIntoOwnLaneParkedTwin(t *testing.T) {
	m := runParkedAsk(t, openTwin{
		number: 800, author: testBot,
		labels: []string{"agent/ci-maintainer", "ci", NeedsDecisionStageLabel},
		title:  "[ci-maintainer] Scheduled merge bot fails on an approved change that edits a deploy file",
		body:   "The scheduled merge bot fails on every run: its token may not write `deploy/merge-helper.yaml`.",
	}, parkedAskRequest())

	if m.created != 0 {
		t.Fatalf("created %d issue(s), want 0: the repeated ask belongs on parked issue #800", m.created)
	}
	if len(m.commentedOn) != 1 || m.commentedOn[0] != 800 {
		t.Fatalf("comments posted on %v, want exactly one on #800", m.commentedOn)
	}
	if !strings.Contains(m.commentBodies[0], "Merge helper fails every run") {
		t.Errorf("the comment on #800 does not carry the new ask's title:\n%s", m.commentBodies[0])
	}
}

// The fold above is narrow. Every case here must still file a new issue and
// leave issue #800 without a comment.
func TestIssueRequestWatcher_ParkedAskStillFilesWhenTheTwinDiffers(t *testing.T) {
	sameFile := "The scheduled merge bot fails on every run: its token may not write `deploy/merge-helper.yaml`."
	plain := parkedAskRequest()
	plain.NeedsDecision = false
	plain.Body = "Scheduled merge-helper runs on main fail on `deploy/merge-helper.yaml`; the retry loop never backs off."
	cases := []struct {
		name string
		twin openTwin
		req  IssueRequest
	}{
		{
			name: "the request is not a decision park",
			twin: openTwin{number: 800, author: testBot, labels: []string{"agent/ci-maintainer", NeedsDecisionStageLabel}, title: "[ci-maintainer] Scheduled merge bot fails", body: sameFile},
			req:  plain,
		},
		{
			name: "the parked twin belongs to another lane",
			twin: openTwin{number: 800, author: testBot, labels: []string{"agent/outreach", NeedsDecisionStageLabel}, title: "[outreach] Scheduled merge bot fails", body: sameFile},
			req:  parkedAskRequest(),
		},
		{
			name: "the parked twin cites one more file",
			twin: openTwin{number: 800, author: testBot, labels: []string{"agent/ci-maintainer", NeedsDecisionStageLabel}, title: "[ci-maintainer] Scheduled merge bot fails", body: sameFile + " See also `docs/merge-queue.md`."},
			req:  parkedAskRequest(),
		},
		{
			name: "a person filed the parked twin",
			twin: openTwin{number: 800, author: "alice", labels: []string{"agent/ci-maintainer", NeedsDecisionStageLabel}, title: "Scheduled merge bot fails", body: sameFile},
			req:  parkedAskRequest(),
		},
		{
			name: "a pull request covers the parked twin",
			twin: openTwin{number: 800, author: testBot, labels: []string{"agent/ci-maintainer", NeedsDecisionStageLabel, CoveredByPRLabel}, title: "[ci-maintainer] Scheduled merge bot fails", body: sameFile},
			req:  parkedAskRequest(),
		},
		{
			name: "someone claimed the parked twin",
			twin: openTwin{number: 800, author: testBot, labels: []string{"agent/ci-maintainer", NeedsDecisionStageLabel, "hive/claimed-by-scanner-2"}, title: "[ci-maintainer] Scheduled merge bot fails", body: sameFile},
			req:  parkedAskRequest(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := runParkedAsk(t, tc.twin, tc.req)
			if m.created != 1 {
				t.Fatalf("created %d issue(s), want 1: this twin must not take the fold", m.created)
			}
			for _, n := range m.commentedOn {
				if n == 800 {
					t.Fatalf("a comment was posted on #800, want none (comments on %v)", m.commentedOn)
				}
			}
		})
	}
}
