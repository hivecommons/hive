package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// labelGuardProxy is a test proxy whose REST lookup answers current (the
// item's labels) for a labels URL, prs for a pulls URL and o/r itself for
// the repository lookup, and whose GraphQL
// lookup answers nodes. Calls are counted per kind.
type labelGuardProxy struct {
	*GitHubProxy
	restCalls, graphQLCalls int32
}

func newLabelGuardProxy(current, prs string, nodes func(ids []string) string) *labelGuardProxy {
	lp := &labelGuardProxy{GitHubProxy: newTestProxy()}
	lp.referenceLookup = func(url, token string) ([]byte, error) {
		atomic.AddInt32(&lp.restCalls, 1)
		if strings.Contains(url, "/pulls?") {
			return []byte(prs), nil
		}
		if strings.HasSuffix(url, "/repos/o/r") {
			return []byte(personPRRepoJSON), nil
		}
		return []byte(current), nil
	}
	lp.graphQLLookup = func(url, token string, body []byte) ([]byte, error) {
		atomic.AddInt32(&lp.graphQLCalls, 1)
		var q struct {
			Variables struct {
				IDs []string `json:"ids"`
			} `json:"variables"`
		}
		if err := json.Unmarshal(body, &q); err != nil {
			return nil, err
		}
		return []byte(nodes(q.Variables.IDs)), nil
	}
	return lp
}

func restReq(method, path, body string) *http.Request {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r, _ := http.NewRequest(method, "https://api.github.com"+path, rd)
	return r
}

// Bypass 3 (self-granted exemption), REST: a lane cannot add, set or remove
// a merge-method/* label in any of the shapes GitHub accepts.
func TestLaneRESTWriteRefusalMergeMethodLabel(t *testing.T) {
	plain := `[{"name":"kind/bug"}]`
	exempt := `[{"name":"kind/bug"},{"name":"merge-method/merge"}]`
	cases := []struct {
		name, method, path, body, current string
		refused                           bool
	}{
		{"add object list", "POST", "/repos/o/r/issues/42/labels", `{"labels":["merge-method/merge"]}`, plain, true},
		{"add bare list", "POST", "/repos/o/r/issues/42/labels", `["Merge-Method/Merge"]`, plain, true},
		{"add name objects", "POST", "/repos/o/r/issues/42/labels", `{"labels":[{"name":"merge-method/merge"}]}`, plain, true},
		{"add other label", "POST", "/repos/o/r/issues/42/labels", `{"labels":["kind/bug"]}`, plain, false},
		{"add unreadable body", "POST", "/repos/o/r/issues/42/labels", `{`, plain, true},
		{"set without it, item has it", "PUT", "/repos/o/r/issues/42/labels", `{"labels":["kind/bug"]}`, exempt, true},
		{"set without it, item lacks it", "PUT", "/repos/o/r/issues/42/labels", `{"labels":["kind/bug"]}`, plain, false},
		{"remove it", "DELETE", "/repos/o/r/issues/42/labels/merge-method/merge", "", plain, true},
		{"remove another label", "DELETE", "/repos/o/r/issues/42/labels/kind/bug", "", exempt, false},
		{"clear, item has it", "DELETE", "/repos/o/r/issues/42/labels", "", exempt, true},
		{"clear, item lacks it", "DELETE", "/repos/o/r/issues/42/labels", "", plain, false},
		{"edit adds it", "PATCH", "/repos/o/r/issues/42", `{"labels":["merge-method/merge"]}`, plain, true},
		{"edit replaces it away", "PATCH", "/repos/o/r/issues/42", `{"labels":["kind/bug"]}`, exempt, true},
		{"edit without labels", "PATCH", "/repos/o/r/issues/42", `{"title":"merge-method/merge in prose"}`, exempt, false},
		{"edit unreadable body", "PATCH", "/repos/o/r/issues/42", `nope`, plain, true},
		{"create with it", "POST", "/repos/o/r/issues", `{"title":"t","labels":["merge-method/merge"]}`, plain, true},
		{"create without it", "POST", "/repos/o/r/issues", `{"title":"t","labels":["kind/bug"]}`, plain, false},
		{"GHE prefix", "POST", "/api/v3/repos/o/r/issues/42/labels", `["merge-method/merge"]`, plain, true},
		{"comment mentioning it", "POST", "/repos/o/r/issues/42/comments", `{"body":"add merge-method/merge"}`, plain, false},
		{"unmodelled labels path", "POST", "/repos/o/r/issues/42/labels.json", `["kind/bug"]`, plain, true},
		{"labels path with query", "POST", "/repos/o/r/issues/42/labels?labels[]=merge-method/merge", `[]`, plain, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lp := newLabelGuardProxy(tc.current, `[]`, nil)
			req := restReq(tc.method, tc.path, tc.body)
			reason, refused, _ := lp.laneRESTWriteRefusal(req, "scanner")
			if refused != tc.refused {
				t.Fatalf("refused = %v (%q), want %v", refused, reason, tc.refused)
			}
			if refused && laneWriteDenyCode(reason) != DenyReasonMergeMethodLabel {
				t.Fatalf("code = %q for %q, want %q", laneWriteDenyCode(reason), reason, DenyReasonMergeMethodLabel)
			}
			if tc.body != "" {
				fwd, _ := io.ReadAll(req.Body)
				if string(fwd) != tc.body {
					t.Fatalf("body not restored: %q", fwd)
				}
			}
			if _, refused, _ := lp.laneRESTWriteRefusal(restReq(tc.method, tc.path, tc.body), internalCallerName); refused {
				t.Fatal("the hive's own label writes must not be refused")
			}
		})
	}
}

// The current-labels lookup fails closed.
func TestLaneRESTWriteRefusalLabelLookupFails(t *testing.T) {
	full := make([]string, laneLabelPage)
	for i := range full {
		full[i] = fmt.Sprintf(`{"name":"l%d"}`, i)
	}
	for name, setup := range map[string]func(*GitHubProxy){
		"error": func(p *GitHubProxy) {
			p.referenceLookup = func(string, string) ([]byte, error) { return nil, errors.New("GitHub answered 502") }
		},
		"unreadable": func(p *GitHubProxy) {
			p.referenceLookup = func(string, string) ([]byte, error) { return []byte(`{`), nil }
		},
		"full page": func(p *GitHubProxy) {
			p.referenceLookup = func(string, string) ([]byte, error) { return []byte("[" + strings.Join(full, ",") + "]"), nil }
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newTestProxy()
			setup(p)
			reason, refused, _ := p.laneRESTWriteRefusal(restReq("DELETE", "/repos/o/r/issues/42/labels", ""), "scanner")
			if !refused || !strings.Contains(reason, "could not confirm") {
				t.Fatalf("got %v %q, want a fail-closed refusal", refused, reason)
			}
		})
	}
}

// Oversized or content-encoded label bodies are refused, and an oversized
// one closes the connection (the rest of it is still unread).
func TestLaneRESTWriteRefusalUncheckableBody(t *testing.T) {
	p := newTestProxy()
	big := restReq("POST", "/repos/o/r/issues", `{"body":"`+strings.Repeat("x", laneWriteBodyLimit)+`"}`)
	if _, refused, closeConn := p.laneRESTWriteRefusal(big, "scanner"); !refused || !closeConn {
		t.Fatalf("oversized body: refused=%v closeConn=%v, want both", refused, closeConn)
	}
	gz := restReq("POST", "/repos/o/r/issues/1/labels", `x`)
	gz.Header.Set("Content-Encoding", "gzip")
	if _, refused, _ := p.laneRESTWriteRefusal(gz, "scanner"); !refused {
		t.Fatal("a content-encoded label body must be refused")
	}
}

// REST DELETE of a person's PR head ref is held to the push rule.
func TestLaneRESTWriteRefusalHeadRefDelete(t *testing.T) {
	lp := newLabelGuardProxy(`[]`, personPRJSON, nil)
	reason, refused, _ := lp.laneRESTWriteRefusal(restReq("DELETE", "/repos/o/r/git/refs/heads/x", ""), "scanner")
	if !refused || laneWriteDenyCode(reason) != DenyReasonPushPersonPR || !strings.Contains(reason, "#42") {
		t.Fatalf("got %v %q, want a person's-PR refusal", refused, reason)
	}
	mine := newLabelGuardProxy(`[]`, `[]`, nil)
	if _, refused, _ := mine.laneRESTWriteRefusal(restReq("DELETE", "/repos/o/r/git/refs/heads/mine", ""), "scanner"); refused {
		t.Fatal("deleting a branch with no PR must pass")
	}
	if _, refused, _ := mine.laneRESTWriteRefusal(restReq("DELETE", "/repos/o/r/git/refs/tags/v1", ""), "scanner"); refused {
		t.Fatal("deleting a tag must pass")
	}
	if _, refused, _ := mine.laneRESTWriteRefusal(nil, "scanner"); refused {
		t.Fatal("a nil request must pass")
	}
}

// guardGraphQLBody renders a GraphQL request body.
func guardGraphQLBody(query string, vars map[string]any) []byte {
	b, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
	return b
}

// nodeAnswer answers a nodes query from a fixed id -> node JSON table; an id
// missing from it resolves to null.
func nodeAnswer(table map[string]string) func([]string) string {
	return func(ids []string) string {
		parts := make([]string, len(ids))
		for i, id := range ids {
			if n, ok := table[id]; ok {
				parts[i] = n
			} else {
				parts[i] = "null"
			}
		}
		return `{"data":{"nodes":[` + strings.Join(parts, ",") + `]}}`
	}
}

var guardNodes = map[string]string{
	"LA_merge":  `{"__typename":"Label","id":"LA_merge","name":"merge-method/merge"}`,
	"LA_bug":    `{"__typename":"Label","id":"LA_bug","name":"kind/bug"}`,
	"PR_exempt": `{"__typename":"PullRequest","id":"PR_exempt","labels":{"totalCount":1,"nodes":[{"name":"merge-method/merge"}]}}`,
	"PR_plain":  `{"__typename":"PullRequest","id":"PR_plain","labels":{"totalCount":1,"nodes":[{"name":"kind/bug"}]}}`,
	"PR_many":   `{"__typename":"PullRequest","id":"PR_many","labels":{"totalCount":101,"nodes":[]}}`,
	"REF_x":     `{"__typename":"Ref","id":"REF_x","name":"x","prefix":"refs/heads/","repository":{"nameWithOwner":"o/r"}}`,
	"REF_tag":   `{"__typename":"Ref","id":"REF_tag","name":"v1","prefix":"refs/tags/","repository":{"nameWithOwner":"o/r"}}`,
	"R_o_r":     `{"__typename":"Repository","id":"R_o_r","nameWithOwner":"o/r"}`,
}

// Bypass 3, GraphQL: the label mutations are held to the same rule, with the
// label ids resolved by a nodes query. GraphQL ref writes onto a person's PR
// branch are refused like a push.
func TestLaneGraphQLRefusal(t *testing.T) {
	cases := []struct {
		name  string
		query string
		vars  map[string]any
		code  string // "" = allowed
	}{
		{"add exemption label", `mutation($i:AddLabelsToLabelableInput!){addLabelsToLabelable(input:$i){clientMutationId}}`,
			map[string]any{"i": map[string]any{"labelableId": "PR_plain", "labelIds": []string{"LA_bug", "LA_merge"}}}, DenyReasonMergeMethodLabel},
		{"add other label", `mutation{addLabelsToLabelable(input:{labelableId:"PR_plain",labelIds:["LA_bug"]}){clientMutationId}}`, nil, ""},
		{"aliased add", `mutation{x: addLabelsToLabelable(input:{labelableId:"PR_plain",labelIds:["LA_merge"]}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"fragment add", `mutation{...F} fragment F on Mutation{addLabelsToLabelable(input:{labelableId:"PR_plain",labelIds:["LA_merge"]}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"remove exemption label", `mutation{removeLabelsFromLabelable(input:{labelableId:"PR_exempt",labelIds:["LA_merge"]}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"clear exempt PR", `mutation{clearLabelsFromLabelable(input:{labelableId:"PR_exempt"}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"clear plain PR", `mutation{clearLabelsFromLabelable(input:{labelableId:"PR_plain"}){clientMutationId}}`, nil, ""},
		{"clear PR with too many labels", `mutation{clearLabelsFromLabelable(input:{labelableId:"PR_many"}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"updatePullRequest sets it", `mutation{updatePullRequest(input:{pullRequestId:"PR_plain",labelIds:["LA_merge"]}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"updatePullRequest drops it", `mutation{updatePullRequest(input:{pullRequestId:"PR_exempt",labelIds:["LA_bug"]}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"updatePullRequest title only", `mutation{updatePullRequest(input:{pullRequestId:"PR_exempt",title:"t"}){clientMutationId}}`, nil, ""},
		{"updatePullRequest sets it via variable", `mutation($in:UpdatePullRequestInput!){updatePullRequest(input:$in){clientMutationId}}`,
			map[string]any{"in": map[string]any{"pullRequestId": "PR_plain", "labelIds": []string{"LA_merge"}}}, DenyReasonMergeMethodLabel},
		{"updateIssue sets it via variable", `mutation($in:UpdateIssueInput!){updateIssue(input:$in){clientMutationId}}`,
			map[string]any{"in": map[string]any{"id": "PR_plain", "labelIds": []string{"LA_merge"}}}, DenyReasonMergeMethodLabel},
		{"createIssue with it via variable", `mutation($in:CreateIssueInput!){createIssue(input:$in){clientMutationId}}`,
			map[string]any{"in": map[string]any{"repositoryId": "R_o_r", "title": "t", "labelIds": []string{"LA_merge"}}}, DenyReasonMergeMethodLabel},
		{"updatePullRequest title via variable", `mutation($in:UpdatePullRequestInput!){updatePullRequest(input:$in){clientMutationId}}`,
			map[string]any{"in": map[string]any{"pullRequestId": "PR_exempt", "title": "t"}}, ""},
		{"updateIssue sets it", `mutation{updateIssue(input:{id:"PR_plain",labelIds:["LA_merge"]}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"createIssue with it", `mutation{createIssue(input:{repositoryId:"R_o_r",title:"t",labelIds:["LA_merge"]}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"createLabel named it", `mutation{createLabel(input:{repositoryId:"R_o_r",name:"merge-method/merge",color:"fff"}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"updateLabel renames to it", `mutation{updateLabel(input:{id:"LA_bug",name:"merge-method/merge"}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"updateLabel renames it away", `mutation{updateLabel(input:{id:"LA_merge",name:"x"}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"deleteLabel it", `mutation{deleteLabel(input:{id:"LA_merge"}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"unmodelled label-keyed input", `mutation{futureLabeler(input:{subjectId:"PR_plain",labelNames:["merge-method/merge"]}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"comment mentioning label", `mutation{addComment(input:{subjectId:"PR_plain",body:"please add the merge-method/merge label"}){clientMutationId}}`, nil, ""},
		{"commit on person branch by name", `mutation{createCommitOnBranch(input:{branch:{repositoryNameWithOwner:"o/r",branchName:"x"},expectedHeadOid:"abc",message:{headline:"h"}}){clientMutationId}}`, nil, DenyReasonPushPersonPR},
		{"commit on person branch by ref id", `mutation{createCommitOnBranch(input:{branch:{id:"REF_x"},expectedHeadOid:"abc",message:{headline:"h"}}){clientMutationId}}`, nil, DenyReasonPushPersonPR},
		{"commit with no branch", `mutation{createCommitOnBranch(input:{expectedHeadOid:"abc"}){clientMutationId}}`, nil, DenyReasonPushPersonPR},
		{"updateRef person branch", `mutation{updateRef(input:{refId:"REF_x",oid:"abc",force:true}){clientMutationId}}`, nil, DenyReasonPushPersonPR},
		{"deleteRef person branch", `mutation{deleteRef(input:{refId:"REF_x"}){clientMutationId}}`, nil, DenyReasonPushPersonPR},
		{"updateRef tag", `mutation{updateRef(input:{refId:"REF_tag",oid:"abc"}){clientMutationId}}`, nil, ""},
		{"updateRefs person branch", `mutation{updateRefs(input:{repositoryId:"R_o_r",refUpdates:[{name:"refs/heads/x",afterOid:"abc"}]}){clientMutationId}}`, nil, DenyReasonPushPersonPR},
		{"mergeBranch into person branch", `mutation{mergeBranch(input:{repositoryId:"R_o_r",base:"x",head:"main"}){clientMutationId}}`, nil, DenyReasonPushPersonPR},
		{"unresolved ref", `mutation{updateRef(input:{refId:"REF_gone",oid:"abc"}){clientMutationId}}`, nil, DenyReasonPushPersonPR},
		{"unresolved label", `mutation{addLabelsToLabelable(input:{labelableId:"PR_plain",labelIds:["LA_gone"]}){clientMutationId}}`, nil, DenyReasonMergeMethodLabel},
		{"query only", `query{viewer{login}}`, nil, ""},
		{"commit names both a tag id and a person branch", `mutation{createCommitOnBranch(input:{branch:{id:"REF_tag",repositoryNameWithOwner:"o/r",branchName:"x"},expectedHeadOid:"abc",message:{headline:"h"}}){clientMutationId}}`, nil, DenyReasonPushPersonPR},
		{"mergeBranch heads/ spelling", `mutation{mergeBranch(input:{repositoryId:"R_o_r",base:"heads/x",head:"main"}){clientMutationId}}`, nil, DenyReasonPushPersonPR},
		{"updateRefs tag", `mutation{updateRefs(input:{repositoryId:"R_o_r",refUpdates:[{name:"refs/tags/v1",afterOid:"abc"}]}){clientMutationId}}`, nil, ""},
		{"unparseable guarded mutation", `mutation{updateRef(input:{refId:"REF_x"`, nil, DenyReasonPushPersonPR},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lp := newLabelGuardProxy(`[]`, personPRJSON, nodeAnswer(guardNodes))
			reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", guardGraphQLBody(tc.query, tc.vars))
			got := ""
			if reason != "" {
				got = laneWriteDenyCode(reason)
			}
			if got != tc.code {
				t.Fatalf("code = %q (%q), want %q", got, reason, tc.code)
			}
		})
	}
}

// The GraphQL guard skips the hive itself and unidentified callers, never
// parses an unrelated mutation, and fails closed when the node lookup fails.
func TestLaneGraphQLRefusalScopeAndFailures(t *testing.T) {
	add := guardGraphQLBody(`mutation{addLabelsToLabelable(input:{labelableId:"PR_plain",labelIds:["LA_merge"]}){clientMutationId}}`, nil)
	lp := newLabelGuardProxy(`[]`, `[]`, nodeAnswer(guardNodes))
	for _, agentName := range []string{"", internalCallerName} {
		if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), agentName, add); reason != "" {
			t.Fatalf("caller %q refused: %q", agentName, reason)
		}
	}
	if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", []byte(`{`)); reason != "" {
		t.Fatalf("an unreadable body is left to GraphQLAllowed, got %q", reason)
	}
	unrelated := guardGraphQLBody(`mutation{addComment(input:{subjectId:"X",body:"hi"}){clientMutationId}}`, nil)
	if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", unrelated); reason != "" {
		t.Fatalf("an unrelated mutation was refused: %q", reason)
	}
	if lp.graphQLCalls != 0 {
		t.Fatalf("graphQL lookups = %d, want 0", lp.graphQLCalls)
	}

	for name, answer := range map[string]func([]string) string{
		"errors":     func([]string) string { return `{"errors":[{"message":"nope"}],"data":{"nodes":[]}}` },
		"short":      func([]string) string { return `{"data":{"nodes":[]}}` },
		"unreadable": func([]string) string { return `{` },
		"wrong id":   func([]string) string { return `{"data":{"nodes":[{"__typename":"Label","id":"LA_other","name":"x"}]}}` },
	} {
		t.Run(name, func(t *testing.T) {
			bad := newLabelGuardProxy(`[]`, `[]`, answer)
			if reason := bad.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", add); !strings.Contains(reason, "could not confirm") {
				t.Fatalf("a failed node lookup must refuse, got %q", reason)
			}
		})
	}
	failing := newTestProxy()
	failing.graphQLLookup = func(string, string, []byte) ([]byte, error) { return nil, errors.New("GitHub answered 502") }
	if reason := failing.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", add); !strings.Contains(reason, "502") {
		t.Fatalf("a lookup error must refuse and say why, got %q", reason)
	}
	ids := make([]string, graphQLNodesLimit+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("LA_%d", i)
	}
	many := guardGraphQLBody(`mutation($i:[ID!]!){addLabelsToLabelable(input:{labelableId:"PR_plain",labelIds:$i}){clientMutationId}}`, map[string]any{"i": ids})
	if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", many); !strings.Contains(reason, "could not confirm") {
		t.Fatalf("too many ids must refuse, got %q", reason)
	}
}

// The node lookup goes to the forge's GraphQL endpoint and is bounded by the
// policy-seam timeout.
func TestGraphQLLookupEndpointAndTimeout(t *testing.T) {
	gh := restReq("POST", "/graphql", "")
	if got := graphQLEndpoint(gh); got != "https://api.github.com/graphql" {
		t.Fatalf("github endpoint = %q", got)
	}
	ghe, _ := http.NewRequest(http.MethodPost, "https://ghe.example.com/api/graphql", nil)
	if got := graphQLEndpoint(ghe); got != "https://ghe.example.com/api/graphql" {
		t.Fatalf("GHE endpoint = %q", got)
	}

	prev := referenceLookupTimeout
	referenceLookupTimeout = 50 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() {
		close(release)
		referenceLookupTimeout = prev
	})
	p := newTestProxy()
	p.graphQLLookup = func(string, string, []byte) ([]byte, error) {
		<-release
		return nil, nil
	}
	if _, err := p.graphQLLookupOrDefault()("u", "t", nil); err == nil {
		t.Fatal("a lookup that never answers must time out with an error")
	}
	panicky := newTestProxy()
	panicky.graphQLLookup = func(string, string, []byte) ([]byte, error) { panic("boom") }
	if _, err := panicky.graphQLLookupOrDefault()("u", "t", nil); err == nil {
		t.Fatal("a lookup that panics must answer an error")
	}
}

// Through the MITM loop, a lane's GraphQL addLabelsToLabelable of the
// exemption label is refused with merge_method_label and never forwarded.
func TestProxyHTTPHostGraphQLExemptionLabelRefused(t *testing.T) {
	lp := newLabelGuardProxy(`[]`, `[]`, nodeAnswer(guardNodes))
	h := newPushSignoffLoopHarnessForHost(t, lp.GitHubProxy, "api.github.com")
	body := guardGraphQLBody(`mutation{addLabelsToLabelable(input:{labelableId:"PR_plain",labelIds:["LA_merge"]}){clientMutationId}}`, nil)
	go func() {
		_, _ = fmt.Fprintf(h.client, "POST /graphql HTTP/1.1\r\nHost: api.github.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	}()
	resp := h.readResponse(t)
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(ProxyDenialHeader) != DenyReasonMergeMethodLabel {
		t.Fatalf("status = %d, reason = %q; want 403 %s", resp.StatusCode, resp.Header.Get(ProxyDenialHeader), DenyReasonMergeMethodLabel)
	}
	select {
	case <-h.forwarded:
		t.Fatal("refused GraphQL write was forwarded upstream")
	case <-time.After(100 * time.Millisecond):
	}
}

// Through the MITM loop, a lane's REST add of the exemption label is refused.
func TestProxyHTTPHostRESTExemptionLabelRefused(t *testing.T) {
	lp := newLabelGuardProxy(`[]`, `[]`, nil)
	h := newPushSignoffLoopHarnessForHost(t, lp.GitHubProxy, "api.github.com")
	body := `{"labels":["merge-method/merge"]}`
	go func() {
		_, _ = fmt.Fprintf(h.client, "POST /repos/o/r/issues/42/labels HTTP/1.1\r\nHost: api.github.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	}()
	resp := h.readResponse(t)
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(ProxyDenialHeader) != DenyReasonMergeMethodLabel {
		t.Fatalf("status = %d, reason = %q; want 403 %s", resp.StatusCode, resp.Header.Get(ProxyDenialHeader), DenyReasonMergeMethodLabel)
	}
}

// App bot identity fail-closed (#19545): while the hive is App-authored but
// the bot's user id is unresolved, pushes are refused rather than checked
// without the App noreply identity; a lookup that panics counts as pending.
func TestPushSignoffRefusalAppBotPending(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	body := laneCommitPush(t)
	pending := func() (int64, string) { return AppBotIdentityPending, "hive[bot]" }
	reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", pending)
	if !refused || reason != appBotPendingText {
		t.Fatalf("pending App bot: refused=%v reason=%q", refused, reason)
	}

	p := newTestProxy()
	p.SetAppBotIdentityFunc(func() (int64, string) { panic("client not ready") })
	if id, _ := p.pushAppBotIdentity()(); id != AppBotIdentityPending {
		t.Fatalf("a panicking App bot lookup answered %d, want pending", id)
	}
	if _, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", p.pushAppBotIdentity()); !refused {
		t.Fatal("a panicking App bot lookup must refuse the push")
	}

	none := func() (int64, string) { return 0, "" }
	if reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", none); refused {
		t.Fatalf("a hive with no App bot must not refuse: %q", reason)
	}
}

func TestAppBotPushIdentity(t *testing.T) {
	called := false
	resolved := func() int64 { called = true; return 280983584 }
	if id, login := AppBotPushIdentity(false, resolved, "hive[bot]"); id != 0 || login != "" || called {
		t.Fatalf("not App-authored: %d %q (lookup called=%v)", id, login, called)
	}
	if id, login := AppBotPushIdentity(true, resolved, "hive[bot]"); id != 280983584 || login != "hive[bot]" {
		t.Fatalf("resolved: %d %q", id, login)
	}
	if id, _ := AppBotPushIdentity(true, func() int64 { return 0 }, "hive[bot]"); id != AppBotIdentityPending {
		t.Fatalf("unresolved: %d, want pending", id)
	}
	if id, _ := AppBotPushIdentity(true, nil, "hive[bot]"); id != AppBotIdentityPending {
		t.Fatalf("no resolver: %d, want pending", id)
	}
}

// The guard's helpers.
func TestLaneWriteGuardHelpers(t *testing.T) {
	if !isMergeMethodLabel("  Merge-Method/Squash ") || isMergeMethodLabel("merge-method") || isMergeMethodLabel("kind/merge-method/x") {
		t.Fatal("isMergeMethodLabel must match the merge-method/ prefix only")
	}
	got := jsonStrings(map[string]any{"labels": []any{"a", map[string]any{"name": "b"}}, "n": 1.0})
	if len(got) != 2 {
		t.Fatalf("jsonStrings = %v", got)
	}
	keyed := labelKeyedStrings(map[string]any{"body": "merge-method/merge", "input": map[string]any{"labelNames": []any{"x"}}})
	if len(keyed) != 1 || keyed[0] != "x" {
		t.Fatalf("labelKeyedStrings = %v", keyed)
	}
	if !bytes.Contains([]byte(laneLabelRefusalText("merge-method/merge")), []byte("merge-method/merge")) {
		t.Fatal("refusal must name the label")
	}
}

// GitHub and the proxy must read the same GraphQL document: case-variant or
// duplicate top-level keys, stringified variables and a URL query string are
// refused before any gate judges the body.
func TestGraphQLBodyAmbiguity(t *testing.T) {
	plain := restReq("POST", "/graphql", "")
	for name, tc := range map[string]struct {
		body    string
		refused bool
	}{
		"plain":               {`{"query":"query{viewer{login}}","variables":{"a":1},"operationName":null}`, false},
		"null variables":      {`{"query":"query{viewer{login}}","variables":null}`, false},
		"case-variant key":    {`{"query":"mutation{x}","Query":"query{viewer{login}}"}`, true},
		"duplicate key":       {`{"query":"mutation{x}","query":"query{viewer{login}}"}`, true},
		"variables cased":     {`{"query":"q","Variables":{}}`, true},
		"operationName cased": {`{"query":"q","OperationName":"A"}`, true},
		"string variables":    {`{"query":"q","variables":"{\"in\":{}}"}`, true},
		"other keys ignored":  {`{"query":"q","extensions":{"x":1}}`, false},
		"not an object":       {`[1]`, false},
		"unreadable":          {`{`, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := graphQLBodyAmbiguity(plain, []byte(tc.body)); (got != "") != tc.refused {
				t.Fatalf("refusal = %q, refused want %v", got, tc.refused)
			}
		})
	}
	withQuery, _ := http.NewRequest(http.MethodPost, "https://api.github.com/graphql?query=mutation", nil)
	if graphQLBodyAmbiguity(withQuery, []byte(`{"query":"q"}`)) == "" {
		t.Fatal("a GraphQL request with a URL query string must be refused")
	}
}

// Through the MITM loop, a case-variant query key is refused as graphql_denied.
func TestProxyHTTPHostGraphQLCaseVariantKeyRefused(t *testing.T) {
	lp := newLabelGuardProxy(`[]`, `[]`, nodeAnswer(guardNodes))
	h := newPushSignoffLoopHarnessForHost(t, lp.GitHubProxy, "api.github.com")
	body := `{"query":"mutation{addLabelsToLabelable(input:{labelableId:\"PR_plain\",labelIds:[\"LA_merge\"]}){clientMutationId}}","Query":"query{viewer{login}}"}`
	go func() {
		_, _ = fmt.Fprintf(h.client, "POST /graphql HTTP/1.1\r\nHost: api.github.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	}()
	resp := h.readResponse(t)
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(ProxyDenialHeader) != DenyReasonGraphQL {
		t.Fatalf("status = %d, reason = %q; want 403 %s", resp.StatusCode, resp.Header.Get(ProxyDenialHeader), DenyReasonGraphQL)
	}
}

// Legacy-format node ids (#20638): GitHub answers them with the object's
// next-format id at the same position, so a legacy id whose answer has the
// type it encodes resolves; a null node, a type mismatch or a changed
// next-format id still refuses.
func TestLaneGraphQLRefusalLegacyNodeIDs(t *testing.T) {
	legacyRef := "MDM6UmVmMTI5NjI2OTpyZWZzL2hlYWRzL3g=" // 03:Ref1296269:refs/heads/x
	legacyTag := "MDM6UmVmMTI5NjI2OTpyZWZzL3RhZ3MvdjE=" // 03:Ref1296269:refs/tags/v1
	table := map[string]string{
		legacyRef: guardNodes["REF_x"],
		legacyTag: guardNodes["REF_tag"],
	}
	updateRef := func(id string) []byte {
		return guardGraphQLBody(`mutation($i:ID!){updateRef(input:{refId:$i,oid:"abc"}){clientMutationId}}`, map[string]any{"i": id})
	}

	// A legacy tag id resolves, so the write passes (it was refused before).
	lp := newLabelGuardProxy(`[]`, personPRJSON, nodeAnswer(table))
	if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", updateRef(legacyTag)); reason != "" {
		t.Fatalf("a legacy tag ref id must resolve and pass, got %q", reason)
	}
	// A legacy id of a person's PR branch resolves and is refused as one.
	if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", updateRef(legacyRef)); !strings.Contains(reason, "#42") {
		t.Fatalf("a legacy ref id of a person's PR branch must be refused as such, got %q", reason)
	}

	for name, node := range map[string]string{
		"null node":  "null",
		"other type": `{"__typename":"Label","id":"LA_x","name":"x"}`,
		"no id":      `{"__typename":"Ref","name":"v1","prefix":"refs/tags/","repository":{"nameWithOwner":"o/r"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			bad := newLabelGuardProxy(`[]`, `[]`, nodeAnswer(map[string]string{legacyTag: node}))
			if reason := bad.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", updateRef(legacyTag)); !strings.Contains(reason, "could not confirm") {
				t.Fatalf("an unresolved legacy id must refuse, got %q", reason)
			}
		})
	}
	// A next-format id answered with a different id is not a format change.
	swapped := newLabelGuardProxy(`[]`, `[]`, nodeAnswer(map[string]string{"REF_y": guardNodes["REF_tag"]}))
	if reason := swapped.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", updateRef("REF_y")); !strings.Contains(reason, "could not confirm") {
		t.Fatalf("a different next-format id must refuse, got %q", reason)
	}
}

func TestLegacyNodeType(t *testing.T) {
	for id, want := range map[string]string{
		"MDEwOlJlcG9zaXRvcnkxMjk2MjY5":         "Repository",
		"MDM6UmVmMTI5NjI2OTpyZWZzL2hlYWRzL3g=": "Ref",
		"REF_kwDOABCD":                         "",
		"PR_plain":                             "",
		"":                                     "",
	} {
		got, ok := legacyNodeType(id)
		if got != want || ok != (want != "") {
			t.Errorf("legacyNodeType(%q) = %q, %v; want %q", id, got, ok, want)
		}
	}
}
