package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// AI tool attribution in agent-written PR text (hivecommons/hive#20620).

const (
	claudeFooter  = "🤖 Generated with [Claude Code](https://claude.com/claude-code)"
	claudeTrailer = "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
	humanCoauthor = "Co-authored-by: dana <4+dana@users.noreply.github.com>"
	laneSignoff   = "Signed-off-by: scanner <280983584+hivecommons-hive[bot]@users.noreply.github.com>"
)

func TestAgentWriteProseStripsAIAttribution(t *testing.T) {
	cases := []struct {
		name, method, path, body string
		field                    []string
		want                     string
	}{
		{name: "REST PR create body", method: "POST", path: "/repos/o/r/pulls",
			body:  mustJSON(t, map[string]any{"title": "fix: x", "head": "f", "base": "v5", "body": "Summary\n\nFixes #1\n\n" + claudeFooter}),
			field: []string{"body"}, want: "Summary\n\nFixes #1"},
		{name: "REST PR edit keeps human co-author", method: "PATCH", path: "/repos/o/r/pulls/2",
			body:  mustJSON(t, map[string]any{"body": "Summary\n\n" + humanCoauthor + "\n" + claudeTrailer}),
			field: []string{"body"}, want: "Summary\n\n" + humanCoauthor},
		{name: "contents API commit message keeps sign-off", method: "PUT", path: "/repos/o/r/contents/a.md",
			body:  mustJSON(t, map[string]any{"message": "docs: a\n\n" + laneSignoff + "\n" + claudeTrailer, "content": "YQ=="}),
			field: []string{"message"}, want: "docs: a\n\n" + laneSignoff},
		{name: "GraphQL createPullRequest body", method: "POST", path: "/graphql",
			body: mustJSON(t, map[string]any{
				"query":     "mutation($input: CreatePullRequestInput!) { createPullRequest(input: $input) { pullRequest { url } } }",
				"variables": map[string]any{"input": map[string]any{"title": "t", "body": "B\n\n" + claudeFooter, "baseRefName": "v5", "headRefName": "f"}},
			}), field: []string{"variables", "input", "body"}, want: "B"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestProxy()
			// The dash switch is independent: attribution is removed with it off.
			p.proseFilterOff = true
			req, err := http.NewRequest(tc.method, "https://api.github.com"+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if err := p.sanitizeAgentWriteProse(req, "scanner", false); err != nil {
				t.Fatalf("sanitizeAgentWriteProse: %v", err)
			}
			got, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			if req.ContentLength != int64(len(got)) {
				t.Errorf("ContentLength = %d, body is %d bytes", req.ContentLength, len(got))
			}
			if v := decodeField(t, got, tc.field...); v != tc.want {
				t.Errorf("%v = %q, want %q", tc.field, v, tc.want)
			}
		})
	}
}

func TestAgentWriteProseAttributionSwitchAndScope(t *testing.T) {
	body := mustJSON(t, map[string]any{"body": "Summary\n\n" + claudeFooter})
	for name, setup := range map[string]func(p *GitHubProxy) string{
		"switch off": func(p *GitHubProxy) string { p.aiAttributionFilterOff = true; return "scanner" },
		"hive control plane": func(p *GitHubProxy) string {
			return internalCallerName
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newTestProxy()
			agentName := setup(p)
			req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/o/r/issues/1/comments", strings.NewReader(body))
			if err := p.sanitizeAgentWriteProse(req, agentName, false); err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(req.Body)
			if string(got) != body {
				t.Fatalf("body changed:\n got %s\nwant %s", got, body)
			}
		})
	}
}
