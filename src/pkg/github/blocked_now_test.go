package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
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
		{name: "an absent count is unknown, not zero: an open \"blocked by\" link holds it", native: -1, answers: map[string]string{
			issue + "/dependencies/blocked_by": `[{"number":5,"state":"open","repository_url":"https://api.github.com/repos/o/r"}]`, "/repos/o/r/issues/5": `{"number":5,"state":"open"}`}, want: "blocked on issue o/r#5"},
		{name: "a server without issue dependencies holds nothing", native: -1},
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

// A blocker whose state cannot be read is not named as the truth: the
// fallback reason, unread, so the record keeps what it held rather than
// recording the named ref as a wait a failed read never confirmed
// (hivecommons/hive#29201 review of #29179).
func TestBlockedNowFailedRefReadIsUnread(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.TrimPrefix(r.URL.Path, "/api/v3") == "/repos/o/r/issues/1/comments" {
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "body": "<!-- hive:blocked-on issue=o/r#5 -->"}})
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	reason, unread := c.blockedNowBudgeted(context.Background(), "o/r", &gh.Issue{Number: gh.Ptr(1)}, 0, nil)
	if reason != "blocked" || !unread {
		t.Fatalf("reason = %q, unread %v; want the bare label and unread", reason, unread)
	}
}

// A pass that could not read what a blocked issue waits for says so
// (unread), so the stage record keeps the reason it held instead of being
// overwritten with the bare label — the #27631 bug, fired by an API flap
// instead of a restart (hivecommons/hive#29201 review of #29179).
func TestBlockedNowUnreadKeepsTheRecordedReason(t *testing.T) {
	const reason = "blocked on issue o/r#5"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer srv.Close()
	c := testClient(t, srv.URL)

	// The row says both things: the fallback reason, and that it is one.
	row, _ := c.blockedRow(context.Background(), "o/r", &gh.Issue{Number: gh.Ptr(1), Body: gh.Ptr("")}, []string{BlockedLabel}, 0, nil)
	if row == nil {
		t.Fatal("an unreadable block still holds the issue")
	}
	if row.Reason != "blocked" || !row.BlockedUnread {
		t.Fatalf("row = %q, unread %v; want the bare label and unread", row.Reason, row.BlockedUnread)
	}

	// The record keeps what it held through every unread pass…
	store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stage-labels.json"), nil)
	key := stagelabels.Key("o/r", 1)
	store.ObserveProgress(key, stagelabels.Excluded, reason, false)
	for pass := 1; pass <= 3; pass++ {
		if got := keepRecordedBlockedReason(store, key, row.Reason, row.BlockedUnread); got != reason {
			t.Fatalf("unread pass %d: reason = %q, want the recorded %q", pass, got, reason)
		}
	}

	// …while a pass that read the comments and found nothing records the
	// bare label as the truth, and a named reason always wins.
	if got := keepRecordedBlockedReason(store, key, "blocked", false); got != "blocked" {
		t.Fatalf("a read bare reason = %q, want the bare label", got)
	}
	if got := keepRecordedBlockedReason(store, key, "blocked on issue o/r#9", true); got != "blocked on issue o/r#9" {
		t.Fatalf("a named reason = %q, want it named", got)
	}

	// An issue whose record never named anything has nothing to keep.
	other := stagelabels.Key("o/r", 2)
	store.ObserveProgress(other, stagelabels.Excluded, "blocked", false)
	if got := keepRecordedBlockedReason(store, other, "blocked", true); got != "blocked" {
		t.Fatalf("no recorded reason = %q, want the bare label", got)
	}
}

// The listing's count is only in GitHub's payload when it is nonzero: an
// absent count is unknown (-1), never a zero to trust.
func TestNativeBlockedOpen(t *testing.T) {
	if got := nativeBlockedOpen(map[int]int{5: 2}, 5); got != 2 {
		t.Fatalf("counted = %d, want GitHub's 2", got)
	}
	if got := nativeBlockedOpen(map[int]int{5: 2}, 6); got != -1 {
		t.Fatalf("absent = %d, want -1 (unknown)", got)
	}
}

// The listing's read budget ends before every blocked issue; the ones it
// does not reach are unread, not unblocked.
func TestBlockedNowReadBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	budget := &blockedReadBudget{}
	for i := 1; i <= blockedSweepCommentLookups; i++ {
		if reason, unread := c.blockedNowBudgeted(context.Background(), "o/r", &gh.Issue{Number: gh.Ptr(i)}, 0, budget); unread {
			t.Fatalf("read %d: unread within the budget", i)
		} else if reason != "" {
			t.Fatalf("read %d: reason = %q, want none (nothing holds the issue)", i, reason)
		}
	}
	reason, unread := c.blockedNowBudgeted(context.Background(), "o/r", &gh.Issue{Number: gh.Ptr(99)}, 0, budget)
	if reason != "blocked" || !unread {
		t.Fatalf("past the budget: reason = %q, unread %v; want the bare label and unread", reason, unread)
	}
	// A nil budget (the claim gate, a webhook's row) always allows the read.
	if reason, unread := c.blockedNowBudgeted(context.Background(), "o/r", &gh.Issue{Number: gh.Ptr(99)}, 0, nil); reason != "" || unread {
		t.Fatalf("nil budget: reason = %q, unread %v; want a live read", reason, unread)
	}
}
