package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/agent"
)

func TestRESTListsOpenIssues(t *testing.T) {
	search := func(q string) string { return url.Values{"q": {q}}.Encode() }
	cases := []struct {
		name, method, path, query string
		want                      bool
	}{
		{"the reported bypass", "GET", "/repos/o/config/issues", "state=open&per_page=100", true},
		{"default state is open", "GET", "/repos/o/r/issues", "", true},
		{"state all", "GET", "/repos/o/r/issues", "state=all", true},
		{"trailing slash", "GET", "/repos/o/r/issues/", "", true},
		{"by repository id", "GET", "/repositories/42/issues", "", true},
		{"enterprise prefix", "GET", "/api/v3/repos/o/r/issues", "", true},
		{"own issues", "GET", "/issues", "", true},
		{"org issues", "GET", "/orgs/o/issues", "", true},
		{"repeated state", "GET", "/repos/o/r/issues", "state=closed&state=open", true},
		{"unparseable query", "GET", "/repos/o/r/issues", "state=closed;state=open", true},
		{"closed issues", "GET", "/repos/o/r/issues", "state=closed", false},
		{"one issue", "GET", "/repos/o/r/issues/7", "", false},
		{"issue comments", "GET", "/repos/o/r/issues/7/comments", "", false},
		{"baseline check's PR listing", "GET", "/repos/o/r/pulls", "state=open&per_page=100", false},
		{"create issue is a write", "POST", "/repos/o/r/issues", "", false},
		{"repo named issues", "GET", "/repos/o/issues", "", false},

		{"search by qualifiers only", "GET", "/search/issues", search("repo:o/r is:issue state:open"), true},
		{"search with exclusion only", "GET", "/search/issues", search("repo:o/r -label:x -foo"), true},
		{"search without q", "GET", "/search/issues", "", true},
		{"search PR or issue", "GET", "/search/issues", search("repo:o/r (is:pr OR is:issue)"), true},
		{"search spaced qualifier value", "GET", "/search/issues", search(`repo:o/r label:"help wanted"`), true},
		{"search with an unbalanced quote", "GET", "/search/issues", search(`x" repo:o/r is:open`), true},
		{"search with terms", "GET", "/search/issues", search(`"proxy gate" repo:o/r type:issue`), false},
		{"search closed", "GET", "/search/issues", search("repo:o/r is:closed"), false},
		{"search PRs", "GET", "/search/issues", search("repo:o/r type:pr state:open author:me"), false},
	}
	for _, tc := range cases {
		if got := restListsOpenIssues(tc.method, tc.path, tc.query); got != tc.want {
			t.Errorf("%s: restListsOpenIssues = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestGraphQLListsIssues(t *testing.T) {
	cases := []struct {
		name, query string
		want        bool
	}{
		{"gh issue list", `query($o:String!,$r:String!){repository(owner:$o,name:$r){issues(first:30,states:OPEN){nodes{number}}}}`, true},
		{"aliased", `{repository(owner:"o",name:"r"){x: issues(first:1){totalCount}}}`, true},
		{"in a fragment", `fragment F on Repository{issues(first:1){totalCount}} query{repository(owner:"o",name:"r"){...F}}`, true},
		{"search", `query($q:String!){search(type:ISSUE,query:$q,first:9){issueCount}}`, true},
		{"unterminated string", `{repository(owner:"o`, true},
		{"gh issue view", `{repository(owner:"o",name:"r"){issue: issueOrPullRequest(number:7){... on Issue{title}}}}`, false},
		{"pull requests", `{repository(owner:"o",name:"r"){pullRequests(first:1){nodes{number}}}}`, false},
		{"only a word in a string", `{repository(owner:"o",name:"issues"){id}}`, false},
		{"alias and variable names", `query($issues:Int!){repository(owner:"o",name:"r"){issues: issue(number:$issues){title}}}`, false},
	}
	for _, tc := range cases {
		body, err := json.Marshal(map[string]string{"query": tc.query})
		if err != nil {
			t.Fatal(err)
		}
		if got := graphQLListsIssues(body); got != tc.want {
			t.Errorf("%s: graphQLListsIssues = %v, want %v", tc.name, got, tc.want)
		}
	}
	if !graphQLListsIssues([]byte("not json")) {
		t.Error("an unreadable body must fail closed")
	}
}

func TestIssueListingRefusal(t *testing.T) {
	p := newTestProxy()
	if _, refused := p.issueListingRefusal("guide"); refused {
		t.Error("no predicate installed: nothing may be refused")
	}
	p.SetIssueListingBlockedFunc(func(string) bool { return true })
	for _, exempt := range []string{"", internalCallerName} {
		if _, refused := p.issueListingRefusal(exempt); refused {
			t.Errorf("caller %q is not a lane and must not be refused", exempt)
		}
	}
	p.SetIssueListingBlockedFunc(func(string) bool { panic("config fault") })
	if reason, refused := p.issueListingRefusal("guide"); !refused || reason != issueListingUnknownReason {
		t.Errorf("a failed predicate must refuse without naming a lane setting, got %v %q", refused, reason)
	}
}

// The same listing is refused over REST and GraphQL for the listed lane.
func TestProxyHTTP_IssueListingRefused(t *testing.T) {
	gql := `{"query":"{repository(owner:\"org\",name:\"repo\"){issues(first:9){nodes{number}}}}"}`
	for name, request := range map[string]string{
		"rest":         "GET /repos/org/repo/issues?state=open HTTP/1.1\r\nHost: api.github.com\r\n\r\n",
		"escaped path": "GET /repos/org/repo/iss%75es HTTP/1.1\r\nHost: api.github.com\r\n\r\n",
		"graphql":      fmt.Sprintf("POST /graphql HTTP/1.1\r\nHost: api.github.com\r\nContent-Length: %d\r\n\r\n%s", len(gql), gql),
	} {
		t.Run(name, func(t *testing.T) {
			p := newTestProxy()
			p.SetIssueListingBlockedFunc(enforceOnly("guide"))
			clientConn, proxyClient := net.Pipe()
			upstreamConn, proxyUpstream := net.Pipe()
			defer clientConn.Close()
			defer upstreamConn.Close()

			go p.proxyHTTP(proxyClient, proxyUpstream, "guide", agent.ModeIssuesPRsMerge, agent.AgentCapabilities{})
			go func() { fmt.Fprint(clientConn, request) }()

			raw := readRefusal(t, clientConn)
			if !strings.Contains(raw, "403") || !strings.Contains(raw, "reason="+DenyReasonIssueListing) {
				t.Fatalf("want a 403 with reason=%s, got:\n%s", DenyReasonIssueListing, raw)
			}
		})
	}
}

// An unlisted lane's listing, and a listed lane's read of one issue, pass.
func TestProxyHTTP_IssueReadsStillRelayed(t *testing.T) {
	for agentName, path := range map[string]string{
		"scanner": "/repos/org/repo/issues",
		"guide":   "/repos/org/repo/issues/7",
	} {
		t.Run(agentName, func(t *testing.T) {
			p := newTestProxy()
			p.SetIssueListingBlockedFunc(enforceOnly("guide"))
			clientConn, proxyClient := net.Pipe()
			upstreamConn, proxyUpstream := net.Pipe()
			defer clientConn.Close()
			defer upstreamConn.Close()

			go p.proxyHTTP(proxyClient, proxyUpstream, agentName, agent.ModeAdvisory, agent.AgentCapabilities{})
			go func() {
				fmt.Fprintf(clientConn, "GET %s HTTP/1.1\r\nHost: api.github.com\r\n\r\n", path)
			}()
			go answerOnce(upstreamConn, 200)

			resp, err := http.ReadResponse(bufio.NewReader(clientConn), nil)
			if err != nil {
				t.Fatalf("read response: %v", err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Errorf("status = %d, want 200", resp.StatusCode)
			}
		})
	}
}
