package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// unparkFailServer serves one parked issue and lets a test make any single
// endpoint fail, so the sweep's error branches can be exercised one at a time.
type unparkFailServer struct {
	failPath   string // substring of the request path that should fail
	failMethod string
	failStatus int
	issue      unparkWireIssue
	// pullRequest serves the issue with a pull_request block so it reads as a PR.
	pullRequest bool
	permission  string
	removed     []string
	added       []string
}

func newUnparkFailServer(t *testing.T, s *unparkFailServer) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/org/repo/", func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/repos/org/repo/")
		if s.failPath != "" && strings.Contains(path, s.failPath) && (s.failMethod == "" || r.Method == s.failMethod) {
			w.WriteHeader(s.failStatus)
			return
		}
		switch {
		case path == "issues" && r.Method == http.MethodGet:
			if s.pullRequest {
				_ = json.NewEncoder(w).Encode([]map[string]any{{
					"number": s.issue.Number, "title": s.issue.Title, "labels": s.issue.Labels,
					"pull_request": map[string]any{"url": "https://example.test/pull/2"},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode([]unparkWireIssue{s.issue})
		case strings.HasPrefix(path, "issues/") && !strings.Contains(strings.TrimPrefix(path, "issues/"), "/") && r.Method == http.MethodGet:
			// The stage engine re-reads the item before it acts on an
			// Unparked fact (enrichStageFacts).
			_ = json.NewEncoder(w).Encode(s.issue)
		case strings.HasSuffix(path, "/timeline") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case strings.HasSuffix(path, "/comments") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(s.issue.Comments)
		case strings.HasSuffix(path, "/comments") && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9001})
		case strings.HasPrefix(path, "issues/comments/") && r.Method == http.MethodPatch:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		case strings.HasSuffix(path, "/labels") && r.Method == http.MethodPost:
			var labels []string
			_ = json.NewDecoder(r.Body).Decode(&labels)
			s.added = append(s.added, labels...)
			_ = json.NewEncoder(w).Encode([]wireLabel{})
		case strings.Contains(path, "/labels/") && r.Method == http.MethodDelete:
			var n int
			var label string
			fmt.Sscanf(path, "issues/%d/labels/%s", &n, &label)
			s.removed = append(s.removed, label)
			_ = json.NewEncoder(w).Encode([]wireLabel{})
		case strings.HasPrefix(path, "collaborators/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"permission": s.permission})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestSweepIssueUnparkCommandsNilClient(t *testing.T) {
	var c *Client
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != ErrNoGitHubClient {
		t.Fatalf("err = %v, want ErrNoGitHubClient", err)
	}
}

func TestSweepIssueUnparkCommandsListIssuesError(t *testing.T) {
	s := &unparkFailServer{failPath: "issues", failMethod: http.MethodGet, failStatus: http.StatusInternalServerError,
		issue: parkedIssue(1), permission: "write"}
	server := newUnparkFailServer(t, s)
	c := newTestClient(t, server, "org", []string{"repo"})

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err == nil {
		t.Fatal("expected listing error to surface")
	}
}

// A repository whose issue list returns 404 (deleted, renamed or no longer
// readable) is skipped without failing the pass (hivecommons/hive#22706).
func TestSweepIssueUnparkCommandsListIssuesNotFoundIsSkipped(t *testing.T) {
	s := &unparkFailServer{failPath: "issues", failMethod: http.MethodGet, failStatus: http.StatusNotFound,
		issue: parkedIssue(1), permission: "write"}
	server := newUnparkFailServer(t, s)
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("a missing repository must not fail the pass, got %v", err)
	}
	if result == nil || result.Seen != 0 {
		t.Fatalf("expected an empty result, got %+v", result)
	}
}

// One repository whose open-issue list fails must not hold up label
// approval in the repositories configured after it, and the pass still
// reports the failure so the scheduler logs it.
func TestSweepIssueUnparkCommandsRepoListingErrorDoesNotStopLaterRepos(t *testing.T) {
	issue := laIssue(39, "triage/accepted", "bug")
	inner, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{laWriter: "write", laOrgOnly: "read"})
	rec.roles = map[string]string{laWriter: "write", laOrgOnly: "read"}
	rec.orgMembers = map[string]bool{laOrgOnly: true}
	rec.timelines = map[int][]unparkWireTimelineEvent{39: {labeledAt(1, laWriter, "triage/accepted", laBase)}}
	var brokenReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/org/broken/") {
			brokenReads.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	c := newTestClient(t, server, "org", []string{"broken", "repo"})
	c.SetAppBotLogin(laHive)

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		LabelDriven:   func(string) bool { return true },
		LabelApproval: laPolicyFn(laPolicy(), true),
	})
	if err == nil || !strings.Contains(err.Error(), "org/broken") {
		t.Fatalf("the failed listing must still be reported, got %v", err)
	}
	if brokenReads.Load() == 0 {
		t.Fatal("the failing repository was never listed; the test does not exercise the failure")
	}
	if result == nil || len(result.LabelApproved) != 1 || result.LabelApproved[0].Number != 39 {
		t.Fatalf("the later repository's acceptance must still be approved, got %+v", result)
	}
	rec.mu.Lock()
	added := append([]string(nil), rec.added[39]...)
	rec.mu.Unlock()
	if len(added) != 1 || added[0] != HumanAckLabel {
		t.Fatalf("expected %s added on the later repository, got %v", HumanAckLabel, added)
	}
}

// A pacing shed, a rate limit or a cancelled pass would fail every later
// repository the same way, so only those end the pass early.
func TestUnparkListingErrorEndsPass(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	// go-github formats these errors from their response, and %w below
	// formats the wrapped error, so each carries a request.
	refused := &http.Response{StatusCode: http.StatusForbidden, Request: httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/org/a/issues", nil)}
	cases := []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"repository error", context.Background(), fmt.Errorf("listing open issues for org/a: %w", fmt.Errorf("500 Internal Server Error")), false},
		{"pacing shed", context.Background(), fmt.Errorf("listing open issues for org/a: %w", ErrPacingShed), true},
		{"primary rate limit", context.Background(), fmt.Errorf("listing open issues for org/a: %w", &gh.RateLimitError{Response: refused, Message: "API rate limit exceeded"}), true},
		{"secondary rate limit", context.Background(), fmt.Errorf("listing open issues for org/a: %w", &gh.AbuseRateLimitError{Response: refused, Message: "secondary rate limit"}), true},
		{"too many requests", context.Background(), fmt.Errorf("listing open issues for org/a: %w", &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusTooManyRequests, Request: refused.Request}, Message: "secondary rate limit"}), true},
		{"a 403 the pacer marked as a rate limit", context.Background(), fmt.Errorf("listing open issues for org/a: %w", &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{pacingLimitHeader: []string{"secondary"}}, Request: refused.Request}, Message: "You have exceeded a secondary rate limit"}), true},
		{"a plain 403", context.Background(), fmt.Errorf("listing open issues for org/a: %w", &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusForbidden, Request: refused.Request}, Message: "Resource not accessible by integration"}), false},
		{"deadline", context.Background(), fmt.Errorf("listing open issues for org/a: %w", context.DeadlineExceeded), true},
		{"cancelled pass", cancelled, fmt.Errorf("listing open issues for org/a: %w", fmt.Errorf("connection reset")), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := unparkListingErrorEndsPass(tc.ctx, tc.err); got != tc.want {
				t.Fatalf("unparkListingErrorEndsPass = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSweepIssueUnparkCommandsSkipsPullRequestsAndUnparked(t *testing.T) {
	s := &unparkFailServer{issue: parkedIssue(2), permission: "write", pullRequest: true}
	server := newUnparkFailServer(t, s)
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Seen != 0 || len(result.Unparked) != 0 {
		t.Fatalf("pull request must be skipped, got %+v", result)
	}
}

func TestSweepIssueUnparkCommandsPerIssueErrorIsSkipped(t *testing.T) {
	// Comments listing fails: the issue is counted as skipped, not fatal.
	s := &unparkFailServer{failPath: "/comments", failMethod: http.MethodGet, failStatus: http.StatusBadGateway,
		issue: parkedIssue(3, humanComment(31, "maintainer", "/hive approve")), permission: "write"}
	server := newUnparkFailServer(t, s)
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("per-issue error must not abort the sweep: %v", err)
	}
	if result.Seen != 1 || result.Skipped != 1 || len(result.Unparked) != 0 {
		t.Fatalf("expected 1 seen / 1 skipped, got %+v", result)
	}
}

func TestSweepIssueUnparkCommandsPermissionLookupErrorSkips(t *testing.T) {
	s := &unparkFailServer{failPath: "collaborators/", failStatus: http.StatusInternalServerError,
		issue: parkedIssue(4, humanComment(41, "maintainer", "/hive approve")), permission: "write"}
	server := newUnparkFailServer(t, s)
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 0 || result.Skipped != 1 {
		t.Fatalf("permission failure must never un-park, got %+v", result)
	}
	if len(s.removed) != 0 {
		t.Fatalf("no labels may be touched, got %v", s.removed)
	}
}

func TestSweepIssueUnparkCommandsLabelRemovalFailureSkips(t *testing.T) {
	s := &unparkFailServer{failPath: "/labels/", failMethod: http.MethodDelete, failStatus: http.StatusForbidden,
		issue: parkedIssue(5, humanComment(51, "maintainer", "/hive approve")), permission: "admin"}
	server := newUnparkFailServer(t, s)
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 0 || result.Skipped != 1 {
		t.Fatalf("label failure must not count as un-parked, got %+v", result)
	}
	if len(s.added) != 0 {
		t.Fatalf("approval label must not be added when removal failed, got %v", s.added)
	}
}

func TestSweepIssueUnparkCommandsLabelAlreadyGoneIsFine(t *testing.T) {
	s := &unparkFailServer{failPath: "/labels/", failMethod: http.MethodDelete, failStatus: http.StatusNotFound,
		issue: parkedIssue(6, humanComment(61, "maintainer", "/hive approve")), permission: "write"}
	server := newUnparkFailServer(t, s)
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 1 {
		t.Fatalf("a 404 on label removal must not block un-parking, got %+v", result)
	}
	// The issue keeps its `hold`, so the post-unpark reconcile writes its
	// explicit excluded stage beside the ack.
	if len(s.added) != 2 || s.added[0] != HumanAckLabel || s.added[1] != stagelabels.Excluded.Label() {
		t.Fatalf("expected %s then %s added, got %v", HumanAckLabel, stagelabels.Excluded.Label(), s.added)
	}
}

func TestSweepIssueUnparkCommandsLabelAddFailureSkips(t *testing.T) {
	s := &unparkFailServer{failPath: "/labels", failMethod: http.MethodPost, failStatus: http.StatusForbidden,
		issue: parkedIssue(7, humanComment(71, "maintainer", "/hive approve")), permission: "write"}
	server := newUnparkFailServer(t, s)
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 0 || result.Skipped != 1 {
		t.Fatalf("add failure must not count as un-parked, got %+v", result)
	}
}

func TestSweepIssueUnparkCommandsReplyFailureSkips(t *testing.T) {
	for _, body := range []string{"/hive approve", "/hive help", "sounds good, go ahead"} {
		t.Run(body, func(t *testing.T) {
			s := &unparkFailServer{failPath: "/comments", failMethod: http.MethodPost, failStatus: http.StatusForbidden,
				issue: parkedIssue(8, humanComment(81, "maintainer", body)), permission: "write"}
			server := newUnparkFailServer(t, s)
			c := newTestClient(t, server, "org", []string{"repo"})

			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if len(result.Unparked) != 0 || result.Replies != 0 || result.Skipped != 1 {
				t.Fatalf("reply failure must not be recorded as an action, got %+v", result)
			}
		})
	}
}

func TestClearIssueParkingLabelsSkipsAbsentLabels(t *testing.T) {
	issue := parkedIssue(9)
	issue.Labels = []wireLabel{{Name: HumanAckLabel}}
	s := &unparkFailServer{issue: issue, permission: "write"}
	server := newUnparkFailServer(t, s)
	c := newTestClient(t, server, "org", []string{"repo"})

	removed, err := c.clearIssueParkingLabels(context.Background(), "org", "repo", 9, []string{HumanAckLabel}, "maintainer", false)
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	// The Unparked fact still reaches the stage engine, which stages the
	// now-unparked issue 010 (hivecommons/hive#13075); no parking label
	// moves and nothing else is added.
	var extra []string
	for _, l := range s.added {
		if !stagelabels.IsStageLabel(strings.ToLower(l)) {
			extra = append(extra, l)
		}
	}
	if len(removed) != 0 || len(s.removed) != 0 || len(extra) != 0 {
		t.Fatalf("nothing to change, got removed=%v added=%v", s.removed, s.added)
	}
}

func TestCommenterMayUnparkEdgeCases(t *testing.T) {
	s := &unparkFailServer{issue: parkedIssue(10), permission: "triage"}
	server := newUnparkFailServer(t, s)
	c := newTestClient(t, server, "org", []string{"repo"})

	ok, err := c.commenterMayUnpark(context.Background(), "org", "repo", "  ", false)
	if err != nil || ok {
		t.Fatalf("blank login: ok=%v err=%v, want false/nil", ok, err)
	}
	ok, err = c.commenterMayUnpark(context.Background(), "org", "repo", "someone", false)
	if err != nil || ok {
		t.Fatalf("triage: ok=%v err=%v, want false/nil", ok, err)
	}

	s.failPath = "collaborators/"
	s.failStatus = http.StatusInternalServerError
	ok, err = c.commenterMayUnpark(context.Background(), "org", "repo", "someone", false)
	if err == nil || ok {
		t.Fatalf("lookup failure must be an error, not permission: ok=%v err=%v", ok, err)
	}
}

func TestLabelPresent(t *testing.T) {
	labels := []string{" Needs-Human ", "hold"}
	if !labelPresent(labels, "needs-human") {
		t.Fatal("expected case/space-insensitive match")
	}
	if labelPresent(labels, "needs-decision") {
		t.Fatal("unexpected match")
	}
}
