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

func TestRESTListsOpenPRs(t *testing.T) {
	search := func(q string) string { return url.Values{"q": {q}}.Encode() }
	cases := []struct {
		name, method, path, query string
		want                      bool
	}{
		{"default state is open", "GET", "/repos/o/r/pulls", "", true},
		{"the reported gh api listing", "GET", "/repos/o/r/pulls", "state=open&per_page=100&page=2", true},
		{"state all", "GET", "/repos/o/r/pulls", "state=all", true},
		{"trailing slash", "GET", "/repos/o/r/pulls/", "", true},
		{"by repository id", "GET", "/repositories/42/pulls", "", true},
		{"enterprise prefix", "GET", "/api/v3/repos/o/r/pulls", "", true},
		{"repeated state", "GET", "/repos/o/r/pulls", "state=closed&state=open", true},
		{"unparseable query", "GET", "/repos/o/r/pulls", "state=closed;state=open", true},
		{"closed pull requests", "GET", "/repos/o/r/pulls", "state=closed", false},
		{"the baseline check's exact lookup", "GET", "/repos/o/r/pulls", "state=open&per_page=100", false},
		{"baseline lookup, repeated params", "GET", "/repos/o/r/pulls", "state=open&state=open&per_page=100&per_page=100", false},
		{"baseline lookup with an extra param", "GET", "/repos/o/r/pulls", "state=open&per_page=100&page=1", true},
		{"baseline shape but per_page widened", "GET", "/repos/o/r/pulls", "state=open&per_page=200", true},
		{"baseline shape but state changed", "GET", "/repos/o/r/pulls", "state=all&per_page=100", true},
		{"lookup by head ref", "GET", "/repos/o/r/pulls", "head=o:branch", false},
		{"head ref with state", "GET", "/repos/o/r/pulls", "head=o:branch&state=open", false},
		{"empty head names no branch", "GET", "/repos/o/r/pulls", "head=", true},
		{"head without a colon is not a lookup", "GET", "/repos/o/r/pulls", "head=zz-no-such-branch", true},
		{"head without a user is not a lookup", "GET", "/repos/o/r/pulls", "head=:branch", true},
		{"head without a branch is not a lookup", "GET", "/repos/o/r/pulls", "head=o:", true},
		{"one malformed head among two", "GET", "/repos/o/r/pulls", "head=o:branch&head=x", true},
		{"one pull request", "GET", "/repos/o/r/pulls/7", "", false},
		{"pull request reviews", "GET", "/repos/o/r/pulls/7/reviews", "", false},
		{"pull request comments", "GET", "/repos/o/r/pulls/comments", "", false},
		{"create review is a write", "POST", "/repos/o/r/pulls", "", false},
		{"repo named pulls", "GET", "/repos/pulls", "", false},

		// The issues collections mix issues and pull requests in, so they
		// enumerate open pull requests too (#27104): refusing only the pulls
		// collections would leave this read open with unrestricted
		// pagination.
		{"issues collection", "GET", "/repos/o/r/issues", "", true},
		{"issues collection paged", "GET", "/repos/o/r/issues", "state=open&per_page=100&page=2", true},
		{"issues collection state all", "GET", "/repos/o/r/issues", "state=all", true},
		{"issues collection by org", "GET", "/orgs/o/issues", "", true},
		{"issues collection by user", "GET", "/user/issues", "", true},
		{"issues collection global", "GET", "/issues", "", true},
		{"issues collection by repository id", "GET", "/repositories/42/issues", "", true},
		{"issues collection enterprise prefix", "GET", "/api/v3/repos/o/r/issues", "", true},
		{"issues collection unparseable query", "GET", "/repos/o/r/issues", "state=closed;state=open", true},
		{"issues collection ignores the head lookup", "GET", "/repos/o/r/issues", "head=o:branch", true},
		{"closed issues collection", "GET", "/repos/o/r/issues", "state=closed", false},
		{"one issue", "GET", "/repos/o/r/issues/7", "", false},
		{"create issue is a write", "POST", "/repos/o/r/issues", "", false},

		{"gh search prs with no terms", "GET", "/search/issues", search("repo:o/r is:pr state:open"), true},
		{"search without a type", "GET", "/search/issues", search("repo:o/r state:open"), true},
		{"search without q", "GET", "/search/issues", "", true},
		{"search with an unbalanced quote", "GET", "/search/issues", search(`x" repo:o/r is:pr`), true},
		{"search with terms", "GET", "/search/issues", search(`"proxy gate" repo:o/r type:pr`), false},
		{"search confined to issues", "GET", "/search/issues", search("repo:o/r is:issue state:open"), false},
		{"search closed", "GET", "/search/issues", search("repo:o/r is:closed"), false},
		{"search merged PRs", "GET", "/search/issues", search("repo:o/r is:pr is:merged"), false},
		{"search PR or issue", "GET", "/search/issues", search("repo:o/r (is:pr OR is:issue)"), true},
	}
	for _, tc := range cases {
		if got := restListsOpenPRs(tc.method, tc.path, tc.query); got != tc.want {
			t.Errorf("%s: restListsOpenPRs = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestGraphQLListsPRs(t *testing.T) {
	cases := []struct {
		name, query string
		want        bool
	}{
		{"gh pr list", `query($o:String!,$r:String!){repository(owner:$o,name:$r){pullRequests(first:30,states:OPEN){nodes{number}}}}`, true},
		{"aliased", `{repository(owner:"o",name:"r"){x: pullRequests(first:1){totalCount}}}`, true},
		{"in a fragment", `fragment F on Repository{pullRequests(first:1){totalCount}} query{repository(owner:"o",name:"r"){...F}}`, true},
		{"search", `query($q:String!){search(type:ISSUE,query:$q,first:9){issueCount}}`, true},
		{"unterminated string", `{repository(owner:"o`, true},
		{"gh pr view", `{repository(owner:"o",name:"r"){pullRequest(number:7){title}}}`, false},
		{"issues", `{repository(owner:"o",name:"r"){issues(first:1){totalCount}}}`, false},
		{"only a word in a string", `{repository(owner:"o",name:"pullRequests"){id}}`, false},
		{"alias and variable names", `query($pullRequests:Int!){repository(owner:"o",name:"r"){prs: pullRequest(number:$pullRequests){title}}}`, false},
	}
	for _, tc := range cases {
		body, err := json.Marshal(map[string]string{"query": tc.query})
		if err != nil {
			t.Fatal(err)
		}
		if got := graphQLListsPRs(body); got != tc.want {
			t.Errorf("%s: graphQLListsPRs = %v, want %v", tc.name, got, tc.want)
		}
	}
	if !graphQLListsPRs([]byte("not json")) {
		t.Error("an unreadable body must fail closed")
	}
}

func TestPRListingRefusal(t *testing.T) {
	p := newTestProxy()
	if _, refused := p.prListingRefusal("guide"); refused {
		t.Error("no predicate installed: nothing may be refused")
	}
	p.SetPRListingBlockedFunc(func(string) bool { return true })
	for _, exempt := range []string{"", internalCallerName} {
		if _, refused := p.prListingRefusal(exempt); refused {
			t.Errorf("caller %q is not a lane and must not be refused", exempt)
		}
	}
	p.SetPRListingBlockedFunc(func(string) bool { panic("config fault") })
	if reason, refused := p.prListingRefusal("guide"); !refused || reason != prListingUnknownReason {
		t.Errorf("a failed predicate must refuse without naming a lane setting, got %v %q", refused, reason)
	}
}

// The same listing is refused over REST and GraphQL for the listed lane, the
// REST issues collections return pull requests too, and a lane listed only
// under block_pr_listing is still refused when the issue gate's classifier
// also matches the request.
func TestProxyHTTP_PRListingRefused(t *testing.T) {
	gql := `{"query":"{repository(owner:\"org\",name:\"repo\"){pullRequests(first:9){nodes{number}}}}"}`
	gqlSearch := `{"query":"query($q:String!){search(type:ISSUE,query:$q,first:9){issueCount}}"}`
	prSearch := "GET /search/issues?q=" + url.QueryEscape("repo:org/repo is:pr state:open") + " HTTP/1.1\r\nHost: api.github.com\r\n\r\n"
	for name, request := range map[string]string{
		"rest":                   "GET /repos/org/repo/pulls?state=open HTTP/1.1\r\nHost: api.github.com\r\n\r\n",
		"escaped path":           "GET /repos/org/repo/p%75lls HTTP/1.1\r\nHost: api.github.com\r\n\r\n",
		"rest issues collection": "GET /repos/org/repo/issues?state=open&per_page=100&page=2 HTTP/1.1\r\nHost: api.github.com\r\n\r\n",
		"graphql":                fmt.Sprintf("POST /graphql HTTP/1.1\r\nHost: api.github.com\r\nContent-Length: %d\r\n\r\n%s", len(gql), gql),
		"rest search overlap":    prSearch,
		"graphql search overlap": fmt.Sprintf("POST /graphql HTTP/1.1\r\nHost: api.github.com\r\nContent-Length: %d\r\n\r\n%s", len(gqlSearch), gqlSearch),
	} {
		t.Run(name, func(t *testing.T) {
			p := newTestProxy()
			p.SetPRListingBlockedFunc(enforceOnly("guide"))
			clientConn, proxyClient := net.Pipe()
			upstreamConn, proxyUpstream := net.Pipe()
			defer clientConn.Close()
			defer upstreamConn.Close()

			go p.proxyHTTP(proxyClient, proxyUpstream, "guide", agent.ModeIssuesPRsMerge, agent.AgentCapabilities{})
			go func() { fmt.Fprint(clientConn, request) }()

			raw := readRefusal(t, clientConn)
			if !strings.Contains(raw, "403") || !strings.Contains(raw, "reason="+DenyReasonPRListing) {
				t.Fatalf("want a 403 with reason=%s, got:\n%s", DenyReasonPRListing, raw)
			}
		})
	}
}

// An unlisted lane's listing, a listed lane's read of one pull request, and
// the baseline check's exact lookup pass.
func TestProxyHTTP_PRReadsStillRelayed(t *testing.T) {
	for name, tc := range map[string]struct {
		agent, path string
	}{
		"unlisted lane lists":  {"scanner", "/repos/org/repo/pulls"},
		"one pull request":     {"guide", "/repos/org/repo/pulls/7"},
		"baseline lookup":      {"guide", "/repos/org/repo/pulls?state=open&per_page=100"},
		"closed pull requests": {"guide", "/repos/org/repo/pulls?state=closed"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newTestProxy()
			p.SetPRListingBlockedFunc(enforceOnly("guide"))
			clientConn, proxyClient := net.Pipe()
			upstreamConn, proxyUpstream := net.Pipe()
			defer clientConn.Close()
			defer upstreamConn.Close()

			go p.proxyHTTP(proxyClient, proxyUpstream, tc.agent, agent.ModeAdvisory, agent.AgentCapabilities{})
			go func() {
				fmt.Fprintf(clientConn, "GET %s HTTP/1.1\r\nHost: api.github.com\r\n\r\n", tc.path)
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

// The two read gates stay independent (#27104): a lane listed only under
// block_issue_listing keeps the PR reads this PR leaves to block_pr_listing,
// and a lane listed only under block_pr_listing keeps the issue reads that
// cannot return an open pull request (the GraphQL issues connection, a
// closed REST issues collection). Its open REST issues collection is
// refused, because that collection mixes pull requests in. The classifier
// overlaps (a qualifier-only search, a GraphQL `search`) are still refused
// for a lane listed under either gate: the PR-gate side of those cases
// lives in TestProxyHTTP_PRListingRefused.
func TestProxyHTTP_ListingGatesStayIndependent(t *testing.T) {
	gqlRequest := func(query string) string {
		body, err := json.Marshal(map[string]string{"query": query})
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("POST /graphql HTTP/1.1\r\nHost: api.github.com\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	}
	for name, tc := range map[string]struct {
		install func(*GitHubProxy)
		request string
	}{
		// issue-listed only: the PR listings block_pr_listing governs pass.
		"issue lane lists pull requests": {
			func(p *GitHubProxy) { p.SetIssueListingBlockedFunc(enforceOnly("guide")) },
			"GET /repos/org/repo/pulls?state=all HTTP/1.1\r\nHost: api.github.com\r\n\r\n",
		},
		"issue lane qualifier-only PR search": {
			func(p *GitHubProxy) { p.SetIssueListingBlockedFunc(enforceOnly("guide")) },
			"GET /search/issues?q=" + url.QueryEscape("repo:org/repo is:pr state:open") + " HTTP/1.1\r\nHost: api.github.com\r\n\r\n",
		},
		"issue lane graphql pullRequests": {
			func(p *GitHubProxy) { p.SetIssueListingBlockedFunc(enforceOnly("guide")) },
			gqlRequest(`{repository(owner:"org",name:"repo"){pullRequests(first:9){nodes{number}}}}`),
		},
		// pr-listed only: the issue reads that cannot return an open pull
		// request pass; the open REST issues collection does not (it mixes
		// pull requests in), and its refusal lives in
		// TestProxyHTTP_PRListingRefused.
		"pr lane closed issues": {
			func(p *GitHubProxy) { p.SetPRListingBlockedFunc(enforceOnly("guide")) },
			"GET /repos/org/repo/issues?state=closed HTTP/1.1\r\nHost: api.github.com\r\n\r\n",
		},
		"pr lane graphql issues": {
			func(p *GitHubProxy) { p.SetPRListingBlockedFunc(enforceOnly("guide")) },
			gqlRequest(`{repository(owner:"org",name:"repo"){issues(first:9){nodes{number}}}}`),
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newTestProxy()
			tc.install(p)
			clientConn, proxyClient := net.Pipe()
			upstreamConn, proxyUpstream := net.Pipe()
			defer clientConn.Close()
			defer upstreamConn.Close()

			go p.proxyHTTP(proxyClient, proxyUpstream, "guide", agent.ModeAdvisory, agent.AgentCapabilities{})
			go func() { fmt.Fprint(clientConn, tc.request) }()
			go answerOnce(upstreamConn, 200)

			resp, err := http.ReadResponse(bufio.NewReader(clientConn), nil)
			if err != nil {
				t.Fatalf("read response: %v", err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Errorf("status = %d, want 200: the two listing gates are independent opt-ins", resp.StatusCode)
			}
		})
	}
}
