package github

import (
	"context"
	"strings"
	"testing"
)

// A `/hive decision` that says there is no agent work records the decision
// but keeps the issue open and out of the contributor queue: no
// `approved-direction`, no un-park, and `needs-human` holds it for a person
// (hivecommons/hive#21746).
func TestSweepIssueUnparkNoAgentWorkDecisionStaysParked(t *testing.T) {
	for i, body := range []string{
		"/hive decision No agent work on this RFC. Leave this issue open for the owner to close.",
		"/hive decision no-work the owner closes this RFC",
		"Decision: not agent work, a person handles this.",
	} {
		number := 60 + i
		issue := parkedIssue(number, humanComment(int64(600+i), "maintainer", body))
		issue.Labels = []wireLabel{{Name: "needs-decision"}}
		server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
		c := newTestClient(t, server, "org", []string{"repo"})

		result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
		if err != nil {
			t.Fatalf("%q: sweep: %v", body, err)
		}
		if len(result.Unparked) != 0 {
			t.Fatalf("%q: a no-agent-work decision must not un-park, got %+v", body, result.Unparked)
		}
		if labelPresent(rec.added[number], HumanAckLabel) {
			t.Fatalf("%q: %s must not be applied, added %v", body, HumanAckLabel, rec.added[number])
		}
		if !labelPresent(rec.added[number], issueNeedsHumanLabel) {
			t.Fatalf("%q: expected %s to hold the issue, added %v", body, issueNeedsHumanLabel, rec.added[number])
		}
		if len(rec.patched[number]) != 0 {
			t.Fatalf("%q: the issue must stay open, patched %v", body, rec.patched[number])
		}
		joined := strings.Join(rec.posted[number], "\n")
		if !strings.Contains(joined, "no agent work") {
			t.Fatalf("%q: expected a no-agent-work reply, got %v", body, rec.posted[number])
		}
	}
}

// An ordinary decision still un-parks: the no-work reading needs the words.
func TestUnparkCommandNoAgentWork(t *testing.T) {
	cases := map[string]bool{
		"/hive decision no-work owner closes it":            true,
		"/hive decision No agent work on this RFC.":         true,
		"/hive decision not agent work":                     true,
		"/hive decision keep 10 stable tags":                false,
		"/hive decision option A, no work on the docs side": false,
	}
	for body, want := range cases {
		cmd, ok := parseUnparkCommand(body)
		if !ok {
			t.Fatalf("%q did not parse", body)
		}
		if got := cmd.NoAgentWork(); got != want {
			t.Fatalf("%q: NoAgentWork() = %v, want %v", body, got, want)
		}
	}
}
