package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The contribute queue asks ContributorGraceGuard about every new issue on
// every relay scan, under the selection lock and under both spellings of the
// repository, so the answer has to be remembered instead of read each time.
func TestContributorGraceGuard_AsksGitHubOncePerIssue(t *testing.T) {
	helpWanted := []string{"help wanted"}
	byPerson := [][3]string{{"help wanted", "andy", "User"}}
	for _, tc := range []struct {
		name         string
		labels       []string
		timeline     [][3]string
		unreadable   bool
		wantRefused  bool
		wantTimeline int64
	}{
		{name: "admitted, a person added help wanted", labels: helpWanted, timeline: byPerson, wantTimeline: 1},
		{name: "refused, filed by the owner", wantRefused: true},
		{name: "admitted, the issue cannot be read", unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forge := graceIssueServer(t, "andy", "OWNER", 2*time.Minute, tc.labels, tc.timeline)
			defer forge.Close()
			var issueReads, timelineReads atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/timeline") {
					timelineReads.Add(1)
				} else {
					issueReads.Add(1)
				}
				if tc.unreadable {
					http.NotFound(w, r)
					return
				}
				forge.Config.Handler.ServeHTTP(w, r)
			}))
			defer srv.Close()
			c := issueTestClient(t, srv.URL)
			c.SetContributorGrace(15 * time.Minute)
			created := time.Now().Add(-2 * time.Minute)
			for scan := 1; scan <= 5; scan++ {
				for _, repo := range []string{"o/r", "r"} {
					got := c.ContributorGraceGuard(context.Background(), repo, 42, created)
					if refused := strings.HasPrefix(got, ClaimBlockReasonOwnerGracePrefix); refused != tc.wantRefused {
						t.Fatalf("scan %d of %s: reason = %q, want refused = %v", scan, repo, got, tc.wantRefused)
					}
				}
			}
			if i, tl := issueReads.Load(), timelineReads.Load(); i != 1 || tl != tc.wantTimeline {
				t.Errorf("5 scans read the issue %d times and its timeline %d times, want 1 and %d", i, tl, tc.wantTimeline)
			}
		})
	}
}

// A refusal is remembered only for graceAnswerTTL: once it has run out, a
// person adding help wanted opens the issue to contributors.
func TestContributorGraceGuard_ARefusalIsAskedAgain(t *testing.T) {
	old := graceAnswerTTL
	graceAnswerTTL = 0
	defer func() { graceAnswerTTL = old }()

	before := graceIssueServer(t, "andy", "OWNER", 2*time.Minute, nil, nil)
	defer before.Close()
	after := graceIssueServer(t, "andy", "OWNER", 2*time.Minute, []string{"help wanted"}, [][3]string{{"help wanted", "andy", "User"}})
	defer after.Close()
	var labelled atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if labelled.Load() {
			after.Config.Handler.ServeHTTP(w, r)
			return
		}
		before.Config.Handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetContributorGrace(15 * time.Minute)
	created := time.Now().Add(-2 * time.Minute)

	if got := c.ContributorGraceGuard(context.Background(), "o/r", 42, created); !strings.HasPrefix(got, ClaimBlockReasonOwnerGracePrefix) {
		t.Fatalf("before the label: reason = %q, want an owner grace refusal", got)
	}
	labelled.Store(true)
	if got := c.ContributorGraceGuard(context.Background(), "o/r", 42, created); got != "" {
		t.Fatalf("after a person added help wanted: reason = %q, want the issue admitted", got)
	}
}
