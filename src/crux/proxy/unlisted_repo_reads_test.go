package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/agent"
)

func TestRESTReadRepos(t *testing.T) {
	search := func(q string) string { return url.Values{"q": {q}}.Encode() }
	cases := []struct {
		name, method, path, query string
		want                      []string
		ok                        bool
	}{
		{"the reported tree read", "GET", "/repos/pub/image/git/trees/main", "recursive=1", []string{"pub/image"}, true},
		{"repo metadata", "GET", "/repos/pub/image", "", []string{"pub/image"}, true},
		{"git info/refs", "GET", "/pub/image.git/info/refs", "service=git-upload-pack", []string{"pub/image"}, true},
		{"git upload-pack", "POST", "/pub/image.git/git-upload-pack", "", []string{"pub/image"}, true},
		{"git without suffix", "GET", "/pub/image/info/refs", "service=git-upload-pack", []string{"pub/image"}, true},
		{"git upload-pack without suffix", "POST", "/pub/image/git-upload-pack", "", []string{"pub/image"}, true},
		{"a write is not a read", "POST", "/repos/pub/image/issues", "", nil, true},
		{"issue search with repo", "GET", "/search/issues", search("repo:pub/image is:open"), []string{"pub/image"}, true},
		{"code search with two repos", "GET", "/search/code", search(`foo repo:a/b repo:"c/d"`), []string{"a/b", "c/d"}, true},
		{"an excluded repo is not read", "GET", "/search/commits", search("fix -repo:a/b"), nil, true},
		{"keyword search", "GET", "/search/code", search("foo bar"), nil, true},
		{"unbalanced quote", "GET", "/search/issues", search(`x" repo:a/b`), nil, false},
		{"unparseable query", "GET", "/search/issues", "q=a;b", nil, false},
		{"by repository id", "GET", "/repositories/42/contents", "", nil, true},
		{"org repos", "GET", "/orgs/pub/repos", "", nil, true},
	}
	for _, tc := range cases {
		got, ok := restReadRepos(tc.method, tc.path, tc.query)
		if ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: restReadRepos = %v, %v; want %v, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestGraphQLReadRepos(t *testing.T) {
	cases := []struct {
		name, query string
		vars        map[string]any
		want        []string
		ok          bool
	}{
		{"literal", `{repository(owner:"pub",name:"image"){id}}`, nil, []string{"pub/image"}, true},
		{"variables", `query($o:String!,$n:String!){repository(owner:$o,name:$n){id}}`, map[string]any{"o": "pub", "n": "image"}, []string{"pub/image"}, true},
		{"aliased twice", `{a: repository(owner:"o",name:"r"){id} b: repository(owner:"pub",name:"image"){id}}`, nil, []string{"o/r", "pub/image"}, true},
		{"in a fragment", `fragment F on Query{repository(owner:"pub",name:"image"){id}} query{...F}`, nil, []string{"pub/image"}, true},
		{"nested sub-selection has no args", `{repository(owner:"o",name:"r"){issue(number:1){repository{nameWithOwner}}}}`, nil, []string{"o/r"}, true},
		{"search qualifier", `query($q:String!){search(type:ISSUE,query:$q,first:9){issueCount}}`, map[string]any{"q": "repo:pub/image x"}, []string{"pub/image"}, true},
		{"keyword search", `{search(type:REPOSITORY,query:"kubernetes",first:9){repositoryCount}}`, nil, nil, true},
		{"missing variable", `query($o:String!){repository(owner:$o,name:"r"){id}}`, nil, nil, false},
		{"viewer only", `{viewer{login}}`, nil, nil, true},
	}
	for _, tc := range cases {
		req := map[string]any{"query": tc.query}
		if tc.vars != nil {
			req["variables"] = tc.vars
		}
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := graphQLReadRepos(body)
		sort.Strings(got)
		if ok != tc.ok || (tc.ok && !reflect.DeepEqual(got, tc.want)) {
			t.Errorf("%s: graphQLReadRepos = %v, %v; want %v, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
	if _, ok := graphQLReadRepos([]byte("not json")); ok {
		t.Error("an unreadable body must fail closed")
	}
}

func listedOnly(repos ...string) func(string) bool {
	return func(repo string) bool {
		for _, r := range repos {
			if strings.EqualFold(r, repo) {
				return true
			}
		}
		return false
	}
}

func TestUnlistedRepoReadRefusal(t *testing.T) {
	p := newTestProxy()
	if _, refused := p.unlistedRepoReadRefusal("sec-check", []string{"pub/image"}, true); refused {
		t.Error("no predicate installed: nothing may be refused")
	}
	p.SetUnlistedRepoReadPolicy(enforceOnly("sec-check"), listedOnly("org/repo"))
	for _, exempt := range []string{"", internalCallerName, "scanner"} {
		if _, refused := p.unlistedRepoReadRefusal(exempt, []string{"pub/image"}, false); refused {
			t.Errorf("caller %q is not a listed lane and must not be refused", exempt)
		}
	}
	if _, refused := p.unlistedRepoReadRefusal("sec-check", []string{"Org/Repo"}, true); refused {
		t.Error("a listed repo must stay readable")
	}
	reason, refused := p.unlistedRepoReadRefusal("sec-check", []string{"org/repo", "pub/image"}, true)
	if !refused || !strings.Contains(reason, "pub/image") || !strings.Contains(reason, "reference_repos") {
		t.Errorf("an unlisted repo must be refused naming it and reference_repos, got %v %q", refused, reason)
	}
	if reason, refused := p.unlistedRepoReadRefusal("sec-check", nil, false); !refused || reason != unlistedRepoUnknownReason {
		t.Errorf("an unreadable request must fail closed for a listed lane, got %v %q", refused, reason)
	}

	p.SetReferenceRepos([]ReferenceRepoPolicy{{Repo: "pub/image"}})
	if _, refused := p.unlistedRepoReadRefusal("sec-check", []string{"pub/image"}, true); refused {
		t.Error("an installed reference repo must stay readable")
	}

	p.SetUnlistedRepoReadPolicy(enforceOnly("sec-check"), func(string) bool { panic("config fault") })
	if reason, refused := p.unlistedRepoReadRefusal("sec-check", []string{"x/y"}, true); !refused || reason != unlistedRepoUnknownReason {
		t.Errorf("a failed repo predicate must refuse, got %v %q", refused, reason)
	}
	p.SetUnlistedRepoReadPolicy(func(string) bool { panic("config fault") }, listedOnly())
	if reason, refused := p.unlistedRepoReadRefusal("sec-check", []string{"x/y"}, true); !refused || reason != unlistedRepoUnknownReason {
		t.Errorf("a failed lane predicate must refuse, got %v %q", refused, reason)
	}
}

// The reported reads are refused over REST, git and GraphQL for the listed lane.
func TestProxyHTTP_UnlistedRepoReadRefused(t *testing.T) {
	gql := `{"query":"{repository(owner:\"pub\",name:\"image\"){id}}"}`
	for name, request := range map[string]string{
		"gh api tree": "GET /repos/pub/image/git/trees/main?recursive=1 HTTP/1.1\r\nHost: api.github.com\r\n\r\n",
		"search":      "GET /search/code?q=foo+repo%3Apub%2Fimage HTTP/1.1\r\nHost: api.github.com\r\n\r\n",
		"graphql":     fmt.Sprintf("POST /graphql HTTP/1.1\r\nHost: api.github.com\r\nContent-Length: %d\r\n\r\n%s", len(gql), gql),
	} {
		t.Run(name, func(t *testing.T) {
			p := newTestProxy()
			p.SetUnlistedRepoReadPolicy(enforceOnly("sec-check"), listedOnly("org/repo"))
			clientConn, proxyClient := net.Pipe()
			upstreamConn, proxyUpstream := net.Pipe()
			defer clientConn.Close()
			defer upstreamConn.Close()

			go p.proxyHTTP(proxyClient, proxyUpstream, "sec-check", agent.ModeIssuesPRsMerge, agent.AgentCapabilities{})
			go func() { fmt.Fprint(clientConn, request) }()

			raw := readRefusal(t, clientConn)
			if !strings.Contains(raw, "403") || !strings.Contains(raw, "reason="+DenyReasonUnlistedRepo) {
				t.Fatalf("want a 403 with reason=%s, got:\n%s", DenyReasonUnlistedRepo, raw)
			}
		})
	}
}

// An unlisted lane's read, and a listed lane's read of a listed repo, pass.
func TestProxyHTTP_ListedRepoReadsStillRelayed(t *testing.T) {
	for agentName, path := range map[string]string{
		"scanner":   "/repos/pub/image/git/trees/main",
		"sec-check": "/repos/org/repo/contents/README.md",
	} {
		t.Run(agentName, func(t *testing.T) {
			p := newTestProxy()
			p.SetUnlistedRepoReadPolicy(enforceOnly("sec-check"), listedOnly("org/repo"))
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

// git clone through the github.com push-guard relay is refused too.
func TestRelayLanePushGuarded_UnlistedRepoFetchRefused(t *testing.T) {
	p := newTestProxy()
	p.SetUnlistedRepoReadPolicy(enforceOnly("sec-check"), listedOnly("org/repo"))
	clientConn, proxyClient := net.Pipe()
	upstreamConn, proxyUpstream := net.Pipe()
	defer clientConn.Close()
	defer upstreamConn.Close()

	go p.relayLanePushGuarded(proxyClient, proxyUpstream, "github.com", "sec-check")
	go func() {
		fmt.Fprint(clientConn, "GET /pub/image.git/info/refs?service=git-upload-pack HTTP/1.1\r\nHost: github.com\r\n\r\n")
	}()

	raw := readRefusal(t, clientConn)
	if !strings.Contains(raw, "403") || !strings.Contains(raw, "reason="+DenyReasonUnlistedRepo) {
		t.Fatalf("want a 403 with reason=%s, got:\n%s", DenyReasonUnlistedRepo, raw)
	}
}
