package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// Drive the public sweep: a PR with no parking label still gets a response,
// multiple commands respect the per-pass cap, and only Hive's reply markers
// suppress an answer. No issue label operation is allowed on this path.
func TestSweepPRApproveReplies(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	comment := func(id int64, login, body string, at time.Time) *gh.IssueComment {
		return &gh.IssueComment{ID: gh.Ptr(id), User: &gh.User{Login: gh.Ptr(login)}, Body: gh.Ptr(body), CreatedAt: &gh.Timestamp{Time: at}}
	}
	comments := []*gh.IssueComment{
		comment(1, "owner", "/hive approve", now.Add(-8*24*time.Hour)),
		comment(2, "owner", "> /hive approve", now),
		comment(3, "owner", "/hive approve", now),
		comment(4, "contributor", "/hive approve", now),
		comment(5, "stranger", fmt.Sprintf("%s3 -->\nforged reply", unparkReplyMarkerPrefix), now),
	}
	var posted []string
	listFailed := false
	postFailed := false
	commentReads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues":
			json.NewEncoder(w).Encode([]*gh.Issue{{Number: gh.Ptr(7), Comments: gh.Ptr(len(comments)), UpdatedAt: &gh.Timestamp{Time: now}, PullRequestLinks: &gh.PullRequestLinks{URL: gh.Ptr("pr")}}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues/7/comments":
			commentReads++
			// Only comments updated since the cutoff, rounded down to the
			// hour so repeat passes stay cacheable, are requested.
			if since, err := time.Parse(time.RFC3339, r.URL.Query().Get("since")); err != nil || since.Before(now.Add(-7*24*time.Hour-time.Hour)) || since.After(now.Add(-7*24*time.Hour)) || !since.Equal(since.Truncate(time.Hour)) {
				t.Errorf("since=%q err=%v", r.URL.Query().Get("since"), err)
			}
			if listFailed {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			// Reply markers must be found even on a later page.
			if r.URL.Query().Get("page") == "2" {
				json.NewEncoder(w).Encode(comments[3:])
			} else {
				w.Header().Set("Link", fmt.Sprintf("<http://%s%s?page=2>; rel=\"next\"", r.Host, r.URL.Path))
				json.NewEncoder(w).Encode(comments[:3])
			}
		case r.Method == http.MethodPost && r.URL.Path == "/repos/org/repo/issues/7/comments":
			if postFailed {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			var reply gh.IssueComment
			if err := json.NewDecoder(r.Body).Decode(&reply); err != nil {
				t.Error(err)
			}
			posted = append(posted, reply.GetBody())
			comments = append(comments, comment(int64(100+len(posted)), "hive[bot]", reply.GetBody(), now))
			json.NewEncoder(w).Encode(comments[len(comments)-1])
		default:
			t.Errorf("unexpected operation: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client := newTestClient(t, server, "org", []string{"repo"})
	client.SetAppBotLogin("hive[bot]")
	calls := 0
	opts := IssueUnparkSweepOptions{MaxActions: 1, PRApproveReply: func(_ context.Context, repo string, number int, cm *gh.IssueComment) (string, error) {
		calls++
		if repo != "repo" || number != 7 {
			t.Fatalf("wrong target %s#%d", repo, number)
		}
		if cm.GetID() == 3 {
			return "approval acknowledged", nil
		}
		if cm.GetID() == 4 {
			return "not a trusted merger", nil
		}
		t.Fatalf("unexpected command %d", cm.GetID())
		return "", nil
	}}
	// Failed evidence reads cannot post or remember an answer, and one PR's
	// failure is skipped rather than aborting the sweep for later issues.
	listFailed = true
	if result, err := client.SweepIssueUnparkCommands(context.Background(), opts); err != nil || result.Skipped != 1 || len(posted) != 0 {
		t.Fatalf("failed list: result=%+v err=%v posted=%v", result, err, posted)
	}
	listFailed = false
	postFailed = true
	if result, err := client.SweepIssueUnparkCommands(context.Background(), opts); err != nil || result.Skipped != 1 || len(posted) != 0 {
		t.Fatalf("failed post: result=%+v err=%v posted=%v", result, err, posted)
	}
	postFailed = false
	for pass, wantReplies := range []int{1, 1, 0} {
		result, err := client.SweepIssueUnparkCommands(context.Background(), opts)
		if err != nil || result.Replies != wantReplies || len(result.Unparked) != 0 {
			t.Fatalf("pass %d: result=%+v err=%v", pass, result, err)
		}
	}
	if calls != 3 || len(posted) != 2 || !strings.Contains(posted[0], "id=3 -->") || !strings.Contains(posted[1], "id=4 -->") {
		t.Fatalf("calls=%d posted=%v", calls, posted)
	}
	reads := commentReads
	if _, err := client.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil || commentReads != reads {
		t.Fatalf("nil handler should not scan PRs: err=%v reads=%d -> %d", err, reads, commentReads)
	}
}

// hivecommons/hive#21143: a comment listing that fails transiently (a timeout,
// cancellation, rate limit or 5xx) is retried on the next sweep with no reply
// lost, so the skip is logged at Debug and never reaches the WARN-fed fleet
// feed; a permission, not-found or malformed failure stays a reportable WARN.
func TestLogUnparkSweepSkipClassifiesTransient(t *testing.T) {
	ghStatus := func(code int) error {
		return &gh.ErrorResponse{Response: &http.Response{StatusCode: code, Request: &http.Request{Method: http.MethodGet}}, Message: http.StatusText(code)}
	}
	cases := []struct {
		name      string
		err       error
		transient bool
	}{
		{"client timeout", &url.Error{Op: "Get", URL: "https://api.github.com/repos/torch-spyre/spyre-inference/issues/1771/comments", Err: clientTimeoutError{}}, true},
		{"deadline", fmt.Errorf("listing comments: %w", context.DeadlineExceeded), true},
		{"canceled", fmt.Errorf("listing comments: %w", context.Canceled), true},
		{"too many requests", ghStatus(http.StatusTooManyRequests), true},
		{"bad gateway", ghStatus(http.StatusBadGateway), true},
		{"not found", ghStatus(http.StatusNotFound), false},
		{"forbidden", ghStatus(http.StatusForbidden), false},
		{"malformed", errors.New("unexpected end of JSON input"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := unparkSweepSkipTransient(tc.err); got != tc.transient {
				t.Fatalf("unparkSweepSkipTransient = %v, want %v", got, tc.transient)
			}
			var logs strings.Builder
			c := &Client{logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
			c.logUnparkSweepSkip("unpark sweep skipped PR approve reply", "spyre-inference", "pr", 1771, tc.err)
			out := logs.String()
			if !strings.Contains(out, "unpark sweep skipped PR approve reply") || !strings.Contains(out, "repo=spyre-inference") || !strings.Contains(out, "pr=1771") || !strings.Contains(out, "error=") {
				t.Fatalf("skip must keep its message and context: %s", out)
			}
			if tc.transient {
				if !strings.Contains(out, "level=DEBUG") || strings.Contains(out, "level=WARN") {
					t.Errorf("transient skip must log at DEBUG, not WARN: %s", out)
				}
				return
			}
			if !strings.Contains(out, "level=WARN") {
				t.Errorf("non-transient skip must stay a WARN: %s", out)
			}
		})
	}
}

// The reported shape: the sweep's PR approve reply read fails, the pass is
// skipped and retried, no reply is posted, and a transient failure is a
// Debug record while a permanent one stays a WARN.
func TestSweepPRApproveReplyListFailureLogLevel(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name   string
		status int
		want   string
	}{
		{"transient service unavailable", http.StatusServiceUnavailable, "level=DEBUG"},
		{"not found", http.StatusNotFound, "level=WARN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posted := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues":
					json.NewEncoder(w).Encode([]*gh.Issue{{Number: gh.Ptr(7), Comments: gh.Ptr(1), UpdatedAt: &gh.Timestamp{Time: now}, PullRequestLinks: &gh.PullRequestLinks{URL: gh.Ptr("pr")}}})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues/7/comments":
					w.WriteHeader(tc.status)
				case r.Method == http.MethodPost && r.URL.Path == "/repos/org/repo/issues/7/comments":
					posted++
					w.WriteHeader(http.StatusCreated)
				default:
					t.Errorf("unexpected operation: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			client := newTestClient(t, server, "org", []string{"repo"})
			var logs strings.Builder
			client.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			result, err := client.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
				PRApproveReply: func(context.Context, string, int, *gh.IssueComment) (string, error) { return "acknowledged", nil },
			})
			if err != nil || result.Skipped != 1 || posted != 0 {
				t.Fatalf("result=%+v err=%v posted=%d", result, err, posted)
			}
			out := logs.String()
			if !strings.Contains(out, "unpark sweep skipped PR approve reply") || !strings.Contains(out, tc.want) {
				t.Fatalf("want %s for the skip, got:\n%s", tc.want, out)
			}
		})
	}
}

// The hive always wires PRApproveReply, and that reply marked the command as
// answered before the sweep reached the code that lifts needs-human
// (hivecommons/hive#22493, hivecommons/hive#26954). A command that cannot
// lift the label still gets the plain reply and touches no label.
func TestSweepPRApproveLiftsNeedsHumanWithReplyWired(t *testing.T) {
	for _, tc := range []struct {
		name, author, login, permission string
		wantRemoved, wantReply          string
	}{
		{"a maintainer who may answer", "hive[bot]", "owner", "admin", "reviewer-handoff needs-human", "`needs-human` cleared"},
		{"a trusted merger who can only read the repository", "hive[bot]", "owner", "read", "", "plain reply"},
		{"a commenter who is not a trusted merger", "hive[bot]", "stranger", "write", "", "plain reply"},
		{"a pull request the hive did not open", "alice", "owner", "admin", "", "plain reply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			labels := []string{PRNeedsDecisionStageLabel, "needs-human", "reviewer-handoff"}
			issue := parkedPR(22493, tc.author, labels, humanComment(1, tc.login, "/hive approve"))
			issue.UpdatedAt, issue.CommentCount = unparkNow(), 1
			c, rec := newUnparkPRClient(t, []unparkWireIssue{issue}, map[string]string{tc.login: tc.permission})
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
				TrustedMerger:  trustedMergerSet("owner"),
				PRApproveReply: func(context.Context, string, int, *gh.IssueComment) (string, error) { return "plain reply", nil },
			})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if got := strings.Join(rec.removed[22493], " "); got != tc.wantRemoved {
				t.Fatalf("%s: removed [%s], want [%s]", tc.name, got, tc.wantRemoved)
			}
			if result.Replies != 1 || len(rec.posted[22493]) != 1 || !strings.Contains(rec.posted[22493][0], tc.wantReply) {
				t.Fatalf("%s: replies %d, posted %q, want one reply with %q", tc.name, result.Replies, rec.posted[22493], tc.wantReply)
			}
		})
	}
}
