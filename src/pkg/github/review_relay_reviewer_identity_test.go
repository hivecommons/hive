package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/review"
)

// Tests for #20562: the review relay posts with the reviewer App identity.

const (
	testReviewerLogin = "example-reviewer[bot]"
	testAuthorLogin   = "hive-app[bot]"
	testReviewerToken = "reviewer-token"
)

// reviewerCall is one request the fake GitHub saw.
type reviewerCall struct {
	method, path, auth, event string
}

// reviewerRelayFake is a GitHub fake for PR o/r#5. It refuses a non-COMMENT
// review from any token but the reviewer's, as GitHub refuses the author App
// on its own PR.
type reviewerRelayFake struct {
	mu       sync.Mutex
	prAuthor string
	headSHA  string
	reviews  []map[string]any
	calls    []reviewerCall
}

func (f *reviewerRelayFake) record(r *http.Request, event string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, reviewerCall{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), event: event})
}

func (f *reviewerRelayFake) matching(method, pathSuffix string) []reviewerCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []reviewerCall
	for _, c := range f.calls {
		if (method == "" || c.method == method) && strings.HasSuffix(c.path, pathSuffix) {
			out = append(out, c)
		}
	}
	return out
}

func (f *reviewerRelayFake) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		viaReviewer := strings.Contains(r.Header.Get("Authorization"), testReviewerToken)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/pulls/5/reviews":
			var body struct {
				Event string `json:"event"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			f.record(r, body.Event)
			if body.Event != "COMMENT" && !viaReviewer {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, `{"message":"Unprocessable Entity","errors":["Review Can not request changes on your own pull request"]}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":11,"html_url":"https://example.test/pr/5#review-11","commit_id":"abc"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/5/reviews":
			f.record(r, "")
			_ = json.NewEncoder(w).Encode(f.reviews)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/repos/o/r/pulls/5/reviews/") && strings.HasSuffix(r.URL.Path, "/dismissals"):
			f.record(r, "")
			_, _ = io.WriteString(w, `{"id":3,"state":"DISMISSED"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			f.record(r, "")
			_, _ = io.WriteString(w, `{"data":{"addPullRequestReviewThreadReply":{"comment":{"id":"c1"}}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/5":
			f.record(r, "")
			typ := "Bot"
			if !strings.HasSuffix(f.prAuthor, "[bot]") {
				typ = "User"
			}
			_, _ = io.WriteString(w, `{"number":5,"head":{"sha":"`+f.headSHA+`"},"user":{"login":"`+f.prAuthor+`","type":"`+typ+`"}}`)
		default:
			f.record(r, "")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// reviewerGitHubClient is a go-github client signed with the reviewer token.
func reviewerGitHubClient(t *testing.T, srvURL string) *gh.Client {
	t.Helper()
	cl := gh.NewClient(nil).WithAuthToken(testReviewerToken)
	base, err := url.Parse(srvURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	cl.BaseURL = base
	return cl
}

// reviewerRelayClient is a review relay client with the author App login set
// and, when withReviewer, the reviewer identity installed.
func reviewerRelayClient(t *testing.T, srvURL string, withReviewer bool) *Client {
	t.Helper()
	c := reviewTestClient(t, srvURL)
	c.SetAppBotLogin(testAuthorLogin)
	if withReviewer {
		c.SetReviewerIdentity(reviewerGitHubClient(t, srvURL), testReviewerLogin)
	}
	return c
}

func runReviewRequest(t *testing.T, c *Client, req ReviewRequest) ReviewResponse {
	t.Helper()
	dir := withReviewDir(t)
	reqPath, err := WriteReviewRequest(dir, req)
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessReviewRequestsOnce(context.Background())
	return readReviewResult(t, reqPath)
}

func TestReviewRelay_ReviewerRequestChangesOnOwnPRSignedByReviewer(t *testing.T) {
	f := &reviewerRelayFake{prAuthor: testAuthorLogin}
	srv := f.serve(t)
	c := reviewerRelayClient(t, srv.URL, true)

	resp := runReviewRequest(t, c, ReviewRequest{Repo: "o/r", Number: 5, Event: "request_changes", Body: "The retry loop never stops.", Agent: "reviewer"})

	posts := f.matching(http.MethodPost, "/pulls/5/reviews")
	if len(posts) != 1 {
		t.Fatalf("review posts = %+v, want exactly one (no 422 fallback)", posts)
	}
	if posts[0].event != "REQUEST_CHANGES" || !strings.Contains(posts[0].auth, testReviewerToken) {
		t.Fatalf("review post = %+v, want REQUEST_CHANGES signed with the reviewer token", posts[0])
	}
	if !resp.OK || strings.Contains(resp.Note, "own pull request") {
		t.Fatalf("result = %+v, want ok with no own-PR downgrade", resp)
	}
}

// reviewerTestReviews is PR 5's review list: a reviewer App change request,
// a maintainer's change request and a reviewer COMMENT.
func reviewerTestReviews() []map[string]any {
	return []map[string]any{
		{"id": 3, "state": "CHANGES_REQUESTED", "submitted_at": "2026-11-01T00:00:00Z", "user": map[string]string{"login": testReviewerLogin}},
		{"id": 4, "state": "CHANGES_REQUESTED", "submitted_at": "2026-11-01T00:00:00Z", "user": map[string]string{"login": "maintainer"}},
		{"id": 6, "state": "COMMENTED", "submitted_at": "2026-11-01T00:00:00Z", "user": map[string]string{"login": testReviewerLogin}},
	}
}

// singlePerspective makes c review with the correctness perspective only, so
// one report covers every perspective.
func singlePerspective(t *testing.T, c *Client, names ...string) {
	t.Helper()
	set, err := review.NewPerspectiveSet(names, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.SetPerspectives(set)
}

const testHead = "abc1234def5678"

func TestReviewRelay_ReviewerApproveBecomesCommentAndDismissesOwnChangeRequest(t *testing.T) {
	f := &reviewerRelayFake{prAuthor: testAuthorLogin, headSHA: testHead, reviews: []map[string]any{
		{"id": 3, "state": "CHANGES_REQUESTED", "submitted_at": "2026-11-01T00:00:00Z", "user": map[string]string{"login": testReviewerLogin}},
		{"id": 4, "state": "CHANGES_REQUESTED", "submitted_at": "2026-11-01T00:00:00Z", "user": map[string]string{"login": "maintainer"}},
		{"id": 6, "state": "COMMENTED", "submitted_at": "2026-11-01T00:00:00Z", "user": map[string]string{"login": testReviewerLogin}},
	}}
	srv := f.serve(t)
	c := reviewerRelayClient(t, srv.URL, true)
	singlePerspective(t, c, "correctness")

	resp := runReviewRequest(t, c, ReviewRequest{Repo: "o/r", Number: 5, Event: "approve", Agent: "reviewer",
		Report: validVerdictJSONWithHead(t, "o/r", 5, "correctness", "approve", testHead)})

	posts := f.matching(http.MethodPost, "/pulls/5/reviews")
	if len(posts) != 1 || posts[0].event != "COMMENT" || !strings.Contains(posts[0].auth, testReviewerToken) {
		t.Fatalf("review posts = %+v, want one COMMENT signed with the reviewer token", posts)
	}
	if !resp.OK || resp.Note != reviewerApproveAsCommentNote {
		t.Fatalf("result = %+v, want ok with the reviewer approve-as-comment note", resp)
	}
	dismissals := f.matching(http.MethodPut, "/dismissals")
	if len(dismissals) != 1 || !strings.HasSuffix(dismissals[0].path, "/reviews/3/dismissals") {
		t.Fatalf("dismissals = %+v, want only the reviewer's own change request (review 3)", dismissals)
	}
	if !strings.Contains(dismissals[0].auth, testReviewerToken) {
		t.Fatalf("dismissal auth = %q, want the reviewer token", dismissals[0].auth)
	}
}

func TestReviewRelay_ReviewerChangeRequestOnPersonsPRStaysComment(t *testing.T) {
	f := &reviewerRelayFake{prAuthor: "alice"}
	srv := f.serve(t)
	c := reviewerRelayClient(t, srv.URL, true)

	resp := runReviewRequest(t, c, ReviewRequest{Repo: "o/r", Number: 5, Event: "request_changes", Body: "Please add a test.", Agent: "reviewer"})

	posts := f.matching(http.MethodPost, "/pulls/5/reviews")
	if len(posts) != 1 || posts[0].event != "COMMENT" {
		t.Fatalf("review posts = %+v, want the #9608 guard to post one COMMENT", posts)
	}
	if !resp.OK || !strings.Contains(resp.Note, "contributor pull request") {
		t.Fatalf("result = %+v, want the contributor downgrade note", resp)
	}
	if got := f.matching(http.MethodPut, "/dismissals"); len(got) != 0 {
		t.Fatalf("dismissals = %+v, want none for a non-clearing verdict", got)
	}
}

func TestReviewRelay_NoReviewerIdentityKeepsAuthorPath(t *testing.T) {
	f := &reviewerRelayFake{prAuthor: testAuthorLogin, reviews: []map[string]any{
		{"id": 3, "state": "CHANGES_REQUESTED", "user": map[string]string{"login": testReviewerLogin}},
	}}
	srv := f.serve(t)
	c := reviewerRelayClient(t, srv.URL, false)

	resp := runReviewRequest(t, c, ReviewRequest{Repo: "o/r", Number: 5, Event: "request_changes", Body: "The retry loop never stops.", Agent: "reviewer"})

	posts := f.matching(http.MethodPost, "/pulls/5/reviews")
	if len(posts) != 2 || posts[0].event != "REQUEST_CHANGES" || posts[1].event != "COMMENT" {
		t.Fatalf("review posts = %+v, want the author App's 422 then COMMENT fallback", posts)
	}
	for _, p := range f.matching("", "") {
		if strings.Contains(p.auth, testReviewerToken) {
			t.Fatalf("call %+v used the reviewer token with no reviewer identity", p)
		}
	}
	if !resp.OK || !strings.Contains(resp.Note, "own pull request") {
		t.Fatalf("result = %+v, want the own-PR COMMENT note", resp)
	}
	if got := f.matching(http.MethodPut, "/dismissals"); len(got) != 0 {
		t.Fatalf("dismissals = %+v, want none without a reviewer identity", got)
	}
}

func TestReplyToReviewThreadPostsAsReviewer(t *testing.T) {
	for _, tc := range []struct {
		name         string
		withReviewer bool
	}{{"reviewer installed", true}, {"author only", false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := &reviewerRelayFake{prAuthor: testAuthorLogin}
			srv := f.serve(t)
			c := reviewerRelayClient(t, srv.URL, tc.withReviewer)
			if err := c.replyToReviewThread(context.Background(), "PRRT_bot", "Fixed in the next push.", true); err != nil {
				t.Fatal(err)
			}
			calls := f.matching(http.MethodPost, "/graphql")
			if len(calls) != 1 {
				t.Fatalf("graphql calls = %+v, want one", calls)
			}
			if got := strings.Contains(calls[0].auth, testReviewerToken); got != tc.withReviewer {
				t.Fatalf("reply signed by reviewer = %v, want %v", got, tc.withReviewer)
			}
		})
	}
}

func TestReviseUsesTheClientThatPostedTheReview(t *testing.T) {
	f := &reviewerRelayFake{prAuthor: testAuthorLogin}
	srv := f.serve(t)
	c := reviewerRelayClient(t, srv.URL, true)
	reviewerReview := &gh.PullRequestReview{User: &gh.User{Login: gh.Ptr(testReviewerLogin)}}
	authorReview := &gh.PullRequestReview{User: &gh.User{Login: gh.Ptr(testAuthorLogin)}}
	rc, _, _ := c.reviewerClient()
	if c.clientForOwnReview(reviewerReview) != rc {
		t.Fatal("a reviewer App review must be edited with the reviewer client")
	}
	if c.clientForOwnReview(authorReview) != c.client {
		t.Fatal("an author App review must be edited with the author client")
	}
	logins := c.ownReviewLogins()
	if !isHiveBotLogin(logins, testReviewerLogin) || !isHiveBotLogin(logins, testAuthorLogin) {
		t.Fatalf("own review logins = %v, want both the author and the reviewer App", logins)
	}
	c.SetReviewerIdentity(nil, "")
	if isHiveBotLogin(c.ownReviewLogins(), testReviewerLogin) {
		t.Fatal("with the reviewer identity cleared its login must not count as the hive's own")
	}
}

func TestCleanReportHead(t *testing.T) {
	one, err := review.NewPerspectiveSet([]string{"correctness"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cleanReportHead("", one); ok {
		t.Fatal("an empty report must never clear a change request")
	}
	if _, ok := cleanReportHead("{not json", one); ok {
		t.Fatal("an invalid report must never clear a change request")
	}
	if _, ok := cleanReportHead(validVerdictJSON(t, "o/r", 5, "correctness", "approve"), one); ok {
		t.Fatal("a report with no head must never clear a change request")
	}
	if _, ok := cleanReportHead(validVerdictJSONWithHead(t, "o/r", 5, "correctness", "changes_requested", testHead), one); ok {
		t.Fatal("a non-approving report must never clear a change request")
	}
	if head, ok := cleanReportHead(validVerdictJSONWithHead(t, "o/r", 5, "correctness", "approve", testHead), one); !ok || head != testHead {
		t.Fatalf("clean full report = %q, %v; want %q, true", head, ok, testHead)
	}
}

func TestReviewRelay_ReviewerWithoutLoginStaysOnAuthorApp(t *testing.T) {
	f := &reviewerRelayFake{prAuthor: testAuthorLogin}
	srv := f.serve(t)
	c := reviewerRelayClient(t, srv.URL, false)
	// No app_slug: the reviewer client is installed but has no login.
	c.SetReviewerIdentity(reviewerGitHubClient(t, srv.URL), "")

	runReviewRequest(t, c, ReviewRequest{Repo: "o/r", Number: 5, Event: "request_changes", Body: "The retry loop never stops.", Agent: "reviewer"})

	for _, p := range f.matching("", "") {
		if strings.Contains(p.auth, testReviewerToken) {
			t.Fatalf("call %+v used the reviewer token although its login is unknown", p)
		}
	}
}

func TestReviewRelay_ReviewerDismissalNeedsACleanVerdictOnTheCurrentHead(t *testing.T) {
	for _, tc := range []struct {
		name         string
		perspectives []string
		event, body  string
		reportHead   string
	}{
		{"one perspective of two", []string{"correctness", "security"}, "approve", "", testHead},
		{"verdict on an older head", []string{"correctness"}, "approve", "", "0000000older"},
		{"a change request with a clean report", []string{"correctness"}, "request_changes", "Please rename this.", testHead},
		{"no report", []string{"correctness"}, "approve", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &reviewerRelayFake{prAuthor: testAuthorLogin, headSHA: testHead, reviews: reviewerTestReviews()}
			srv := f.serve(t)
			c := reviewerRelayClient(t, srv.URL, true)
			singlePerspective(t, c, tc.perspectives...)
			req := ReviewRequest{Repo: "o/r", Number: 5, Event: tc.event, Body: tc.body, Agent: "reviewer"}
			if tc.reportHead != "" {
				req.Report = validVerdictJSONWithHead(t, "o/r", 5, "correctness", "approve", tc.reportHead)
			}
			runReviewRequest(t, c, req)
			if got := f.matching(http.MethodPut, "/dismissals"); len(got) != 0 {
				t.Fatalf("dismissals = %+v, want none", got)
			}
		})
	}
}

func TestReplyToReviewThreadStaysOnAuthorForOtherCallers(t *testing.T) {
	f := &reviewerRelayFake{prAuthor: testAuthorLogin}
	srv := f.serve(t)
	c := reviewerRelayClient(t, srv.URL, true)
	if err := c.replyToReviewThread(context.Background(), "PRRT_bot", "Ready for a person to merge.", false); err != nil {
		t.Fatal(err)
	}
	calls := f.matching(http.MethodPost, "/graphql")
	if len(calls) != 1 || strings.Contains(calls[0].auth, testReviewerToken) {
		t.Fatalf("graphql calls = %+v, want one signed by the author App", calls)
	}
}
