package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func labelReq(method, path, body string) *http.Request {
	r, _ := http.NewRequest(method, "https://api.github.com"+path, strings.NewReader(body))
	return r
}

// A lane may not add or remove merge-method/* labels over REST; other label
// writes pass with their body restored.
func TestLaneMergeMethodLabelRESTRefusal(t *testing.T) {
	cases := []struct {
		name, method, path, body string
		refused                  bool
	}{
		{"add object form", "POST", "/repos/o/r/issues/42/labels", `{"labels":["merge-method/merge"]}`, true},
		{"add bare array", "POST", "/repos/o/r/issues/42/labels", `["kind/bug","Merge-Method/merge"]`, true},
		{"add name objects", "POST", "/repos/o/r/issues/42/labels", `{"labels":[{"name":"merge-method/squash"}]}`, true},
		{"remove by name", "DELETE", "/repos/o/r/issues/42/labels/merge-method/merge", ``, true},
		{"issue edit sets labels", "PATCH", "/repos/o/r/issues/42", `{"labels":["merge-method/merge"]}`, true},
		{"unreadable add body", "POST", "/repos/o/r/issues/42/labels", `{`, true},
		{"other label add", "POST", "/repos/o/r/issues/42/labels", `{"labels":["kind/bug"]}`, false},
		{"other label remove", "DELETE", "/repos/o/r/issues/42/labels/kind%2Fbug", ``, false},
		{"issue edit without labels", "PATCH", "/repos/o/r/issues/42", `{"title":"merge-method/merge in a title"}`, false},
		{"remove every label", "DELETE", "/repos/o/r/issues/42/labels", ``, false},
		{"comment", "POST", "/repos/o/r/issues/42/comments", `{"body":"merge-method/merge"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := labelReq(tc.method, tc.path, tc.body)
			reason, refused := laneMergeMethodLabelRESTRefusal(req, "scanner")
			if refused != tc.refused {
				t.Fatalf("refused = %v (%q), want %v", refused, reason, tc.refused)
			}
			if !refused {
				if fwd, _ := io.ReadAll(req.Body); string(fwd) != tc.body {
					t.Fatalf("body not restored: %q", fwd)
				}
			}
			if _, refused := laneMergeMethodLabelRESTRefusal(labelReq(tc.method, tc.path, tc.body), internalCallerName); refused {
				t.Fatal("the hive's own label write must pass")
			}
		})
	}
}

func labelGraphQLBody(query string, vars map[string]any) []byte {
	b := scopeGraphQLBody(query, vars)
	return b
}

// A lane GraphQL mutation whose labelIds resolve to a merge-method/* label is
// refused; a lookup that fails or cannot resolve an id refuses (fail closed).
func TestGraphQLMergeMethodLabelRefusal(t *testing.T) {
	add := `mutation($id:ID!,$labels:[ID!]!){addLabelsToLabelable(input:{labelableId:$id,labelIds:$labels}){clientMutationId}}`
	names := map[string]string{"LA_mm": "merge-method/merge", "LA_bug": "kind/bug"}
	cases := []struct {
		name    string
		body    []byte
		lookup  labelNameLookupFunc
		refused bool
		calls   int
	}{
		{name: "adds merge-method", body: labelGraphQLBody(add, map[string]any{"id": "PR_1", "labels": []string{"LA_bug", "LA_mm"}}), refused: true, calls: 1},
		{name: "updatePullRequest literal ids", body: labelGraphQLBody(`mutation{updatePullRequest(input:{pullRequestId:"PR_1",labelIds:["LA_mm"]}){clientMutationId}}`, nil), refused: true, calls: 1},
		{name: "other label", body: labelGraphQLBody(add, map[string]any{"id": "PR_1", "labels": []string{"LA_bug"}}), calls: 1},
		{name: "unknown id", body: labelGraphQLBody(add, map[string]any{"id": "PR_1", "labels": []string{"LA_gone"}}), refused: true, calls: 1},
		{name: "lookup fails", body: labelGraphQLBody(add, map[string]any{"id": "PR_1", "labels": []string{"LA_bug"}}), lookup: func(string, string, []string) (map[string]string, error) {
			return nil, errors.New("GitHub answered 502")
		}, refused: true, calls: 0},
		{name: "lookup panics", body: labelGraphQLBody(add, map[string]any{"id": "PR_1", "labels": []string{"LA_bug"}}), lookup: func(string, string, []string) (map[string]string, error) {
			panic("down")
		}, refused: true, calls: 0},
		{name: "mutation without labels", body: labelGraphQLBody(`mutation{addComment(input:{subjectId:"PR_1",body:"x"}){clientMutationId}}`, nil)},
		{name: "query", body: labelGraphQLBody(`query{node(id:"PR_1"){id} labelIds: viewer{login}}`, nil)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestProxy()
			calls := 0
			p.labelNameLookup = tc.lookup
			if tc.lookup == nil {
				p.labelNameLookup = func(endpoint, token string, ids []string) (map[string]string, error) {
					calls++
					if endpoint != "https://api.github.com/graphql" {
						return nil, fmt.Errorf("endpoint %q", endpoint)
					}
					out := map[string]string{}
					for _, id := range ids {
						if n, ok := names[id]; ok {
							out[id] = n
						}
					}
					return out, nil
				}
			}
			req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/graphql", bytes.NewReader(tc.body))
			reason, refused := p.graphQLMergeMethodLabelRefusal(req, "scanner", tc.body)
			if refused != tc.refused {
				t.Fatalf("refused = %v (%q), want %v", refused, reason, tc.refused)
			}
			if calls != tc.calls {
				t.Fatalf("lookups = %d, want %d", calls, tc.calls)
			}
			if _, refused := p.graphQLMergeMethodLabelRefusal(req, internalCallerName, tc.body); refused {
				t.Fatal("the hive's own mutation must pass")
			}
		})
	}
}

func TestGraphQLEndpoint(t *testing.T) {
	for host, want := range map[string]string{
		"api.github.com":  "https://api.github.com/graphql",
		"ghe.example.com": "https://ghe.example.com/api/graphql",
	} {
		req, _ := http.NewRequest(http.MethodPost, "https://"+host+"/graphql", nil)
		if got := graphQLEndpoint(req); got != want {
			t.Errorf("graphQLEndpoint(%s) = %q, want %q", host, got, want)
		}
	}
}

// Through the MITM loop, a lane REST write of merge-method/merge is refused
// with the merge_method_label reason and never reaches GitHub.
func TestProxyHTTPHostLaneMergeMethodLabelRefused(t *testing.T) {
	h := newPushSignoffLoopHarnessFor(t, newTestProxy())
	body := `{"labels":["merge-method/merge"]}`
	go func() {
		_, _ = fmt.Fprintf(h.client, "POST /repos/o/r/issues/42/labels HTTP/1.1\r\nHost: api.github.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	}()
	resp := h.readResponse(t)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	if got := resp.Header.Get(ProxyDenialHeader); got != DenyReasonMergeMethodLabel {
		t.Fatalf("%s = %q, want %q", ProxyDenialHeader, got, DenyReasonMergeMethodLabel)
	}
	select {
	case <-h.forwarded:
		t.Fatal("refused label write was forwarded upstream")
	case <-time.After(100 * time.Millisecond):
	}
}
