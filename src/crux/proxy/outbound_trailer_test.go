package proxy

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

const stampTestTrailer = "-- hive: agent=quality backend=claude model=opus"

func testStamper(agent, body string) string {
	if strings.Contains(body, "\n-- hive: agent=") {
		return body
	}
	return body + "\n\n-- hive: agent=" + agent + " backend=claude model=opus"
}

// newTestProxyWithPRAuthor creates a test proxy with mocked PR author lookup.
// If hiveAuthored is true, the PR author is set to the hive app bot.
// If hiveAuthored is false, the PR author is set to a human user.
func newTestProxyWithPRAuthor(hiveAuthored bool, isGraphQL bool) *GitHubProxy {
	p := newTestProxy()
	p.SetAgentCommentStamper(testStamper)
	p.SetAppBotIdentityFunc(func() (int64, string) { return 1, "hive-app[bot]" })

	if isGraphQL {
		// Mock GraphQL nodes lookup for updatePullRequest
		p.graphQLLookup = func(url, token string, body []byte) ([]byte, error) {
			var req map[string]any
			if err := json.Unmarshal(body, &req); err != nil {
				return nil, err
			}
			vars := req["variables"].(map[string]any)
			ids := vars["ids"].([]any)
			prID := ids[0].(string)

			authorLogin := "hive-app"
			if !hiveAuthored {
				authorLogin = "human-user"
			}

			resp := map[string]any{
				"data": map[string]any{
					"nodes": []any{
						map[string]any{
							"id":         prID,
							"__typename": "PullRequest",
							"author": map[string]any{
								"__typename": "Bot",
								"login":      authorLogin,
							},
						},
					},
				},
			}
			return json.Marshal(resp)
		}
	} else {
		// Mock REST PR lookup
		p.referenceLookup = func(url, token string) ([]byte, error) {
			authorLogin := "hive-app[bot]"
			if !hiveAuthored {
				authorLogin = "human-user"
			}
			pr := map[string]any{
				"user": map[string]any{
					"login": authorLogin,
					"type":  "Bot",
				},
			}
			return json.Marshal(pr)
		}
	}
	return p
}

func stampRequest(t *testing.T, p *GitHubProxy, method, path, body string) (string, *http.Request) {
	t.Helper()
	req, err := http.NewRequest(method, "https://api.github.com"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.sanitizeAgentWriteProse(req, "quality", false); err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(req.Body)
	return string(got), req
}

func TestAgentCommentGetsAttributionTrailer(t *testing.T) {
	reply := "Fixed in abc.\n<!-- hive:feedback-handled ids=1 -->"
	want := reply + "\n\n" + stampTestTrailer
	gql := func(q string, vars map[string]any) string {
		return mustJSON(t, map[string]any{"query": q, "variables": vars})
	}

	// Non-PR-body-rewrite comment writes should always be stamped
	commentCases := []struct {
		name, method, path, body string
		field                    []string
	}{
		{"thread reply", "POST", "/repos/o/r/pulls/5/comments/9/replies", mustJSON(t, map[string]any{"body": reply}), []string{"body"}},
		{"thread reply without PR number", "POST", "/repos/o/r/pulls/comments/9/replies", mustJSON(t, map[string]any{"body": reply}), []string{"body"}},
		{"PR conversation comment", "POST", "/repos/o/r/issues/5/comments", mustJSON(t, map[string]any{"body": reply}), []string{"body"}},
		{"inline review comment", "POST", "/repos/o/r/pulls/5/comments", mustJSON(t, map[string]any{"body": reply, "path": "a.go", "line": 3}), []string{"body"}},
		{"review body", "POST", "/repos/o/r/pulls/5/reviews", mustJSON(t, map[string]any{"body": reply, "event": "COMMENT"}), []string{"body"}},
		{"comment edit", "PATCH", "/repos/o/r/issues/comments/7", mustJSON(t, map[string]any{"body": reply}), []string{"body"}},
		{"GraphQL thread reply", "POST", "/graphql", gql("mutation($input: AddPullRequestReviewThreadReplyInput!){ addPullRequestReviewThreadReply(input:$input){ comment{id} } }",
			map[string]any{"input": map[string]any{"pullRequestReviewThreadId": "T", "body": reply}}), []string{"variables", "input", "body"}},
		{"GraphQL flat body variable", "POST", "/graphql", gql("mutation($id: ID!, $body: String!) { addPullRequestReviewThreadReply(input: {pullRequestReviewThreadId: $id, body: $body}) { comment { id } } }",
			map[string]any{"id": "T", "body": reply}), []string{"variables", "body"}},
	}

	for _, tc := range commentCases {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestProxy()
			p.SetAgentCommentStamper(testStamper)
			got, req := stampRequest(t, p, tc.method, tc.path, tc.body)
			if v := decodeField(t, []byte(got), tc.field...); v != want {
				t.Errorf("%v = %q, want %q", tc.field, v, want)
			}
			if req.ContentLength != int64(len(got)) {
				t.Errorf("ContentLength = %d, body is %d bytes", req.ContentLength, len(got))
			}
			// Sending the stamped body again changes nothing.
			again, _ := stampRequest(t, p, tc.method, tc.path, got)
			if again != got {
				t.Errorf("second pass changed the body:\n%s\n%s", got, again)
			}
		})
	}

	// PR body rewrite via REST - hive-authored PR should be stamped
	t.Run("PR body rewrite via REST (hive-authored)", func(t *testing.T) {
		p := newTestProxyWithPRAuthor(true, false)
		got, req := stampRequest(t, p, "PATCH", "/repos/o/r/pulls/5", mustJSON(t, map[string]any{"body": reply}))
		if v := decodeField(t, []byte(got), "body"); v != want {
			t.Errorf("body = %q, want %q", v, want)
		}
		if req.ContentLength != int64(len(got)) {
			t.Errorf("ContentLength = %d, body is %d bytes", req.ContentLength, len(got))
		}
		// Idempotent
		again, _ := stampRequest(t, p, "PATCH", "/repos/o/r/pulls/5", got)
		if again != got {
			t.Errorf("second pass changed the body:\n%s\n%s", got, again)
		}
	})

	// PR body rewrite via REST - human-authored PR should NOT be stamped
	t.Run("PR body rewrite via REST (human-authored)", func(t *testing.T) {
		p := newTestProxyWithPRAuthor(false, false)
		got, _ := stampRequest(t, p, "PATCH", "/repos/o/r/pulls/5", mustJSON(t, map[string]any{"body": reply}))
		if v := decodeField(t, []byte(got), "body"); v != reply {
			t.Errorf("body was stamped but should not be: %q", v)
		}
	})

	// PR body rewrite via GraphQL - hive-authored PR should be stamped
	t.Run("PR body rewrite via GraphQL (hive-authored)", func(t *testing.T) {
		p := newTestProxyWithPRAuthor(true, true)
		got, req := stampRequest(t, p, "POST", "/graphql", gql("mutation($input: UpdatePullRequestInput!){ updatePullRequest(input:$input){ pullRequest{id} } }",
			map[string]any{"input": map[string]any{"pullRequestId": "P", "body": reply}}))
		if v := decodeField(t, []byte(got), "variables", "input", "body"); v != want {
			t.Errorf("body = %q, want %q", v, want)
		}
		if req.ContentLength != int64(len(got)) {
			t.Errorf("ContentLength = %d, body is %d bytes", req.ContentLength, len(got))
		}
		// Idempotent
		again, _ := stampRequest(t, p, "POST", "/graphql", got)
		if again != got {
			t.Errorf("second pass changed the body:\n%s\n%s", got, again)
		}
	})

	// PR body rewrite via GraphQL - human-authored PR should NOT be stamped
	t.Run("PR body rewrite via GraphQL (human-authored)", func(t *testing.T) {
		p := newTestProxyWithPRAuthor(false, true)
		got, _ := stampRequest(t, p, "POST", "/graphql", gql("mutation($input: UpdatePullRequestInput!){ updatePullRequest(input:$input){ pullRequest{id} } }",
			map[string]any{"input": map[string]any{"pullRequestId": "P", "body": reply}}))
		if v := decodeField(t, []byte(got), "variables", "input", "body"); v != reply {
			t.Errorf("body was stamped but should not be: %q", v)
		}
	})
}

// A PR body rewrite that still carries a trailer (another agent's, an older
// one of the same agent, or a duplicate) ends with exactly one current trailer.
func TestPRBodyRewriteReplacesStaleTrailer(t *testing.T) {
	replacing := func(agent, body string) string {
		var kept []string
		for _, l := range strings.Split(body, "\n") {
			if !strings.HasPrefix(l, "-- hive: agent=") {
				kept = append(kept, l)
			}
		}
		return strings.TrimRight(strings.Join(kept, "\n"), "\n") + "\n\n-- hive: agent=" + agent + " backend=claude model=opus"
	}
	for _, tc := range []struct{ name, body string }{
		{"other agent", "Closes #1\n\n-- hive: agent=scanner backend=bob model=auto"},
		{"stale own trailer", "Closes #1\n\n-- hive: agent=quality backend=claude model=old"},
		{"duplicated", "Closes #1\n\n-- hive: agent=quality backend=claude model=opus\n\n-- hive: agent=scanner backend=bob model=auto"},
	} {
		t.Run(tc.name+" (hive-authored)", func(t *testing.T) {
			p := newTestProxyWithPRAuthor(true, false)
			p.SetAgentCommentStamper(replacing)
			got, _ := stampRequest(t, p, "PATCH", "/repos/o/r/pulls/5", mustJSON(t, map[string]any{"body": tc.body}))
			if v := decodeField(t, []byte(got), "body"); v != "Closes #1\n\n"+stampTestTrailer {
				t.Errorf("body = %q", v)
			}
		})

		t.Run(tc.name+" (human-authored)", func(t *testing.T) {
			p := newTestProxyWithPRAuthor(false, false)
			p.SetAgentCommentStamper(replacing)
			got, _ := stampRequest(t, p, "PATCH", "/repos/o/r/pulls/5", mustJSON(t, map[string]any{"body": tc.body}))
			if v := decodeField(t, []byte(got), "body"); v != tc.body {
				t.Errorf("body should be unchanged for human-authored PR: %q", v)
			}
		})
	}
}

func TestAgentCommentTrailerLeavesOtherWritesAlone(t *testing.T) {
	cases := []struct{ name, method, path, body string }{
		{"PR title-only update", "PATCH", "/repos/o/r/pulls/5", `{"title":"t"}`},
		{"PR create", "POST", "/repos/o/r/pulls", `{"title":"t","body":"b"}`},
		{"issue create", "POST", "/repos/o/r/issues", `{"title":"t","body":"b"}`},
		{"empty review body", "POST", "/repos/o/r/pulls/5/reviews", `{"event":"APPROVE"}`},
		{"non-comment GraphQL", "POST", "/graphql", `{"query":"mutation { createIssue(input:{}) { issue { id } } }","variables":{"body":"b"}}`},
		{"not JSON", "POST", "/repos/o/r/issues/5/comments", `not json`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestProxy()
			p.SetAgentCommentStamper(testStamper)
			if got, _ := stampRequest(t, p, tc.method, tc.path, tc.body); strings.Contains(got, "\n-- hive: agent=") {
				t.Errorf("body was stamped: %s", got)
			}
		})
	}
	t.Run("no stamper installed", func(t *testing.T) {
		p := newTestProxy()
		body := `{"body":"hi"}`
		if got, _ := stampRequest(t, p, "POST", "/repos/o/r/issues/5/comments", body); got != body {
			t.Errorf("got %s", got)
		}
	})
	t.Run("hive's own control-plane caller is not stamped", func(t *testing.T) {
		p := newTestProxy()
		p.SetAgentCommentStamper(testStamper)
		req, _ := http.NewRequest("POST", "https://api.github.com/repos/o/r/issues/5/comments", strings.NewReader(`{"body":"hi"}`))
		if err := p.sanitizeAgentWriteProse(req, internalCallerName, false); err != nil {
			t.Fatal(err)
		}
		if got, _ := io.ReadAll(req.Body); string(got) != `{"body":"hi"}` {
			t.Errorf("got %s", got)
		}
	})
}

// The lookup that finds the pull request's author must send the caller's own
// credential. With HIVE_PROXY_INJECT_GH_AUTH off the proxy holds no lane token,
// so a lookup made for a made-up request went out with no credential, GitHub
// refused it, and `gh pr edit` removed the signature line.
func TestPRBodyRewriteGraphQLLookupUsesCallerCredential(t *testing.T) {
	p := newTestProxyWithPRAuthor(true, true)
	answer := p.graphQLLookup
	var gotURL, gotToken string
	p.graphQLLookup = func(url, token string, body []byte) ([]byte, error) {
		gotURL, gotToken = url, token
		if token == "" {
			return nil, errors.New("401 Requires authentication")
		}
		return answer(url, token, body)
	}
	payload := mustJSON(t, map[string]any{
		"query":     "mutation($input: UpdatePullRequestInput!){ updatePullRequest(input:$input){ pullRequest{id} } }",
		"variables": map[string]any{"input": map[string]any{"pullRequestId": "P", "body": "Closes #1"}},
	})
	req, err := http.NewRequest("POST", "https://api.github.com/graphql", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token caller-token")
	if err := p.sanitizeAgentWriteProse(req, "quality", false); err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(req.Body)
	if v := decodeField(t, got, "variables", "input", "body"); v != "Closes #1\n\n"+stampTestTrailer {
		t.Errorf("body = %q, want the signature line added", v)
	}
	if gotToken != "caller-token" || gotURL != "https://api.github.com/graphql" {
		t.Errorf("lookup used url=%q token=%q, want https://api.github.com/graphql and caller-token", gotURL, gotToken)
	}
}
