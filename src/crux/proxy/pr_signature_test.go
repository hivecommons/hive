package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// The proxy signs the PR bodies an agent writes itself (gh pr edit, gh api
// PATCH) the way the hive signs the PRs it opens: exactly one current
// `-- hive:` line, last. Danathar/appbox#121 and Danathar/exult#492 were
// opened signed and lost the line to the agent's own `gh pr edit --body-file`
// seconds later.

const (
	proxySig         = "-- hive: agent=quality backend=claude model=claude-opus-5-5 claude=2.1.333"
	proxyAgentBody   = "Refreshed.\n\nCloses #9\n\n-- hive: agent=quality backend=codex model=gpt-6-astra\n\n---\n*Filed by quality agent (ACMM L4/L6 - full mode)*\n"
	proxyWantBody    = "Refreshed.\n\nCloses #9\n\n" + proxySig
	prNodeHiveJSON   = `{"data":{"nodes":[{"__typename":"PullRequest","id":"PR_1","number":7,"author":{"__typename":"Bot","login":"hive-app"},"repository":{"nameWithOwner":"o/r"},"labels":{"totalCount":0,"nodes":[]}}]}}`
	prNodePersonJSON = `{"data":{"nodes":[{"__typename":"PullRequest","id":"PR_1","number":7,"author":{"__typename":"User","login":"andy"},"repository":{"nameWithOwner":"o/r"},"labels":{"totalCount":0,"nodes":[]}}]}}`
)

func signatureProxy(pull, nodes string) *labelGuardProxy {
	lp := prGuardProxy(pull, `[]`, func([]string) string { return nodes })
	lp.SetPRSignatureFunc(func(agent string) string {
		if agent == "quality" {
			return proxySig
		}
		return ""
	})
	return lp
}

func jsonBody(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sentBody runs the hook and returns the body the proxy would forward,
// checking that Content-Length matches it.
func sentBody(t *testing.T, p *GitHubProxy, req *http.Request, agent string) string {
	t.Helper()
	if err := p.ensureAgentPRSignature(req, agent); err != nil {
		t.Fatalf("ensureAgentPRSignature: %v", err)
	}
	if req.Body == nil {
		return ""
	}
	b, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	if req.ContentLength >= 0 && req.ContentLength != int64(len(b)) {
		t.Fatalf("ContentLength = %d, body is %d bytes", req.ContentLength, len(b))
	}
	if h := req.Header.Get("Content-Length"); h != "" && h != strconv.Itoa(len(b)) {
		t.Fatalf("Content-Length header = %s, body is %d bytes", h, len(b))
	}
	return string(b)
}

func restBodyField(t *testing.T, body string) (string, bool) {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("forwarded body is not JSON: %v\n%s", err, body)
	}
	s, ok := m["body"].(string)
	return s, ok
}

func TestEnsureAgentPRSignatureREST(t *testing.T) {
	cases := []struct {
		name, method, path, pull, body string
		want                           string // "" = forwarded unchanged
	}{
		{"create", "POST", "/repos/o/r/pulls", pullHiveJSON, jsonBody(t, map[string]any{"title": "t", "head": "h", "base": "main", "body": proxyAgentBody}), proxyWantBody},
		{"create, no body", "POST", "/repos/o/r/pulls", pullHiveJSON, `{"title":"t","head":"h","base":"main"}`, ""},
		{"edit the hive's PR", "PATCH", "/repos/o/r/pulls/7", pullHiveJSON, jsonBody(t, map[string]any{"body": proxyAgentBody}), proxyWantBody},
		{"edit, GHE path", "PATCH", "/api/v3/repos/o/r/pulls/7", pullHiveJSON, jsonBody(t, map[string]any{"title": "t", "body": proxyAgentBody}), proxyWantBody},
		{"edit a person's PR", "PATCH", "/repos/o/r/pulls/7", pullPersonJSON, jsonBody(t, map[string]any{"body": proxyAgentBody}), ""},
		{"title-only edit", "PATCH", "/repos/o/r/pulls/7", pullHiveJSON, `{"title":"New title"}`, ""},
		{"state-only edit", "PATCH", "/repos/o/r/pulls/7", pullHiveJSON, `{"state":"closed"}`, ""},
		{"issue comment is not a PR body", "POST", "/repos/o/r/issues/7/comments", pullHiveJSON, jsonBody(t, map[string]any{"body": proxyAgentBody}), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lp := signatureProxy(tc.pull, prNodeHiveJSON)
			got := sentBody(t, lp.GitHubProxy, restReq(tc.method, tc.path, tc.body), "quality")
			if tc.want == "" {
				if got != tc.body {
					t.Fatalf("forwarded %q, want the request unchanged %q", got, tc.body)
				}
				return
			}
			body, ok := restBodyField(t, got)
			if !ok || body != tc.want {
				t.Fatalf("forwarded body = %q, want %q", body, tc.want)
			}
			if tc.method == "PATCH" && strings.Contains(tc.body, `"title"`) && !strings.Contains(got, `"title":"t"`) {
				t.Fatalf("title lost: %s", got)
			}
			// Idempotent: a signed body is forwarded as it is.
			if again := sentBody(t, lp.GitHubProxy, restReq(tc.method, tc.path, got), "quality"); again != got {
				t.Fatalf("second pass changed the body:\n%s\n%s", got, again)
			}
		})
	}
}

// A body edit that is already signed needs no ownership lookup: the cheap
// check runs first on REST, as it does on GraphQL. An unsigned one still
// looks the PR up, once, before it is signed.
func TestEnsureAgentPRSignatureRESTLooksUpOnlyWhenSigning(t *testing.T) {
	signed := jsonBody(t, map[string]any{"body": proxyWantBody})
	unsigned := jsonBody(t, map[string]any{"body": proxyAgentBody})
	for _, tc := range []struct {
		name, body string
		lookups    int32
		forwarded  string // "" = signed
	}{
		{"already signed", signed, 0, signed},
		{"unsigned", unsigned, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lp := signatureProxy(pullHiveJSON, prNodeHiveJSON)
			var ownership int32
			lp.SetReviewThreadGuard(ReviewThreadGuard{HiveLogins: func() []string {
				atomic.AddInt32(&ownership, 1)
				return []string{hiveAppLogin}
			}})
			got := sentBody(t, lp.GitHubProxy, restReq("PATCH", "/repos/o/r/pulls/7", tc.body), "quality")
			if n := atomic.LoadInt32(&lp.restCalls); n != tc.lookups {
				t.Fatalf("PR lookups = %d, want %d", n, tc.lookups)
			}
			if n := atomic.LoadInt32(&ownership); n != tc.lookups {
				t.Fatalf("ownership checks = %d, want %d", n, tc.lookups)
			}
			if tc.forwarded != "" {
				if got != tc.forwarded {
					t.Fatalf("forwarded %q, want it unchanged", got)
				}
				return
			}
			if body, _ := restBodyField(t, got); body != proxyWantBody {
				t.Fatalf("forwarded body = %q, want %q", body, proxyWantBody)
			}
		})
	}
}

func TestEnsureAgentPRSignatureGraphQL(t *testing.T) {
	const update = `mutation PullRequestUpdate($input:UpdatePullRequestInput!){updatePullRequest(input:$input){__typename}}`
	const create = `mutation PullRequestCreate($input:CreatePullRequestInput!){createPullRequest(input:$input){pullRequest{id url}}}`
	const split = `mutation($id:ID!,$text:String!){updatePullRequest(input:{pullRequestId:$id,body:$text}){__typename}}`
	cases := []struct {
		name, nodes, body string
		want              string // "" = forwarded unchanged
		path              []string
	}{
		{"gh pr edit on the hive's PR", prNodeHiveJSON, jsonBody(t, map[string]any{"query": update, "variables": map[string]any{"input": map[string]any{"pullRequestId": "PR_1", "body": proxyAgentBody}}}), proxyWantBody, []string{"variables", "input", "body"}},
		{"body in its own variable", prNodeHiveJSON, jsonBody(t, map[string]any{"query": split, "variables": map[string]any{"id": "PR_1", "text": proxyAgentBody}}), proxyWantBody, []string{"variables", "text"}},
		{"gh pr create", prNodeHiveJSON, jsonBody(t, map[string]any{"query": create, "variables": map[string]any{"input": map[string]any{"repositoryId": "R_1", "baseRefName": "main", "headRefName": "h", "title": "t", "body": proxyAgentBody}}}), proxyWantBody, []string{"variables", "input", "body"}},
		{"gh pr edit on a person's PR", prNodePersonJSON, jsonBody(t, map[string]any{"query": update, "variables": map[string]any{"input": map[string]any{"pullRequestId": "PR_1", "body": proxyAgentBody}}}), "", nil},
		{"title-only gh pr edit", prNodeHiveJSON, jsonBody(t, map[string]any{"query": update, "variables": map[string]any{"input": map[string]any{"pullRequestId": "PR_1", "title": "New"}}}), "", nil},
		{"not a PR mutation", prNodeHiveJSON, jsonBody(t, map[string]any{"query": `mutation($input:AddCommentInput!){addComment(input:$input){__typename}}`, "variables": map[string]any{"input": map[string]any{"subjectId": "PR_1", "body": proxyAgentBody}}}), "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lp := signatureProxy(pullHiveJSON, tc.nodes)
			got := sentBody(t, lp.GitHubProxy, restReq("POST", "/graphql", tc.body), "quality")
			if tc.want == "" {
				if got != tc.body {
					t.Fatalf("forwarded %q, want the request unchanged", got)
				}
				return
			}
			var v any
			if err := json.Unmarshal([]byte(got), &v); err != nil {
				t.Fatalf("forwarded body is not JSON: %v", err)
			}
			for _, k := range tc.path {
				v = v.(map[string]any)[k]
			}
			if v != tc.want {
				t.Fatalf("forwarded PR body = %q, want %q", v, tc.want)
			}
			if !strings.Contains(got, `"query"`) {
				t.Fatalf("query lost: %s", got)
			}
		})
	}
}

// The hive's own traffic, an agent with no signature (trailer off) and a
// body that is not JSON are forwarded as sent.
func TestEnsureAgentPRSignatureSkips(t *testing.T) {
	body := jsonBody(t, map[string]any{"body": proxyAgentBody})
	lp := signatureProxy(pullHiveJSON, prNodeHiveJSON)
	for _, agent := range []string{internalCallerName, "unsigned"} {
		if got := sentBody(t, lp.GitHubProxy, restReq("PATCH", "/repos/o/r/pulls/7", body), agent); got != body {
			t.Fatalf("agent %q: forwarded %q, want unchanged", agent, got)
		}
	}
	if got := sentBody(t, lp.GitHubProxy, restReq("PATCH", "/repos/o/r/pulls/7", `{"body":`), "quality"); got != `{"body":` {
		t.Fatalf("unreadable JSON forwarded as %q", got)
	}
	p := newTestProxy()
	if got := sentBody(t, p, restReq("PATCH", "/repos/o/r/pulls/7", body), "quality"); got != body {
		t.Fatalf("no signature func: forwarded %q", got)
	}
}
