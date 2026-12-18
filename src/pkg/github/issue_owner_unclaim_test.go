package github

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// hivecommons/hive#24823: whose `/unclaim` releases a claim someone else
// holds. Only a hive owner's, posted after the claim, standing (not followed
// by their own claim comment); never a bot's or anyone else's.
func TestOwnerUnclaimCommenter(t *testing.T) {
	c := NewClientForTest("http://127.0.0.1:0", "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	since := time.Date(2026, 12, 16, 16, 21, 0, 0, time.UTC)
	owners := map[string]bool{"andy": true, "hive-bot[bot]": true}
	isOwner := func(login string) bool { return owners[strings.ToLower(login)] }
	comment := func(login, body string, at time.Time) *gh.IssueComment {
		return &gh.IssueComment{User: &gh.User{Login: gh.Ptr(login)}, Body: gh.Ptr(body), CreatedAt: &gh.Timestamp{Time: at}}
	}
	after := since.Add(time.Hour)
	cases := []struct {
		name     string
		comments []*gh.IssueComment
		want     string
	}{
		{"owner unclaim", []*gh.IssueComment{comment("Andy", "/unclaim", after)}, "Andy"},
		{"non-owner unclaim ignored", []*gh.IssueComment{comment("mallory", "/unclaim", after)}, ""},
		{"owner unclaim before the claim ignored", []*gh.IssueComment{comment("andy", "/unclaim", since.Add(-time.Minute))}, ""},
		{"owner claimed again after unclaiming", []*gh.IssueComment{comment("andy", "/unclaim", after), comment("andy", "/claim", after.Add(time.Minute))}, ""},
		{"owner unclaims after claiming", []*gh.IssueComment{comment("andy", "/claim", after), comment("andy", "/unclaim", after.Add(time.Minute))}, "andy"},
		{"bot is never an owner", []*gh.IssueComment{comment("hive-bot[bot]", "/unclaim", after)}, ""},
		{"prose mentioning unclaim ignored", []*gh.IssueComment{comment("andy", "Reply `/unclaim` to release", after)}, ""},
	}
	for _, tc := range cases {
		if got := c.ownerUnclaimCommenter(tc.comments, since, isOwner); got != tc.want {
			t.Errorf("%s: ownerUnclaimCommenter = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// IssueOwnerUnclaimedSince reads the comments once per issue and claim start
// within the cache window, and reads nothing when the hive names no owner.
func TestIssueOwnerUnclaimedSinceCachesAndSkipsWithoutOwners(t *testing.T) {
	var reads atomic.Int32
	since := time.Now().Add(-time.Hour).UTC()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/issues/9/comments" {
			http.NotFound(w, r)
			return
		}
		reads.Add(1)
		fmt.Fprintf(w, `[{"user":{"login":"andy"},"body":"/unclaim","created_at":%q}]`, time.Now().UTC().Format(time.RFC3339))
	}))
	defer api.Close()
	c := NewClientForTest(api.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if got, err := c.IssueOwnerUnclaimedSince(context.Background(), "o/r", 9, since, nil); err != nil || got != "" || reads.Load() != 0 {
		t.Fatalf("no owners: got %q, %v after %d reads; want no read", got, err, reads.Load())
	}
	isOwner := func(login string) bool { return login == "andy" }
	for i := 0; i < 2; i++ {
		got, err := c.IssueOwnerUnclaimedSince(context.Background(), "o/r", 9, since, isOwner)
		if err != nil || got != "andy" {
			t.Fatalf("call %d: got %q, %v; want andy", i, got, err)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("comment reads = %d, want 1 (cached)", n)
	}
}
