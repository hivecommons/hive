package github

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// hivecommons/hive#20789: an agent posted `@reply-6119971561.md` as a whole
// comment because `gh api -f body=@file` sends the literal filename. The
// comment relay must refuse that body, with or without the gh-wrapper
// identity footer appended, and still post a lone @mention.
func TestIssueRequestWatcher_RejectsFileReferenceCommentBody(t *testing.T) {
	footer := "\n\n---\n🐝 **Hive Agent**: `ci-maintainer` | **SHA:** `abc1234`\n<!-- hive:origin hive=hive-test at=2026-12-01T01:00:23Z -->"
	tests := []struct {
		name    string
		body    string
		wantBad bool
	}{
		{name: "bare file reference", body: "@reply-6119971561.md", wantBad: true},
		{name: "file reference with identity footer", body: "@reply-6120639973.md" + footer, wantBad: true},
		{name: "path reference", body: "@/tmp/reply.md", wantBad: true},
		{name: "lone mention", body: "@octocat", wantBad: false},
		{name: "lone mention with identity footer", body: "@octocat" + footer, wantBad: false},
		{name: "prose naming a file", body: "Answered in detail; see @reply.md notes below.\n\nFixed.", wantBad: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			commented := 0
			srv := newIssueMockServer(t, "", nil, nil, &commented)
			defer srv.Close()
			c := issueTestClient(t, srv.URL)
			dir := withIssueDir(t)

			reqPath, err := WriteIssueRequest(dir, IssueRequest{
				Kind: "comment", Repo: "o/r", Number: 41, Body: tt.body, Agent: "quality",
			})
			if err != nil {
				t.Fatal(err)
			}

			c.ProcessIssueRequestsOnce(context.Background())

			if !tt.wantBad {
				if commented != 1 {
					t.Fatalf("legitimate comment should post once, got %d", commented)
				}
				return
			}
			if commented != 0 {
				t.Fatalf("file-reference comment posted %d times", commented)
			}
			if _, err := os.Stat(reqPath + ".bad"); err != nil {
				t.Fatalf("file-reference comment should be quarantined as .bad: %v", err)
			}
			b, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
			if err != nil {
				t.Fatalf("result file missing: %v", err)
			}
			var res IssueResponse
			if err := json.Unmarshal(b, &res); err != nil {
				t.Fatal(err)
			}
			if res.OK || !strings.Contains(res.Error, "body looks like a file reference") {
				t.Fatalf("unexpected result: %+v", res)
			}
		})
	}
}
