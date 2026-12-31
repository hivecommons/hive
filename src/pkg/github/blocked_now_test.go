package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// blockedReasonRead asks for the live reason of o/r-style repo#number.
func blockedReasonRead(c *Client, repo string, number int, body string) string {
	return c.blockedNow(context.Background(), repo, &gh.Issue{Number: gh.Ptr(number), Body: gh.Ptr(body)}, 0)
}

// hivecommons/hive#29179: blocked is what GitHub says at this moment, and
// nothing else.
func TestBlockedNow(t *testing.T) {
	const issue = "/repos/o/r/issues/1"
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	on := func(ref string) string { return "<!-- hive:blocked-on " + ref + " -->" }
	for _, tc := range []struct {
		name    string
		body    string
		comment string
		native  int
		// answers are GitHub's, by path; any other path is a 404.
		answers map[string]string
		want    string
	}{
		{name: "an open issue holds it", comment: on("issue=o/r#5"), answers: map[string]string{"/repos/o/r/issues/5": `{"number":5,"state":"open"}`}, want: "blocked on issue o/r#5"},
		{name: "a closed one does not", comment: on("issue=o/r#5"), answers: map[string]string{"/repos/o/r/issues/5": `{"number":5,"state":"closed"}`, "/repos/o/r/issues/5/comments": `[]`, "/repos/o/r/issues/5/timeline": `[]`}},
		{name: "one that does not exist does not", comment: on("issue=o/r#5")},
		{name: "nor does a pull request that does not exist", comment: on("pr=o/r#5")},
		{name: "an open pull request holds it", comment: on("pr=o/r#6"), answers: map[string]string{"/repos/o/r/pulls/6": `{"number":6,"state":"open"}`}, want: "blocked on o/r#6"},
		{name: "a merged one does not", comment: on("pr=o/r#6"), answers: map[string]string{"/repos/o/r/pulls/6": `{"number":6,"state":"closed","merged":true}`}},
		{name: "the second of two still holds it", comment: on("pr=o/r#6") + on("issue=o/r#5"),
			answers: map[string]string{"/repos/o/r/pulls/6": `{"number":6,"state":"closed","merged":true}`, "/repos/o/r/issues/5": `{"number":5,"state":"open"}`}, want: "blocked on issue o/r#5"},
		{name: "its own parent does not hold it", comment: on("issue=o/r#5"), answers: map[string]string{
			"/repos/o/r/issues/5": `{"number":5,"state":"open"}`, issue: `{"number":1,"state":"open","parent_issue_url":"https://api.github.com/repos/o/r/issues/5"}`}},
		{name: "nor does its own child", comment: on("issue=o/r#5"), answers: map[string]string{
			"/repos/o/r/issues/5": `{"number":5,"state":"open","parent_issue_url":"https://api.github.com/repos/o/r/issues/1"}`}},
		{name: "the label with nothing behind it is not a block"},
		{name: "an open \"blocked by\" link is one", native: 1, answers: map[string]string{
			issue + "/dependencies/blocked_by": `[{"number":5,"state":"open","repository_url":"https://api.github.com/repos/o/r"}]`, "/repos/o/r/issues/5": `{"number":5,"state":"open"}`}, want: "blocked on issue o/r#5"},
		{name: "links GitHub counts but does not list still hold it", native: 1, want: "blocked"},
		{name: "a date that has passed does not hold it", comment: BlockedOutsideEventMarker("a release", past)},
		{name: "one that has not does", body: BlockedOutsideEventMarker("a release", future), want: blockedFilterReason(BlockedOutsideEventMarker("a release", future))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				path := strings.TrimPrefix(r.URL.Path, "/api/v3")
				if path == issue+"/comments" {
					out := []map[string]any{}
					if tc.comment != "" {
						out = append(out, map[string]any{"id": 1, "body": tc.comment})
					}
					_ = json.NewEncoder(w).Encode(out)
					return
				}
				if a, ok := tc.answers[path]; ok {
					_, _ = io.WriteString(w, a)
					return
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{}`)
			}))
			defer srv.Close()
			c := testClient(t, srv.URL)
			got := c.blockedNow(context.Background(), "o/r", &gh.Issue{Number: gh.Ptr(1), Body: gh.Ptr(tc.body)}, tc.native)
			if got != tc.want {
				t.Fatalf("blockedNow = %q, want %q", got, tc.want)
			}
		})
	}
}

// What cannot be read is never "not blocked".
func TestBlockedNowUnreadable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	if got := blockedReasonRead(c, "o/r", 1, ""); got != "blocked" {
		t.Fatalf("unreadable comments = %q, want the bare label", got)
	}
}
