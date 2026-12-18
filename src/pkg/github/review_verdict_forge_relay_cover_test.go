package github

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
)

// forgeVerdictRelayNow is the fixed clock every ServeRecordVerdict test runs
// at, so the response stamp can be asserted exactly.
var forgeVerdictRelayNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// erroringReviewedPRReader is a forge PR reader whose every read fails, as a
// forge that is down would.
type erroringReviewedPRReader struct {
	err   error
	reads int
}

func (f *erroringReviewedPRReader) ReviewedPR(context.Context, string, int) (ReviewedPR, error) {
	f.reads++
	return ReviewedPR{}, f.err
}

// forgeVerdictClient is a relay client built the way a forge-only hive builds
// it (NewReviewVerdictClient): no REST client, PR reads through reader, and
// "reviewer" as the hive's reviewer lane.
func forgeVerdictClient(reader ReviewedPRReader) *Client {
	c := NewReviewVerdictClient(reader, testLogger())
	c.reviewerAgent = func(agent string) bool { return agent == "reviewer" }
	return c
}

// forgeVerdictRequest is a well-formed record_verdict request for o/r#1 at
// headMoveH2.
func forgeVerdictRequest(t *testing.T, agent string) ReviewRequest {
	t.Helper()
	return ReviewRequest{Repo: "o/r", Number: 1, Event: ReviewEventRecordVerdict, Agent: agent,
		Report: validVerdictJSONWithHead(t, "o/r", 1, "correctness", "approve", headMoveH2)}
}

// allowAgent is a review authorizer that admits every request.
func allowAgent(string, int) error { return nil }

// withForgeVerdictReportDir points the default verdict report directory at a
// temp dir, as the relay passes "" for it.
func withForgeVerdictReportDir(t *testing.T) string {
	t.Helper()
	prev := review.DefaultReportDir
	review.DefaultReportDir = filepath.Join(t.TempDir(), "reports")
	t.Cleanup(func() { review.DefaultReportDir = prev })
	return review.DefaultReportDir
}

func assertRefused(t *testing.T, out RecordVerdictOutcome, suffix, wantErr string) {
	t.Helper()
	if out.Response.OK {
		t.Fatalf("response = %+v, want refused", out.Response)
	}
	if out.Suffix != suffix {
		t.Errorf("suffix = %q, want %q", out.Suffix, suffix)
	}
	if out.Retry {
		t.Errorf("a refusal must not be retried: %+v", out)
	}
	if !strings.Contains(out.Response.Error, wantErr) {
		t.Errorf("error = %q, want it to contain %q", out.Response.Error, wantErr)
	}
	if out.Response.Number != 1 {
		t.Errorf("number = %d, want 1", out.Response.Number)
	}
	if want := forgeVerdictRelayNow.Format(time.RFC3339); out.Response.At != want {
		t.Errorf("at = %q, want %q", out.Response.At, want)
	}
}

// A malformed request is settled .bad before any admission check runs, and
// before the forge is read.
func TestServeRecordVerdictRejectsMalformedRequests(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*ReviewRequest)
		wantErr string
	}{
		{"wrong event", func(r *ReviewRequest) { r.Event = "approve" }, "serves only record_verdict"},
		{"missing repo", func(r *ReviewRequest) { r.Repo = "  " }, "requires repo and number"},
		{"zero number", func(r *ReviewRequest) { r.Number = 0 }, "requires repo and number"},
		{"empty report", func(r *ReviewRequest) { r.Report = " " }, "requires a verdict report"},
		{"inline comments", func(r *ReviewRequest) {
			r.Comments = []ReviewInlineComment{{Path: "a.go", Line: 1, Body: "x"}}
		}, "inline comments are only valid"},
		{"invalid report", func(r *ReviewRequest) { r.Report = `{"verdict":"approve"}` }, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withVerdictDispatchState(t, review.DispatchState{})
			reportDir := withForgeVerdictReportDir(t)
			reader := &fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}}
			c := forgeVerdictClient(reader)
			req := forgeVerdictRequest(t, "reviewer")
			tc.mutate(&req)

			authzCalls := 0
			out := c.ServeRecordVerdict(context.Background(), req, 0, func(string, int) error { authzCalls++; return nil }, forgeVerdictRelayNow)

			if out.Response.OK || out.Suffix != ".bad" || out.Retry || out.Response.Error == "" {
				t.Fatalf("outcome = %+v, want a .bad refusal", out)
			}
			if tc.wantErr != "" && !strings.Contains(out.Response.Error, tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", out.Response.Error, tc.wantErr)
			}
			if authzCalls != 0 {
				t.Errorf("authorizer ran %d times on a malformed request", authzCalls)
			}
			if reader.reads != 0 {
				t.Errorf("forge read %d times on a malformed request", reader.reads)
			}
			if got := recordedReports(t, reportDir); len(got) != 0 {
				t.Errorf("malformed request recorded reports: %+v", got)
			}
		})
	}
}

// The event match is case- and space-insensitive, like the GitHub watcher's.
func TestServeRecordVerdictAcceptsEventCaseInsensitively(t *testing.T) {
	withVerdictDispatchState(t, review.DispatchState{})
	reportDir := withForgeVerdictReportDir(t)
	c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2, Title: "t", Body: "b"}})
	var actions []AgentAction
	c.SetAgentActionHook(func(a AgentAction) { actions = append(actions, a) })
	req := forgeVerdictRequest(t, "reviewer")
	req.Event = "  RECORD_VERDICT "

	out := c.ServeRecordVerdict(context.Background(), req, 0, allowAgent, forgeVerdictRelayNow)

	if !out.Response.OK {
		t.Fatalf("outcome = %+v, want OK", out)
	}
	if got := recordedReports(t, reportDir); len(got) != 1 {
		t.Fatalf("recorded %d reports, want 1", len(got))
	}
	if len(actions) != 1 || actions[0].Agent != "reviewer" || actions[0].Kind != "review" || actions[0].Repo != "o/r" || actions[0].Number != 1 || !actions[0].At.Equal(forgeVerdictRelayNow) {
		t.Errorf("verdict action = %+v", actions)
	}
}

// Every policy check denies with the .denied suffix and records nothing: no
// authorizer (fail closed), an authorizer that rejects the file owner, a lane
// write allowlist without review, and an operator-paused repo.
func TestServeRecordVerdictPolicyDenials(t *testing.T) {
	cases := []struct {
		name    string
		authz   ReviewRequestAuthorizer
		setup   func(*Client)
		wantErr string
	}{
		{"no authorizer", nil, nil, "no authorizer configured (fail closed)"},
		{"authorizer rejects", func(agent string, uid int) error {
			if uid != 4242 {
				return errors.New("file owner is not " + agent)
			}
			return nil
		}, nil, "file owner is not reviewer"},
		{"write allowlist", allowAgent, func(c *Client) {
			c.SetWriteAllowlistFunc(func(agent, op string) bool { return op != WriteOpReview })
		}, WriteAllowlistReason("reviewer", WriteOpReview)},
		{"paused repo", allowAgent, func(c *Client) {
			c.SetRepoPausedFunc(func(repo string) bool { return repo == "o/r" })
		}, RepoPausedReason("o/r")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withVerdictDispatchState(t, review.DispatchState{})
			reportDir := withForgeVerdictReportDir(t)
			c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})
			if tc.setup != nil {
				tc.setup(c)
			}

			out := c.ServeRecordVerdict(context.Background(), forgeVerdictRequest(t, "reviewer"), 1000, tc.authz, forgeVerdictRelayNow)

			assertRefused(t, out, ".denied", "authorization denied: "+tc.wantErr)
			if got := recordedReports(t, reportDir); len(got) != 0 {
				t.Errorf("denied request recorded reports: %+v", got)
			}
		})
	}
}

// A refused write is audited before the deny, as on the GitHub watcher.
func TestServeRecordVerdictWriteAllowlistRefusalIsAudited(t *testing.T) {
	withVerdictDispatchState(t, review.DispatchState{})
	withForgeVerdictReportDir(t)
	c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2}})
	c.SetWriteAllowlistFunc(func(string, string) bool { return false })
	var audits []string
	c.SetAttributionAudit(func(action, detail, agent string) { audits = append(audits, action) })

	out := c.ServeRecordVerdict(context.Background(), forgeVerdictRequest(t, "reviewer"), 0, allowAgent, forgeVerdictRelayNow)

	assertRefused(t, out, ".denied", "write_surface.allowlist")
	found := false
	for _, a := range audits {
		if a == AuditActionAgentWriteRefused {
			found = true
		}
	}
	if !found {
		t.Errorf("allowlist refusal was not audited: %v", audits)
	}
}

// review.require_labels reads the PR's labels through the forge reader. A
// PR without a required label is denied and audited; one carrying it is
// recorded.
func TestServeRecordVerdictRequireLabelsGate(t *testing.T) {
	t.Run("unlabelled PR is denied", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{})
		reportDir := withForgeVerdictReportDir(t)
		reader := &fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2, Labels: []string{"bug"}}}
		c := forgeVerdictClient(reader)
		c.SetReviewRequireLabels(func() []string { return []string{"hive-review"} })
		var audits []string
		c.SetAttributionAudit(func(action, detail, agent string) { audits = append(audits, action+":"+detail) })

		out := c.ServeRecordVerdict(context.Background(), forgeVerdictRequest(t, "reviewer"), 0, allowAgent, forgeVerdictRelayNow)

		assertRefused(t, out, ".denied", config.ReviewRequireLabelsSkipReason)
		if !strings.Contains(out.Response.Error, "hive-review") {
			t.Errorf("error = %q, want it to name the required label", out.Response.Error)
		}
		if reader.reads == 0 {
			t.Error("the gate did not read the PR through the forge reader")
		}
		found := false
		for _, a := range audits {
			if strings.HasPrefix(a, AuditActionReviewLabelGateRefused+":") {
				found = true
			}
		}
		if !found {
			t.Errorf("label gate refusal was not audited: %v", audits)
		}
		if got := recordedReports(t, reportDir); len(got) != 0 {
			t.Errorf("verdict recorded past review.require_labels: %+v", got)
		}
	})
	t.Run("labelled PR is recorded", func(t *testing.T) {
		withVerdictDispatchState(t, review.DispatchState{})
		reportDir := withForgeVerdictReportDir(t)
		c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2, Title: "t", Body: "b", Labels: []string{"Hive-Review"}}})
		c.SetReviewRequireLabels(func() []string { return []string{"hive-review"} })

		out := c.ServeRecordVerdict(context.Background(), forgeVerdictRequest(t, "reviewer"), 0, allowAgent, forgeVerdictRelayNow)

		if !out.Response.OK || out.Suffix != "" || out.Retry {
			t.Fatalf("outcome = %+v, want OK", out)
		}
		if got := recordedReports(t, reportDir); len(got) != 1 {
			t.Fatalf("recorded %d reports, want 1", len(got))
		}
	})
}

// A failed label read is transient: the request is kept for a retry, not
// denied and not recorded. With no reader at all the gate fails the same way
// (ErrNoGitHubClient) rather than admitting.
func TestServeRecordVerdictLabelReadFailureRetries(t *testing.T) {
	cases := []struct {
		name    string
		reader  ReviewedPRReader
		wantErr string
	}{
		{"forge read fails", &erroringReviewedPRReader{err: errors.New("forge unavailable")}, "forge unavailable"},
		{"no reader", nil, ErrNoGitHubClient.Error()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withVerdictDispatchState(t, review.DispatchState{})
			reportDir := withForgeVerdictReportDir(t)
			c := forgeVerdictClient(tc.reader)
			c.SetReviewRequireLabels(func() []string { return []string{"hive-review"} })

			out := c.ServeRecordVerdict(context.Background(), forgeVerdictRequest(t, "reviewer"), 0, allowAgent, forgeVerdictRelayNow)

			if out.Response.OK || !out.Retry || out.Suffix != "" {
				t.Fatalf("outcome = %+v, want a retry with no suffix", out)
			}
			if !strings.Contains(out.Response.Error, "review.require_labels: could not read PR labels") ||
				!strings.Contains(out.Response.Error, tc.wantErr) {
				t.Errorf("error = %q, want the label read failure %q", out.Response.Error, tc.wantErr)
			}
			if got := recordedReports(t, reportDir); len(got) != 0 {
				t.Errorf("verdict recorded after a failed label read: %+v", got)
			}
		})
	}
}

// An admitted verdict is recorded where review.Collect reads it and answered
// OK with the record_verdict state and the request's number.
func TestServeRecordVerdictRecordsAdmittedVerdict(t *testing.T) {
	withVerdictDispatchState(t, review.DispatchState{})
	reportDir := withForgeVerdictReportDir(t)
	c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2, Title: "t", Body: "b", Author: "someone"}})

	out := c.ServeRecordVerdict(context.Background(), forgeVerdictRequest(t, "reviewer"), 0, allowAgent, forgeVerdictRelayNow)

	want := ReviewResponse{OK: true, Number: 1, State: ReviewEventRecordVerdict, At: forgeVerdictRelayNow.Format(time.RFC3339)}
	if out.Response != want || out.Suffix != "" || out.Retry {
		t.Fatalf("outcome = %+v, want %+v", out, want)
	}
	got := recordedReports(t, reportDir)
	if len(got) != 1 {
		t.Fatalf("recorded %d reports, want 1", len(got))
	}
	if got[0].HeadSHA != headMoveH2 || got[0].Verdict != review.VerdictApprove {
		t.Errorf("report = %+v", got[0])
	}
}

// A verdict the writer discards (here, a lane that is not a reviewer with no
// dispatch) still answers OK: the request was admitted.
func TestServeRecordVerdictAnswersOKWhenWriterDiscards(t *testing.T) {
	withVerdictDispatchState(t, review.DispatchState{})
	reportDir := withForgeVerdictReportDir(t)
	c := forgeVerdictClient(&fakeReviewedPRReader{pr: ReviewedPR{HeadSHA: headMoveH2, Title: "t", Body: "b"}})
	var actions []AgentAction
	c.SetAgentActionHook(func(a AgentAction) { actions = append(actions, a) })

	out := c.ServeRecordVerdict(context.Background(), forgeVerdictRequest(t, "docs-writer"), 0, allowAgent, forgeVerdictRelayNow)

	if !out.Response.OK || out.Suffix != "" || out.Retry {
		t.Fatalf("outcome = %+v, want OK", out)
	}
	if got := recordedReports(t, reportDir); len(got) != 0 {
		t.Fatalf("non-reviewer advisory verdict was recorded: %+v", got)
	}
	if len(actions) != 0 {
		t.Errorf("discarded verdict notified actions: %+v", actions)
	}
}
