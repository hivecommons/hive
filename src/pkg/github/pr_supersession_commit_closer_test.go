package github

import (
	"context"
	"net/http"
	"testing"
)

// hivecommons/hive#25466 was closed as superseded by #25540, whose commit
// message only quoted "Fixes #25285." as an example. GitHub closed #25285 on
// that commit, and the sweep took the PR behind the commit as the closer. A
// PR found through the closing commit counts only when its own text, or the
// commit message outside code, closes the issue.
func TestSweepSupersededOpenPRs_CommitCloserMustCloseTheIssue(t *testing.T) {
	const org, repo = "hivecommons", "hive"
	for _, tc := range []struct {
		name          string
		closerBody    string
		commitMessage string
		wantClosed    bool
	}{
		{
			name:       "the commit only quotes the keyword",
			closerBody: "An adopted copy dropped a line such as `Fixes #25285.`\n\nFixes #25537",
			commitMessage: "adoption: keep a closing line that ends in punctuation\n\n" +
				"GitHub accepts a closing line with trailing sentence punctuation, such as\n" +
				"`Fixes #25285.`, and closes the issue on it.",
		},
		{
			name:          "the commit message carries the closing trailer",
			closerBody:    "Adds the enrollment page.",
			commitMessage: "Add the enrollment page\n\nCloses #25285",
			wantClosed:    true,
		},
		{
			name:       "the closer's body closes the issue",
			closerBody: "Fixes #25285",
			wantClosed: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, obs := supersessionSweepServer(t, org, repo,
				[]supersessionPRFixture{
					{Number: 25466, Title: "sponsor enrollment", Body: "Fixes #25285", Author: "hive-app[bot]", HeadSHA: "38b8787377e5", BehindBy: 2,
						UpdateBranchStatus: http.StatusUnprocessableEntity, Files: []string{"src/pkg/dashboard/contributor_mcp_join.go"}},
					{Number: 25540, Title: "adoption fix", Body: tc.closerBody, Author: "hive-app[bot]", Merged: true, SHA: "21216eeb38",
						CommitMessage: tc.commitMessage, Files: []string{"src/pkg/github/automerge/automerge_contributor_adopt.go"}},
				},
				[]supersessionIssueFixture{{Number: 25285, State: "closed", StateReason: "completed", ClosingCommit: "21216eeb38"}},
			)
			defer server.Close()

			c, _ := newSupersessionTestClient(t, server, org, repo)
			res, err := c.SweepSupersededOpenPRs(context.Background(), SupersessionSweepOptions{ACMMLevelForRepo: func(string) int { return acmmLevelAutonomous }})
			if err != nil {
				t.Fatalf("SweepSupersededOpenPRs: %v", err)
			}
			if tc.wantClosed {
				if len(res.Closed) != 1 || res.Closed[0].CloserPR != 25540 || len(obs.closed) != 1 || obs.closed[0] != 25466 {
					t.Fatalf("result = %+v closed = %v, want #25466 closed as superseded by #25540", res, obs.closed)
				}
				return
			}
			if res.Actions() != 0 || len(obs.closed) != 0 || len(obs.comments[25466]) != 0 || len(obs.labels[25466]) != 0 || obs.updated[25466] != "" {
				t.Fatalf("live PR touched: result=%+v closed=%v comments=%v labels=%v updated=%q",
					res, obs.closed, obs.comments[25466], obs.labels[25466], obs.updated[25466])
			}
		})
	}
}
