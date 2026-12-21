package github

import (
	"context"
	"testing"
)

// hivecommons/hive#25645: an agent that gives an issue back with
// `/unclaim` must lose its claim at once, not when the 2h claim expires.
func TestAgentUnclaimCommentReleasesItsClaim(t *testing.T) {
	cases := []struct {
		body string
		want int
	}{
		{"Releasing my claim: this cannot be built from the base branch.\n\n/unclaim", 1},
		{"A person has to run the live check. Releasing my claim. /unclaim", 1},
		{"\\/unclaim\n\nno new finding", 1},
		{"The owner can type `/unclaim` to free this issue.", 0},
		{"> /unclaim\n\nthat was an earlier comment", 0},
		{"triage note", 0},
	}
	for i, tc := range cases {
		number := 41 + i
		commented, released := 0, 0
		srv := newIssueMockServer(t, "", nil, nil, &commented)
		c := issueTestClient(t, srv.URL)
		dir := withIssueDir(t)
		c.SetIssueClaimRelease(func(repo string, n int, agent string) bool {
			released++
			if repo != "o/r" || n != number || agent != "scanner-3" {
				t.Errorf("released %s#%d for %q, want o/r#%d for \"scanner-3\"", repo, n, agent, number)
			}
			return true
		})
		if _, err := WriteIssueRequest(dir, IssueRequest{
			Kind: "comment", Repo: "o/r", Number: number, Body: tc.body, Agent: "scanner-3",
		}); err != nil {
			t.Fatal(err)
		}
		c.ProcessIssueRequestsOnce(context.Background())
		srv.Close()
		if commented != 1 {
			t.Fatalf("body %q posted %d comment(s), want 1", tc.body, commented)
		}
		if released != tc.want {
			t.Fatalf("body %q released %d claim(s), want %d", tc.body, released, tc.want)
		}
	}
}
