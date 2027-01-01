package proxy

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
)

// fakeCanaryScanner stands in for the host's canary registry (pkg/ioscan):
// a planted token per agent, matched by plain substring. Encodings are the
// registry's job and are tested there; what the proxy owes the registry is
// the raw write body, verbatim, and this fake records what it was handed.
type fakeCanaryScanner struct {
	tokens map[string]string // agent -> token
	seen   []string
}

func newFakeCanaryScanner() *fakeCanaryScanner {
	return &fakeCanaryScanner{tokens: map[string]string{}}
}

func (f *fakeCanaryScanner) plant(agent string) string {
	tok := "CANARY-" + agent + "-7f3a9c"
	f.tokens[agent] = tok
	return tok
}

func (f *fakeCanaryScanner) Scan(agentName, text, source string) (crux.CanaryLeak, bool) {
	f.seen = append(f.seen, text)
	for agent, tok := range f.tokens {
		if strings.Contains(text, tok) {
			return crux.CanaryLeak{Agent: agent, Token: tok, Source: source}, true
		}
	}
	return crux.CanaryLeak{}, false
}

func TestInspectCanaryEgressDetectsGitHubWrites(t *testing.T) {
	r := newFakeCanaryScanner()
	tok := r.plant("scanner")
	var got crux.CanaryLeak
	p := &GitHubProxy{logger: slog.Default()}
	p.SetCanaryScanner(true, true, r, func(leak crux.CanaryLeak) { got = leak })
	req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/issues/1/comments", strings.NewReader(`{"body":"`+tok+`"}`))
	reason, deny, detected := p.inspectCanaryEgress("scanner", req)
	if !detected || !deny || reason == "" {
		t.Fatalf("got detected=%v deny=%v reason=%q, want detected deny", detected, deny, reason)
	}
	if got.Agent != "scanner" || got.Token != tok || got.Source != "github:POST /repos/org/repo/issues/1/comments" {
		t.Fatalf("callback leak = %+v", got)
	}
	body, _ := io.ReadAll(req.Body)
	if !strings.Contains(string(body), tok) {
		t.Fatalf("request body was not restored: %q", body)
	}
}

// The canary exists to catch deliberate exfiltration, and a deliberate
// exfiltrator encodes; the registry sees through encodings only if the proxy
// hands it the body exactly as the agent wrote it, so this pins that the
// scanner receives the raw body — not a parsed field, not a truncation.
func TestInspectCanaryEgressHandsScannerTheRawBody(t *testing.T) {
	r := newFakeCanaryScanner()
	r.plant("scanner")
	p := &GitHubProxy{logger: slog.Default()}
	p.SetCanaryScanner(true, true, r, nil)
	raw := `{"body":"Q0FOQVJZLXNjYW5uZXI=","title":"x"}`
	req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/issues", strings.NewReader(raw))
	_, deny, detected := p.inspectCanaryEgress("scanner", req)
	if detected || deny {
		t.Fatalf("got detected=%v deny=%v for a body the fake does not match", detected, deny)
	}
	if len(r.seen) != 1 || r.seen[0] != raw {
		t.Fatalf("scanner saw %q, want the raw body %q", r.seen, raw)
	}
	body, _ := io.ReadAll(req.Body)
	if string(body) != raw || req.ContentLength != int64(len(raw)) {
		t.Fatalf("request body was not restored: %q (len %d)", body, req.ContentLength)
	}
}

func TestInspectCanaryEgressAuditOnlyWhenFailOpen(t *testing.T) {
	r := newFakeCanaryScanner()
	tok := r.plant("scanner")
	called := false
	p := &GitHubProxy{logger: slog.Default()}
	p.SetCanaryScanner(true, false, r, func(crux.CanaryLeak) { called = true })
	req, _ := http.NewRequest(http.MethodPatch, "https://api.github.com/repos/org/repo/pulls/2", strings.NewReader(`{"body":"`+tok+`"}`))
	_, deny, detected := p.inspectCanaryEgress("scanner", req)
	if !detected || deny || !called {
		t.Fatalf("got detected=%v deny=%v called=%v, want detected audit-only", detected, deny, called)
	}
}

func TestInspectCanaryEgressIgnoresBenignAndDisabled(t *testing.T) {
	r := newFakeCanaryScanner()
	r.plant("scanner")
	p := &GitHubProxy{logger: slog.Default()}
	p.SetCanaryScanner(true, true, r, nil)
	req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/issues/1/comments", strings.NewReader(`{"body":"hello"}`))
	_, _, detected := p.inspectCanaryEgress("scanner", req)
	if detected {
		t.Fatal("benign body detected as leak")
	}
	p.SetCanaryScanner(false, true, r, nil)
	req, _ = http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/issues/1/comments", strings.NewReader(`{"body":"hello"}`))
	_, _, detected = p.inspectCanaryEgress("scanner", req)
	if detected {
		t.Fatal("disabled scanner detected leak")
	}
	if len(r.seen) != 1 {
		t.Fatalf("disabled scanner was still consulted: %d scans", len(r.seen))
	}
}

func TestInspectCanaryEgressSkipsWithoutScanner(t *testing.T) {
	p := &GitHubProxy{logger: slog.Default()}
	p.SetCanaryScanner(true, true, nil, nil)
	req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/issues/1/comments", strings.NewReader(`{"body":"hello"}`))
	if _, deny, detected := p.inspectCanaryEgress("scanner", req); detected || deny {
		t.Fatalf("got detected=%v deny=%v with no scanner installed, want pass-through", detected, deny)
	}
}

func TestInspectCanaryEgressBlocksOversizedBodies(t *testing.T) {
	r := newFakeCanaryScanner()
	p := &GitHubProxy{logger: slog.Default()}
	p.SetCanaryScanner(true, false, r, nil)
	req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/issues/1/comments", strings.NewReader(strings.Repeat("x", maxGitHubWriteBodyScan+1)))
	reason, deny, detected := p.inspectCanaryEgress("scanner", req)
	if !detected || !deny || !strings.Contains(reason, "too large") {
		t.Fatalf("got detected=%v deny=%v reason=%q, want oversized block", detected, deny, reason)
	}
	if len(r.seen) != 0 {
		t.Fatalf("oversized body was handed to the scanner")
	}
}

// brokenBody fails partway through the read, the way a client that drops the
// connection mid-request does.
type brokenBody struct {
	io.Reader
	closed bool
}

func (b *brokenBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		return n, errors.New("unexpected EOF")
	}
	return n, err
}

func (b *brokenBody) Close() error { b.closed = true; return nil }

func TestInspectCanaryEgressDeniesUnreadableBodies(t *testing.T) {
	r := newFakeCanaryScanner()
	p := &GitHubProxy{logger: slog.Default()}
	p.SetCanaryScanner(true, false, r, nil)
	body := &brokenBody{Reader: strings.NewReader(`{"body":"partial`)}
	req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/issues/1/comments", nil)
	req.Body = body
	reason, deny, detected := p.inspectCanaryEgress("scanner", req)
	if !detected || !deny || !strings.Contains(reason, "unreadable") {
		t.Fatalf("got detected=%v deny=%v reason=%q, want fail-closed block", detected, deny, reason)
	}
	if len(r.seen) != 0 {
		t.Fatalf("unreadable body was handed to the scanner")
	}
	if !body.closed {
		t.Fatalf("original body was not closed")
	}
	rest, err := io.ReadAll(req.Body)
	if err != nil || string(rest) != `{"body":"partial` {
		t.Fatalf("request body was not restored: %q, %v", rest, err)
	}
}

func TestInspectCanaryEgressCoversDirectPullCreatePath(t *testing.T) {
	r := newFakeCanaryScanner()
	tok := r.plant("quality")
	p := &GitHubProxy{logger: slog.Default()}
	p.SetCanaryScanner(true, false, r, nil)
	req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/pulls", strings.NewReader(`{"body":"`+tok+`"}`))
	_, deny, detected := p.inspectCanaryEgress("quality", req)
	if !detected || deny {
		t.Fatalf("got detected=%v deny=%v, want audit-only detection on hard-denied path", detected, deny)
	}
}

func TestInspectCanaryEgressCoversGitCommitRESTAndBlocksOpaquePush(t *testing.T) {
	r := newFakeCanaryScanner()
	tok := r.plant("quality")
	p := &GitHubProxy{logger: slog.Default()}
	p.SetCanaryScanner(true, true, r, nil)
	req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/git/commits", strings.NewReader(`{"message":"`+tok+`"}`))
	_, deny, detected := p.inspectCanaryEgress("quality", req)
	if !detected || !deny {
		t.Fatalf("REST git commit got detected=%v deny=%v, want fail-closed leak", detected, deny)
	}
	pushReq, _ := http.NewRequest(http.MethodPost, "https://api.github.com/org/repo.git/git-receive-pack", strings.NewReader("opaque pack"))
	reason, deny, detected := p.inspectCanaryEgress("quality", pushReq)
	if !detected || !deny || !strings.Contains(reason, "git push") {
		t.Fatalf("git push got detected=%v deny=%v reason=%q, want fail-closed block", detected, deny, reason)
	}
}

// A real credential an agent pastes into a comment must not be published
// (#19445). The fixture is assembled at runtime so it never resembles a real
// token to repository scanners.
func TestInspectCanaryEgressDeniesCredentialShape(t *testing.T) {
	r := newFakeCanaryScanner()
	r.plant("scanner")
	p := &GitHubProxy{logger: slog.Default()}
	p.SetCanaryScanner(true, true, r, nil)
	secret := "gh" + "p_abcdefghijklmnopqrstuvwxyz"
	req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/issues/1/comments", strings.NewReader(`{"body":"token `+secret+`"}`))
	reason, deny, detected := p.inspectCanaryEgress("scanner", req)
	if !deny || !detected || !strings.Contains(reason, "github-token") {
		t.Fatalf("got reason=%q deny=%v detected=%v, want deny for github-token", reason, deny, detected)
	}
	if strings.Contains(reason, secret) {
		t.Fatalf("reason leaks the secret: %q", reason)
	}
}

// The credential-shape deny must hold when canaries are disabled or no
// registry is wired (#19445).
func TestInspectCanaryEgressDeniesCredentialShapeWithCanariesOff(t *testing.T) {
	secret := "gh" + "p_abcdefghijklmnopqrstuvwxyz"
	for name, p := range map[string]*GitHubProxy{
		"zero": {logger: slog.Default()},
		"disabled": func() *GitHubProxy {
			p := &GitHubProxy{logger: slog.Default()}
			p.SetCanaryScanner(false, true, newFakeCanaryScanner(), nil)
			return p
		}(),
	} {
		req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/issues/1/comments", strings.NewReader(`{"body":"token `+secret+`"}`))
		reason, deny, detected := p.inspectCanaryEgress("scanner", req)
		if !deny || !detected || !strings.Contains(reason, "github-token") {
			t.Fatalf("%s: got reason=%q deny=%v detected=%v, want deny", name, reason, deny, detected)
		}
	}
}

func TestInspectGitHubWriteEgressDeniesHeuristicCredentialShapes(t *testing.T) {
	apiKey := "sk-" + "abcdefghijklmnop"
	bearer := "Bearer " + "real_secret_token_987654321"
	basic := "Basic " + "YWxpY2U6c3VwZXJzZWNyZXQ="

	cases := []struct {
		name         string
		path         string
		body         string
		wantCategory string
		secretFrag   string
	}{
		{
			name:         "api-key in issue comment",
			path:         "/repos/org/repo/issues/1/comments",
			body:         `{"body":"gateway key ` + apiKey + `"}`,
			wantCategory: "api-key",
			secretFrag:   apiKey,
		},
		{
			name:         "bearer-token in PR body",
			path:         "/repos/org/repo/pulls",
			body:         `{"body":"Authorization: ` + bearer + `"}`,
			wantCategory: "bearer-token",
			secretFrag:   "real_secret_token_987654321",
		},
		{
			name:         "basic-auth in review",
			path:         "/repos/org/repo/pulls/2/reviews",
			body:         `{"body":"Authorization: ` + basic + `"}`,
			wantCategory: "basic-auth",
			secretFrag:   "YWxpY2U6c3VwZXJzZWNyZXQ=",
		},
		{
			name:         "basic-auth in GraphQL mutation",
			path:         "/graphql",
			body:         `{"query":"mutation { addComment(input: {body: \"authorization: ` + basic + `\"}) { clientMutationId } }"}`,
			wantCategory: "basic-auth",
			secretFrag:   "YWxpY2U6c3VwZXJzZWNyZXQ=",
		},
		{
			name:         "named fixture plus real api-key still denied",
			path:         "/repos/org/repo/issues",
			body:         `{"body":"fixture sk-test-key and real ` + apiKey + `"}`,
			wantCategory: "api-key",
			secretFrag:   apiKey,
		},
		{
			name:         "api-key fixture-prefix smuggling denied",
			path:         "/repos/org/repo/issues/1/comments",
			body:         `{"body":"sk-test-` + "real_secret_key_12345" + `"}`,
			wantCategory: "api-key",
			secretFrag:   "real_secret_key_12345",
		},
		{
			name:         "bearer fixture-prefix smuggling denied",
			path:         "/repos/org/repo/issues/1/comments",
			body:         `{"body":"Authorization: Bearer test-token-` + "real_secret_987654321" + `"}`,
			wantCategory: "bearer-token",
			secretFrag:   "real_secret_987654321",
		},
		{
			name:         "bearer fixturetoken-prefix smuggling denied",
			path:         "/repos/org/repo/issues/1/comments",
			body:         `{"body":"Authorization: Bearer fixturetoken` + "_real_secret_987654321" + `"}`,
			wantCategory: "bearer-token",
			secretFrag:   "_real_secret_987654321",
		},
		{
			name:         "basic-auth fixture-suffix smuggling denied",
			path:         "/repos/org/repo/issues/1/comments",
			body:         `{"body":"Authorization: Basic dXNlcjpwYXNz` + "EXTRA" + `"}`,
			wantCategory: "basic-auth",
			secretFrag:   "dXNlcjpwYXNzEXTRA",
		},
		{
			name:         "api-key in git commit prose denied",
			path:         "/repos/org/repo/git/commits",
			body:         `{"message":"commit ` + apiKey + `"}`,
			wantCategory: "api-key",
			secretFrag:   apiKey,
		},
		{
			name:         "api-key in repo named git still denied",
			path:         "/repos/git/repo/issues/1/comments",
			body:         `{"body":"token ` + apiKey + `"}`,
			wantCategory: "api-key",
			secretFrag:   apiKey,
		},
	}

	p := &GitHubProxy{logger: slog.Default()}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, "https://api.github.com"+tc.path, strings.NewReader(tc.body))
			reason, code, deny, detected := p.inspectGitHubWriteEgress("scanner", req)
			if !deny || !detected || code != DenyReasonCredentialShape || !strings.Contains(reason, tc.wantCategory) {
				t.Fatalf("got reason=%q code=%q deny=%v detected=%v, want deny code=%q category=%q",
					reason, code, deny, detected, DenyReasonCredentialShape, tc.wantCategory)
			}
			if strings.Contains(reason, tc.secretFrag) {
				t.Fatalf("reason leaks matched text: %q", reason)
			}
		})
	}
}

func TestInspectGitHubWriteEgressAllowsPlaceholdersAndNamedFixtures(t *testing.T) {
	cases := []struct {
		name string
		path string
		body string
	}{
		{
			name: "bearer format placeholder %s",
			path: "/repos/org/repo/issues/1/comments",
			body: `{"body":"header = \"Authorization: Bearer %s\""}`,
		},
		{
			name: "bearer env placeholder $TOKEN",
			path: "/repos/org/repo/issues/1/comments",
			body: `{"body":"Authorization: Bearer $TOKEN"}`,
		},
		{
			name: "bearer braced env placeholder ${TOKEN}",
			path: "/repos/org/repo/pulls",
			body: `{"body":"Authorization: Bearer ${TOKEN}"}`,
		},
		{
			name: "bearer template placeholder",
			path: "/repos/org/repo/pulls/2/reviews",
			body: `{"body":"Authorization: Bearer {{ .Token }}"}`,
		},
		{
			name: "named api-key fixture",
			path: "/repos/org/repo/issues/1/comments",
			body: `{"body":"const key = \"sk-test-fixture-key-1234\""}`,
		},
		{
			name: "adjacent named api-key fixtures",
			path: "/repos/org/repo/issues/1/comments",
			body: `{"body":"sk-test-key sk-test-key"}`,
		},
		{
			name: "named bearer fixture",
			path: "/repos/org/repo/issues/1/comments",
			body: `{"body":"Authorization: Bearer fixturetoken1234567890"}`,
		},
		{
			name: "named test-token bearer fixture",
			path: "/repos/org/repo/issues/1/comments",
			body: `{"body":"Authorization: Bearer test-token-1234567890"}`,
		},
		{
			name: "named basic-auth fixture",
			path: "/repos/org/repo/issues/1/comments",
			body: `{"body":"authorization: Basic dXNlcjpwYXNz"}`,
		},
		{
			name: "ordinary hyphenated prose",
			path: "/repos/org/repo/issues/1/comments",
			body: `{"body":"sk-learn example and risk-free planning"}`,
		},
		{
			name: "code-bearing git blob allows heuristic shape",
			path: "/repos/org/repo/git/blobs",
			body: `{"content":"sk-abcdefghijklmnop"}`,
		},
	}

	p := &GitHubProxy{logger: slog.Default()}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, "https://api.github.com"+tc.path, strings.NewReader(tc.body))
			reason, code, deny, detected := p.inspectGitHubWriteEgress("scanner", req)
			if deny || detected || code != "" || reason != "" {
				t.Fatalf("got reason=%q code=%q deny=%v detected=%v, want allow", reason, code, deny, detected)
			}
		})
	}
}

// A body holding both a canary and a real token must be denied for the token
// even in warn mode (canaryFailClosed=false), and reported under its own code.
func TestInspectGitHubWriteEgressCanaryAndCredentialWarnMode(t *testing.T) {
	r := newFakeCanaryScanner()
	canary := r.plant("scanner")
	secret := "gh" + "p_abcdefghijklmnopqrstuvwxyz"
	p := &GitHubProxy{logger: slog.Default()}
	p.SetCanaryScanner(true, false, r, nil)
	req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/issues/1/comments", strings.NewReader(`{"body":"`+canary+` `+secret+`"}`))
	reason, code, deny, detected := p.inspectGitHubWriteEgress("scanner", req)
	if !deny || !detected || code != DenyReasonCredentialShape || !strings.Contains(reason, "github-token") {
		t.Fatalf("got reason=%q code=%q deny=%v detected=%v, want credential deny", reason, code, deny, detected)
	}
	// Canary alone in warn mode stays detected-but-allowed, under the canary code.
	req, _ = http.NewRequest(http.MethodPost, "https://api.github.com/repos/org/repo/issues/1/comments", strings.NewReader(`{"body":"`+canary+`"}`))
	_, code, deny, detected = p.inspectGitHubWriteEgress("scanner", req)
	if deny || !detected || code != DenyReasonCanaryEgress {
		t.Fatalf("canary only: code=%q deny=%v detected=%v, want detected, not denied", code, deny, detected)
	}
}
