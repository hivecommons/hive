package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// scopeUpstream fakes GitHub for scope tests: pub/* repos are public, priv/*
// are private (so visible only to the read token), gone/* do not exist, and
// every other path answers 200.
func scopeUpstream(h *relayHarness) {
	h.relay.dial = func(host string) (net.Conn, error) {
		h.dials.Add(1)
		client, server := net.Pipe()
		go func() {
			defer func() { _ = server.Close() }()
			br := bufio.NewReader(server)
			for {
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				h.mu.Lock()
				h.upstream = append(h.upstream, req)
				h.mu.Unlock()
				status, body := http.StatusOK, "ok"
				switch p := req.URL.Path; {
				case p == "/repos/pub/r" || p == "/repositories/7":
					body = `{"private":false,"full_name":"pub/r"}`
				case p == "/repos/priv/a" || p == "/repos/priv/b":
					body = `{"private":true,"full_name":"` + strings.TrimPrefix(p, "/repos/") + `"}`
				case strings.HasPrefix(p, "/repos/gone/"):
					status, body = http.StatusNotFound, `{"message":"Not Found"}`
				case p == "/repositories/9":
					body = `{"private":true,"full_name":"priv/a"}`
				}
				resp := &http.Response{StatusCode: status, ProtoMajor: 1, ProtoMinor: 1, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: req}
				setRelayTestResponseHeaders(resp.Header)
				if err := resp.Write(server); err != nil {
					return
				}
			}
		}()
		return client, nil
	}
}

func enrollScopedKey(t *testing.T, r *SandboxReadRelay, repos ...string) (string, func()) {
	t.Helper()
	proxyURL, _, rel, err := r.EnrollScoped("deps", repos)
	if err != nil {
		t.Fatal(err)
	}
	userinfo, _, _ := strings.Cut(strings.TrimPrefix(proxyURL, "https://"), "@")
	return userinfo, rel
}

func TestSandboxReadScopeRESTAllowDenyAndPublic(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return testReadToken, nil })
	scopeUpstream(h)
	user, release := enrollScopedKey(t, h.relay, "priv/a")
	defer release()

	for _, c := range []struct {
		host, path string
		want       int
	}{
		{"api.github.com", "/repos/priv/a/pulls/1", 200},     // in scope
		{"api.github.com", "/repos/PRIV/A/issues", 200},      // case-insensitive
		{"api.github.com", "/repos/pub/r/pulls/1", 200},      // public, out of scope
		{"api.github.com", "/repositories/7/pulls/1", 200},   // public by id (rename redirect)
		{"api.github.com", "/rate_limit", 200},               // repo free
		{"api.github.com", "/repos/priv/b/pulls/1", 403},     // private, out of scope
		{"api.github.com", "/repositories/9/pulls/1", 200},   // private by id but in scope
		{"api.github.com", "/repos/gone/x/pulls/1", 403},     // not readable
		{"api.github.com", "/search/code?q=secret", 403},     // not tied to one repo
		{"api.github.com", "/orgs/priv/repos", 403},          // listing
		{"api.github.com", "/repos/priv%2Fb/x/pulls/1", 403}, // encoded owner
		{"raw.githubusercontent.com", "/priv/a/main/f.go", 200},
		{"raw.githubusercontent.com", "/priv/b/main/f.go", 403},
		{"github.com", "/priv/b.git/info/refs?service=git-upload-pack", 403},
		{"github.com", "/priv/a.git/info/refs?service=git-upload-pack", 200},
	} {
		tc, _ := h.connect(t, user, c.host+":443")
		resp := roundTrip(t, tc, "GET", c.host, c.path, nil)
		if resp.StatusCode != c.want {
			t.Errorf("GET %s%s = %d, want %d", c.host, c.path, resp.StatusCode, c.want)
		}
	}
	for _, r := range h.seen() {
		if strings.Contains(r.URL.Path, "priv/b/pulls") || strings.HasPrefix(r.URL.Path, "/search") {
			t.Errorf("refused request reached GitHub: %s", r.URL.Path)
		}
	}
}

func TestSandboxReadScopeCacheNeverServesAcrossScopes(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return testReadToken, nil })
	scopeUpstream(h)
	userA, relA := enrollScopedKey(t, h.relay, "priv/a")
	defer relA()
	userB, relB := enrollScopedKey(t, h.relay, "priv/b")
	defer relB()

	tcA, _ := h.connect(t, userA, "api.github.com:443")
	for i := 0; i < 2; i++ {
		if resp := roundTrip(t, tcA, "GET", "api.github.com", "/repos/priv/a/issues/1", nil); resp.StatusCode != 200 {
			t.Fatalf("in-scope read = %d", resp.StatusCode)
		}
	}
	tcB, _ := h.connect(t, userB, "api.github.com:443")
	resp := roundTrip(t, tcB, "GET", "api.github.com", "/repos/priv/a/issues/1", nil)
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(sandboxReadCacheHeader) != "" {
		t.Fatalf("a Job outside the scope got %d cache=%q for a cached private response", resp.StatusCode, resp.Header.Get(sandboxReadCacheHeader))
	}
}

func TestSandboxReadScopeEmptyScopeIsPublicOnly(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return testReadToken, nil })
	scopeUpstream(h)
	user, release := enrollScopedKey(t, h.relay)
	defer release()
	tc, _ := h.connect(t, user, "api.github.com:443")
	if resp := roundTrip(t, tc, "GET", "api.github.com", "/repos/pub/r/pulls/1", nil); resp.StatusCode != 200 {
		t.Fatalf("public read = %d", resp.StatusCode)
	}
	tc, _ = h.connect(t, user, "api.github.com:443")
	if resp := roundTrip(t, tc, "GET", "api.github.com", "/repos/priv/a/pulls/1", nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("private read with empty scope = %d, want 403", resp.StatusCode)
	}
}

func TestSandboxReadScopeVisibilityLookupFailureIsRetryableNotAllow(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return testReadToken, nil })
	h.relay.dial = func(string) (net.Conn, error) { return nil, io.ErrClosedPipe }
	user, release := enrollScopedKey(t, h.relay, "priv/a")
	defer release()
	tc, _ := h.connect(t, user, "api.github.com:443")
	resp := roundTrip(t, tc, "GET", "api.github.com", "/repos/pub/r/pulls/1", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unanswerable visibility = %d, want 503", resp.StatusCode)
	}
}

func TestSandboxReadScopeVisibilityLookupRequiresConfiguredToken(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return "", io.ErrUnexpectedEOF })
	scopeUpstream(h)
	user, release := enrollScopedKey(t, h.relay, "priv/a")
	defer release()
	for _, path := range []string{"/repos/pub/r/pulls/1", "/repos/gone/x/pulls/1"} {
		tc, _ := h.connect(t, user, "api.github.com:443")
		resp := roundTrip(t, tc, "GET", "api.github.com", path, nil)
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "30" {
			t.Fatalf("%s: status = %d Retry-After = %q, want retryable 503", path, resp.StatusCode, resp.Header.Get("Retry-After"))
		}
	}
	if h.dials.Load() != 0 || len(h.seen()) != 0 {
		t.Fatal("visibility lookup must not reach GitHub anonymously during a mint outage")
	}
}

func TestSandboxReadScopeVisibilityLookupAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name  string
		token SandboxReadTokenFunc
		want  string
	}{
		{"configured token", func() (string, error) { return testReadToken, nil }, "token " + testReadToken},
		{"no token provider", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRelayHarness(t, tc.token)
			scopeUpstream(h)
			entry, err := h.relay.lookupVisibility(sandboxReadRepoRef{owner: "pub", name: "r"})
			if err != nil || !entry.public {
				t.Fatalf("public visibility: entry = %+v, err = %v", entry, err)
			}
			requests := h.seen()
			if len(requests) != 1 {
				t.Fatalf("visibility lookup made %d requests, want 1", len(requests))
			}
			if got := requests[0].Header.Get("Authorization"); got != tc.want {
				t.Errorf("visibility lookup Authorization = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSandboxReadScopeGraphQLRepositoryParsing(t *testing.T) {
	vars := func(m map[string]string) map[string]json.RawMessage {
		out := map[string]json.RawMessage{}
		for k, v := range m {
			b, _ := json.Marshal(v)
			out[k] = b
		}
		return out
	}
	refs := func(query string, v map[string]string) ([]sandboxReadRepoRef, error) {
		body, _ := json.Marshal(map[string]any{"query": query, "variables": vars(v)})
		req, _ := http.NewRequest("POST", "https://api.github.com/graphql", bytes.NewReader(body))
		return sandboxReadGraphQLRepoRefs(req)
	}
	ok := []struct {
		name, q string
		v       map[string]string
		want    []string
	}{
		{"variables", `query PullRequestByNumber($owner: String!, $name: String!, $n: Int!) { repository(owner: $owner, name: $name) { pullRequest(number: $n) { title } } }`, map[string]string{"owner": "Priv", "name": "a"}, []string{"priv/a"}},
		{"literals", `query { repository(owner: "pub", name: "r") { id } }`, nil, []string{"pub/r"}},
		{"anonymous shorthand", `{ repository(owner: "pub", name: "r") { id } }`, nil, []string{"pub/r"}},
		{"alias and rateLimit", `query { x: repository(owner:"pub",name:"r"){id} y: repository(owner:"priv",name:"b"){id} rateLimit { remaining } }`, nil, []string{"pub/r", "priv/b"}},
		{"fragment", `query { repository(owner:"pub",name:"r"){ ...F } } fragment F on Repository { id }`, nil, []string{"pub/r"}},
		{"rate limit only", `query { rateLimit { remaining } }`, nil, nil},
	}
	for _, c := range ok {
		got, err := refs(c.q, c.v)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		var names []string
		for _, g := range got {
			names = append(names, g.fullName())
		}
		if strings.Join(names, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: refs = %v, want %v", c.name, names, c.want)
		}
	}
	bad := map[string]string{
		"search":             `query { search(query: "org:priv", type: REPOSITORY, first: 5) { repositoryCount } }`,
		"node":               `query { node(id: "x") { id } }`,
		"viewer":             `query { viewer { login } }`,
		"root spread":        `query { ...F } fragment F on Query { viewer { login } }`,
		"missing name arg":   `query { repository(owner: "pub") { id } }`,
		"undefined variable": `query ($owner: String!) { repository(owner: $owner, name: "r") { id } }`,
		"bad owner":          `query { repository(owner: "../x", name: "r") { id } }`,
		"root directive":     `query { repository(owner:"pub",name:"r") @include(if:true) { id } }`,
		"mixed good and bad": `query { repository(owner:"pub",name:"r"){id} node(id:"x"){id} }`,
	}
	for name, q := range bad {
		if _, err := refs(q, nil); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
}

func TestSandboxReadScopeGraphQLDenyAndAllowThroughRelay(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return testReadToken, nil })
	scopeUpstream(h)
	user, release := enrollScopedKey(t, h.relay, "priv/a")
	defer release()
	post := func(query string, vars map[string]string) int {
		tc, _ := h.connect(t, user, "api.github.com:443")
		body, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
		req, _ := http.NewRequest("POST", "https://api.github.com/graphql", bytes.NewReader(body))
		if err := req.Write(tc); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(tc), req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	q := `query($owner:String!,$name:String!){ repository(owner:$owner,name:$name){ id } }`
	if got := post(q, map[string]string{"owner": "priv", "name": "a"}); got != 200 {
		t.Fatalf("in-scope GraphQL = %d", got)
	}
	if got := post(q, map[string]string{"owner": "pub", "name": "r"}); got != 200 {
		t.Fatalf("public GraphQL = %d", got)
	}
	if got := post(q, map[string]string{"owner": "priv", "name": "b"}); got != http.StatusForbidden {
		t.Fatalf("out-of-scope private GraphQL = %d, want 403", got)
	}
	if got := post(`query { search(query: "x", type: ISSUE, first: 1) { issueCount } }`, nil); got != http.StatusForbidden {
		t.Fatalf("GraphQL search = %d, want 403", got)
	}
}

func TestSandboxReadUnscopedEnrollStaysUnrestricted(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return testReadToken, nil })
	scopeUpstream(h)
	user, release := enrollKey(t, h.relay, "deps")
	defer release()
	tc, _ := h.connect(t, user, "api.github.com:443")
	if resp := roundTrip(t, tc, "GET", "api.github.com", "/search/code?q=x", nil); resp.StatusCode != 200 {
		t.Fatalf("unscoped enroll must keep prior behavior, got %d", resp.StatusCode)
	}
}

func TestSandboxReadVisibilityCacheExpires(t *testing.T) {
	var v sandboxReadVisibility
	now := time.Now()
	v.put("k", sandboxReadVisibilityEntry{public: false, at: now})
	if _, ok := v.get("k", now.Add(sandboxReadVisibilityMissTTL-time.Second)); !ok {
		t.Fatal("entry expired early")
	}
	if _, ok := v.get("k", now.Add(sandboxReadVisibilityMissTTL+time.Second)); ok {
		t.Fatal("a private verdict must be rechecked after the short TTL")
	}
}
