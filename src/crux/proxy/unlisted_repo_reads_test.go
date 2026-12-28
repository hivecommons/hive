package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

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
		{"GHE tree read", "GET", "/api/v3/repos/pub/image/git/trees/main", "", []string{"pub/image"}, true},
		{"GHE repo metadata", "GET", "/api/v3/repos/pub/image", "", []string{"pub/image"}, true},
		{"GHE write is not a read", "POST", "/api/v3/repos/pub/image/issues", "", nil, true},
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
		{"organization repository", `{organization(login:"pub"){repository(name:"image"){id}}}`, nil, []string{"pub/image"}, true},
		{"user repository in a fragment", `query($l:String!){user(login:$l){... on User{repository(name:"image"){id}}}}`, map[string]any{"l": "pub"}, []string{"pub/image"}, true},
		{"owner not named", `{viewer{repository(name:"image"){id}}}`, nil, nil, false},
		{"too deep to read", strings.Repeat("{relay", 40) + `{repository(owner:"pub",name:"image"){id}}` + strings.Repeat("}", 40), nil, nil, false},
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
		got, _, ok := graphQLReadRepos(body)
		sort.Strings(got)
		if ok != tc.ok || (tc.ok && !reflect.DeepEqual(got, tc.want)) {
			t.Errorf("%s: graphQLReadRepos = %v, %v; want %v, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
	if _, _, ok := graphQLReadRepos([]byte("not json")); ok {
		t.Error("an unreadable body must fail closed")
	}
}

// A search not confined to named repositories may select metadata only: its
// hits can be in any repository, and the selection can descend into contents.
func TestGraphQLUnlistedRepoReadRefusal_OpenSearch(t *testing.T) {
	const blob = `object(expression:"HEAD:Dockerfile"){... on Blob{text}}`
	cases := []struct {
		name, query string
		refused     string // the field the refusal names; "" when allowed
	}{
		{"repository contents", `{search(type:REPOSITORY,query:"image",first:1){nodes{... on Repository{` + blob + `}}}}`, "object"},
		{"contents through an issue", `{search(type:ISSUE,query:"image",first:1){edges{node{... on Issue{repository{` + blob + `}}}}}}`, "object"},
		{"contents through a named fragment", `fragment F on Repository{name x:` + blob + `} query{search(type:REPOSITORY,query:"image",first:1){nodes{...F}}}`, "object"},
		{"repositories of an owner", `{search(type:USER,query:"pub",first:1){nodes{... on User{repositories(first:1){nodes{name}}}}}}`, "repositories"},
		{"OR widens the qualifier", `{search(type:ISSUE,query:"repo:org/repo x OR image",first:1){nodes{... on Issue{repository{` + blob + `}}}}}`, "object"},
		{"NOT inverts the qualifier", `{search(type:ISSUE,query:"NOT repo:org/repo",first:1){nodes{... on Issue{comments(first:1){nodes{body}}}}}}`, "comments"},
		{"user search ignores the qualifier", `{search(type:USER,query:"repo:org/repo",first:1){nodes{... on User{repositories(first:1){totalCount}}}}}`, "repositories"},
		{"metadata", `{search(type:ISSUE,query:"image",first:9){issueCount pageInfo{endCursor} nodes{__typename ... on Issue{number title url author{login} labels(first:3){nodes{name}} repository{nameWithOwner}}}}}`, ""},
		{"confined to a listed repo", `{search(type:ISSUE,query:"repo:org/repo is:pr image",first:1){nodes{... on PullRequest{files(first:9){nodes{path}}}}}}`, ""},
	}
	p := newTestProxy()
	p.SetUnlistedRepoReadPolicy(enforceOnly("sec-check"), listedOnly("org/repo"))
	for _, tc := range cases {
		body, err := json.Marshal(map[string]any{"query": tc.query})
		if err != nil {
			t.Fatal(err)
		}
		reason, refused := p.graphQLUnlistedRepoReadRefusal("sec-check", body)
		want := ""
		if tc.refused != "" {
			want = openSearchReason(tc.refused)
		}
		if refused != (tc.refused != "") || reason != want {
			t.Errorf("%s: refusal = %v %q; want %q", tc.name, refused, reason, want)
		}
		if reason, refused := p.graphQLUnlistedRepoReadRefusal("scanner", body); refused {
			t.Errorf("%s: an unlisted lane was refused: %q", tc.name, reason)
		}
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

// On a GitHub Enterprise host the relay carries the API too: REST reads under
// /api/v3 and GraphQL at /api/graphql are held to the same policy.
func TestRelayLanePushGuarded_UnlistedRepoGHEAPIRefused(t *testing.T) {
	RegisterGitHubHost(gheGuardTestHost)
	t.Cleanup(func() { unregisterGitHubHost(gheGuardTestHost) })
	post := func(body string) string {
		return fmt.Sprintf("POST /api/graphql HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", gheGuardTestHost, len(body), body)
	}
	for name, request := range map[string]string{
		"rest":        "GET /api/v3/repos/pub/image/git/trees/main?recursive=1 HTTP/1.1\r\nHost: " + gheGuardTestHost + "\r\n\r\n",
		"graphql":     post(`{"query":"{repository(owner:\"pub\",name:\"image\"){id}}"}`),
		"open search": post(`{"query":"{search(type:REPOSITORY,query:\"image\",first:1){nodes{... on Repository{object(expression:\"HEAD:x\"){id}}}}}"}`),
	} {
		t.Run(name, func(t *testing.T) {
			p := newTestProxy()
			p.SetUnlistedRepoReadPolicy(enforceOnly("scanner"), listedOnly("org/repo"))
			client, _, _ := gheGuardRelay(t, p)
			go func() { _, _ = fmt.Fprint(client, request) }()
			raw := readRefusal(t, client)
			if !strings.Contains(raw, "403") || !strings.Contains(raw, "reason="+DenyReasonUnlistedRepo) {
				t.Fatalf("want a 403 with reason=%s, got:\n%s", DenyReasonUnlistedRepo, raw)
			}
		})
	}
}

// A GraphQL read the gate allows reaches the enterprise host with its body.
func TestRelayLanePushGuarded_ListedRepoGHEGraphQLRelayed(t *testing.T) {
	RegisterGitHubHost(gheGuardTestHost)
	t.Cleanup(func() { unregisterGitHubHost(gheGuardTestHost) })
	p := newTestProxy()
	p.SetUnlistedRepoReadPolicy(enforceOnly("scanner"), listedOnly("org/repo"))
	client, upstream, _ := gheGuardRelay(t, p)
	want := `{"query":"{repository(owner:\"org\",name:\"repo\"){id}}"}`
	go func() {
		_, _ = fmt.Fprintf(client, "POST /api/graphql HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", gheGuardTestHost, len(want), want)
	}()
	req, err := http.ReadRequest(bufio.NewReader(upstream))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(req.Body)
	if err != nil || string(got) != want {
		t.Fatalf("forwarded body = %q, %v; want %q", got, err, want)
	}
}

// The full chain holds a GitHub Enterprise host's REST and GraphQL reads to
// the policy too: its GraphQL branch matches only /graphql, not /api/graphql.
func TestProxyHTTPHost_UnlistedRepoGHEAPIRefused(t *testing.T) {
	RegisterGitHubHost(gheGuardTestHost)
	t.Cleanup(func() { unregisterGitHubHost(gheGuardTestHost) })
	post := func(body string) string {
		return fmt.Sprintf("POST /api/graphql HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", gheGuardTestHost, len(body), body)
	}
	for _, tc := range []struct {
		name, request string
		unlisted      bool // refused by this gate, not by another one
	}{
		{"rest", "GET /api/v3/repos/pub/image/contents/x HTTP/1.1\r\nHost: " + gheGuardTestHost + "\r\n\r\n", true},
		{"graphql", post(`{"query":"{repository(owner:\"pub\",name:\"image\"){id}}"}`), true},
		{"open search", post(`{"query":"{search(type:REPOSITORY,query:\"image\",first:1){nodes{... on Repository{object(expression:\"HEAD:x\"){id}}}}}"}`), true},
		{"unreadable", post(`not json`), true},
		// The mode table has no rule for POST /api/graphql, so the chain
		// still refuses this one, but not as an unlisted repository.
		{"graphql listed repo", post(`{"query":"{repository(owner:\"org\",name:\"repo\"){id}}"}`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestProxy()
			p.SetUnlistedRepoReadPolicy(enforceOnly("sec-check"), listedOnly("org/repo"))
			client, proxyClient := net.Pipe()
			upstream, proxyUpstream := net.Pipe()
			defer client.Close()
			defer upstream.Close()
			_ = client.SetDeadline(time.Now().Add(laneRelayTestTimeout))

			go p.proxyHTTPHost(proxyClient, proxyUpstream, gheGuardTestHost, "sec-check", agent.ModeIssuesPRsMerge, agent.AgentCapabilities{})
			go func() { _, _ = fmt.Fprint(client, tc.request) }()

			raw := readRefusal(t, client)
			if !strings.Contains(raw, "403") {
				t.Fatalf("want a 403, got:\n%s", raw)
			}
			if got := strings.Contains(raw, "reason="+DenyReasonUnlistedRepo); got != tc.unlisted {
				t.Errorf("reason=%s present = %v, want %v:\n%s", DenyReasonUnlistedRepo, got, tc.unlisted, raw)
			}
		})
	}
}
