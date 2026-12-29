package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/forgestate"
)

// A repository's open items are handed over as soon as its list is in: issues
// and pull requests apart, each as the list has it (hivecommons/hive#28250).
func TestListedItemsAreHandedOver(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, "org", []string{"repo"})
	issues := []*gh.Issue{
		{Number: gh.Ptr(5), Title: gh.Ptr("An issue"), State: gh.Ptr("open"), Labels: []*gh.Label{{Name: gh.Ptr("bug")}}},
		{Number: gh.Ptr(9), State: gh.Ptr("open"), PullRequestLinks: &gh.PullRequestLinks{}},
	}
	prs := []*gh.PullRequest{{Number: gh.Ptr(9), Title: gh.Ptr("A change"), State: gh.Ptr("open"), Draft: gh.Ptr(true),
		Head: &gh.PullRequestBranch{SHA: gh.Ptr("abc")}, Labels: []*gh.Label{{Name: gh.Ptr("hold")}}}}

	// Nobody listens.
	c.reportListedIssues(context.Background(), "repo", issues)
	c.reportListedPRs(context.Background(), "repo", prs)

	var got []WebhookItemSnapshot
	c.SetListedItemsHook(func(snaps []WebhookItemSnapshot) { got = append(got, snaps...) })
	c.reportListedIssues(context.Background(), "repo", issues)
	c.reportListedPRs(context.Background(), "repo", prs)
	if len(got) != 2 {
		t.Fatalf("handed over %d items, want the issue and the pull request", len(got))
	}
	if i := got[0]; i.IsPR || i.Number != 5 || i.Title != "An issue" || len(i.Labels) != 1 || !i.Open() || i.FetchedAt.IsZero() {
		t.Fatalf("issue = %+v", i)
	}
	if p := got[1]; !p.IsPR || p.Number != 9 || !p.Draft || p.HeadSHA != "abc" || p.Labels[0] != "hold" {
		t.Fatalf("pull request = %+v", p)
	}

	// The state cache's last-good list is no news.
	got = nil
	stale := withForgeListing(context.Background(), &forgeListing{snap: forgestate.Snapshot{Stale: true}})
	c.reportListedIssues(stale, "repo", issues)
	c.reportListedPRs(stale, "repo", prs)
	if len(got) != 0 {
		t.Fatalf("a stale list was handed over: %+v", got)
	}
}
