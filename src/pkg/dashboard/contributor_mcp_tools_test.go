package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/contributortrust"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// contributorToolGitHub serves myorg/repo1: issue #1 approved, #2 parked for a
// person, #3 approved, #4 without approved-direction. It counts writes.
type contributorToolGitHub struct {
	mu       sync.Mutex
	labels   map[string][]string
	comments map[string][]map[string]any
	writes   int
	reads    int
	// repo answers GET /repos/myorg/repo1; nil is a failed lookup.
	repo map[string]any
}

func (g *contributorToolGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	if r.Method == http.MethodGet {
		g.reads++
	} else {
		g.writes++
	}
	issue := func(n string) map[string]any {
		labels := []map[string]string{}
		for _, l := range g.labels[n] {
			labels = append(labels, map[string]string{"name": l})
		}
		var number int
		_ = json.Unmarshal([]byte(n), &number)
		return map[string]any{"number": number, "state": "open", "title": "issue " + n, "labels": labels, "comments": len(g.comments[n])}
	}
	if r.URL.Path == "/repos/myorg/repo1" && g.repo != nil {
		reply(g.repo)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/repos/myorg/repo1/issues")
	if !ok {
		http.NotFound(w, r)
		return
	}
	parts := strings.SplitN(strings.TrimPrefix(rest, "/"), "/", 3)
	var body any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	switch {
	case rest == "":
		out := []map[string]any{}
		for _, n := range []string{"1", "2", "3", "4"} {
			if slices.Contains(g.labels[n], r.URL.Query().Get("labels")) {
				out = append(out, issue(n))
			}
		}
		reply(out)
	case g.labels[parts[0]] == nil:
		http.NotFound(w, r)
	case len(parts) == 1:
		reply(issue(parts[0]))
	case parts[1] == "comments" && r.Method == http.MethodPost:
		c := map[string]any{"id": 500 + len(g.comments[parts[0]]), "body": body.(map[string]any)["body"], "user": map[string]string{"login": "hive[bot]"}}
		g.comments[parts[0]] = append(g.comments[parts[0]], c)
		reply(c)
	case parts[1] == "comments":
		reply(append([]map[string]any{}, g.comments[parts[0]]...))
	case parts[1] == "labels" && r.Method == http.MethodPost:
		for _, l := range body.([]any) {
			g.labels[parts[0]] = append(g.labels[parts[0]], l.(string))
		}
		reply([]string{})
	case parts[1] == "labels" && len(parts) == 3:
		g.labels[parts[0]] = slices.DeleteFunc(g.labels[parts[0]], func(l string) bool { return l == parts[2] })
		reply([]string{})
	default:
		http.NotFound(w, r)
	}
}

func (g *contributorToolGitHub) counts() (reads, writes int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads, g.writes
}

type contributorToolRig struct {
	t    *testing.T
	s    *Server
	deps *Dependencies
	gh   *contributorToolGitHub
}

const contributorTestToken = "hive_contrib_test"

func newContributorToolRig(t *testing.T) *contributorToolRig {
	t.Helper()
	return newContributorToolRigAt(t, filepath.Join(t.TempDir(), "contributor-kill-switch.json"))
}

// newContributorToolRigAt builds the rig with its kill switches saved at
// killPath, so a second rig on the same path is the same hive restarted.
func newContributorToolRigAt(t *testing.T, killPath string) *contributorToolRig {
	t.Helper()
	t.Cleanup(setContributorKillSwitchPathForTest(killPath))
	s, deps, _ := dfServer(t, "complete", "Sponsor")
	gh := &contributorToolGitHub{repo: map[string]any{"private": false}, comments: map[string][]map[string]any{}, labels: map[string][]string{
		"1": {"stage/010-actionable", "approved-direction"},
		"2": {"stage/010-actionable", "approved-direction", "needs-human"},
		"3": {"stage/010-actionable", "approved-direction"},
		"4": {"stage/010-actionable"},
	}}
	srv := httptest.NewServer(gh)
	t.Cleanup(srv.Close)
	client := ghpkg.NewClientForTest(srv.URL, "myorg", []string{"repo1"}, dfLogger())
	client.SetAppBotLogin("hive[bot]")
	deps.GHClient = client
	deps.Config.Contribute.ExternalAgentJoin = true
	s.externalAgentJoin.requests["id"] = &externalJoinRequest{Identity: "sponsor/muse", Status: "issued",
		ExpiresAt: time.Now().Add(time.Hour), tokenHash: sha256.Sum256([]byte(contributorTestToken))}
	return &contributorToolRig{t: t, s: s, deps: deps, gh: gh}
}

func (c *contributorToolRig) post(token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/contribute/mcp/tools", strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	c.s.Handler().ServeHTTP(w, r)
	return w
}

// call runs one tools/call and returns its text and whether it was refused.
func (c *contributorToolRig) call(tool, args string) (text string, refused bool) {
	c.t.Helper()
	w := c.post(contributorTestToken, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`)
	if w.Code != http.StatusOK {
		c.t.Fatalf("%s: HTTP %d %s", tool, w.Code, w.Body.String())
	}
	var resp struct {
		Result mcpToolResult `json:"result"`
		Error  *jsonRPCError `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		c.t.Fatal(err)
	}
	if resp.Error != nil {
		return resp.Error.Message, true
	}
	return resp.Result.Content[0].Text, resp.Result.IsError
}

func TestContributorMCPIsGated(t *testing.T) {
	c := newContributorToolRig(t)
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	if w := c.post(contributorTestToken, list); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"claim_task"`) {
		t.Fatalf("enrolled agent: %d %s", w.Code, w.Body.String())
	}
	if w := c.post("", list); w.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", w.Code)
	}
	for range contributortrust.DefaultAbuseDenials {
		c.post("wrong", list)
	}
	if w := c.post("wrong", list); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("repeated bad tokens: %d", w.Code)
	}
	// Failures from an address do not lock out an enrolled agent behind it,
	// not even enough of them to drain the address's request budget.
	for range 3 * externalJoinSrcPollBurst {
		c.post("wrong", list)
	}
	if w := c.post(contributorTestToken, list); w.Code != http.StatusOK {
		t.Fatalf("enrolled agent after failures: %d", w.Code)
	}
	c.deps.Config.Contribute.ExternalAgentJoin = false
	if w := c.post(contributorTestToken, list); w.Code != http.StatusNotFound {
		t.Fatalf("setting off: %d", w.Code)
	}
}

func TestContributorMCPLimitsAnEnrolledAgent(t *testing.T) {
	c := newContributorToolRig(t)
	budget := c.s.externalAgentJoin.pollSrc
	// The budget refills as it is drained, so a slow run may need a few tries.
	for range 50 {
		for budget.allow("agent:sponsor/muse") {
		}
		if w := c.post(contributorTestToken, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); w.Code == http.StatusTooManyRequests {
			return
		}
	}
	t.Fatal("an enrolled agent over its budget was never limited")
}

func TestContributorMCPHidesPrivateRepos(t *testing.T) {
	for name, repo := range map[string]map[string]any{"private": {"private": true}, "visibility unknown": nil} {
		t.Run(name, func(t *testing.T) {
			c := newContributorToolRig(t)
			c.gh.repo = repo
			for tool, args := range map[string]string{
				"list_tasks": `{"repo":"myorg/repo1"}`,
				"claim_task": `{"repo":"myorg/repo1","number":1}`,
			} {
				if text, refused := c.call(tool, args); !refused || !strings.Contains(text, "not one you may work on") || strings.Contains(text, "issue 1") {
					t.Errorf("%s = refused %v %q", tool, refused, text)
				}
			}
			if text, _ := c.call("whoami", `{}`); strings.Contains(text, "repo1") {
				t.Errorf("whoami = %s", text)
			}
			if _, writes := c.gh.counts(); writes != 0 {
				t.Errorf("%d writes reached GitHub", writes)
			}
		})
	}
}

func TestContributorMCPClaimAndRelease(t *testing.T) {
	c := newContributorToolRig(t)
	text, refused := c.call("list_tasks", `{}`)
	if refused || !strings.Contains(text, `"number": 1`) || strings.Contains(text, `"number": 2`) || strings.Contains(text, `"number": 4`) {
		t.Fatalf("list_tasks = %s", text)
	}
	if text, refused = c.call("claim_task", `{"repo":"MyOrg/Repo1","number":1,"note":"on it @octocat\n/lgtm"}`); refused {
		t.Fatalf("claim: %s", text)
	}
	if got := c.gh.labels["1"]; !slices.Contains(got, "stage/020-claimed") || slices.Contains(got, "stage/010-actionable") {
		t.Fatalf("labels after claim = %v", got)
	}
	ledger := c.gh.comments["1"][0]["body"].(string)
	if !strings.Contains(ledger, "contributor-claim: sponsor/muse:") || strings.Contains(ledger, "\n/lgtm") || strings.Contains(ledger, "it @octocat") {
		t.Fatalf("ledger = %q", ledger)
	}
	// A retry returns the claim; another issue is over the newcomer cap.
	if text, refused = c.call("claim_task", `{"repo":"myorg/repo1","number":1}`); refused {
		t.Fatalf("retry: %s", text)
	}
	if text, refused = c.call("claim_task", `{"repo":"myorg/repo1","number":3}`); !refused || !strings.Contains(text, "claim cap") {
		t.Fatalf("second claim = %s", text)
	}
	if text, _ = c.call("whoami", `{}`); !strings.Contains(text, "sponsor/muse") || !strings.Contains(text, `"number": 1`) {
		t.Fatalf("whoami = %s", text)
	}
	var audited bool
	for _, e := range c.s.audit.Recent(20) {
		audited = audited || (e.Action == "external_agent_claim_task" && e.Repo == "myorg/repo1" && e.Target == 1)
	}
	if !audited {
		t.Error("the claim is not in the hive's audit log")
	}
}

func TestContributorMCPRefusals(t *testing.T) {
	c := newContributorToolRig(t)
	for _, tc := range []struct{ tool, args, want string }{
		{"claim_task", `{"repo":"myorg/repo1","number":2}`, "reserved for people"},
		{"claim_task", `{"repo":"myorg/repo1","number":4}`, "approved-direction"},
		{"claim_task", `{"repo":"other/repo","number":1}`, "not one you may work on"},
		{"claim_task", `{"repo":"myorg/repo1","number":1,"tier":"contributor"}`, `unknown argument "tier"`},
		{"claim_task", `{"repo":"myorg/repo1"}`, "number is required"},
		{"merge", `{}`, "not an authority"},
		{"release_task", `{"repo":"myorg/repo1","number":1}`, ""},
		{"submit_work", `{"repo":"myorg/repo1","number":1,"pr_url":"https://evil.example/myorg/repo1/pull/1"}`, "not on"},
	} {
		if text, refused := c.call(tc.tool, tc.args); !refused || !strings.Contains(text, tc.want) {
			t.Errorf("%s %s = refused %v %q, want %q", tc.tool, tc.args, refused, text, tc.want)
		}
	}
	if _, writes := c.gh.counts(); writes != 0 {
		t.Errorf("%d writes reached GitHub", writes)
	}
}

func TestContributorMCPStoppedAgentCostsNoRead(t *testing.T) {
	c := newContributorToolRig(t)
	c.call("whoami", `{}`) // reads the repository's visibility, which is then cached
	before, _ := c.gh.counts()
	c.s.externalAgentJoin.tools.policy.Kill.Stop("sponsor/muse", "", "misbehaving", "owner", time.Now())
	if text, refused := c.call("claim_task", `{"repo":"myorg/repo1","number":1}`); !refused || !strings.Contains(text, "stopped by owner") {
		t.Fatalf("claim = %s", text)
	}
	if reads, writes := c.gh.counts(); reads != before || writes != 0 {
		t.Errorf("%d reads and %d writes for a stopped agent", reads-before, writes)
	}
}

func TestContributorMCPDryRun(t *testing.T) {
	c := newContributorToolRig(t)
	text, refused := c.call("claim_task", `{"repo":"myorg/repo1","number":1,"dry_run":true}`)
	if refused || !strings.Contains(text, `"dry_run": true`) || !strings.Contains(text, "stage/020-claimed") {
		t.Fatalf("dry claim = %s", text)
	}
	if text, refused = c.call("claim_task", `{"repo":"myorg/repo1","number":2,"dry_run":true}`); !refused {
		t.Fatalf("dry claim on a parked issue = %s", text)
	}
	if text, refused = c.call("report_usage", `{"state":"frozen","dry_run":true}`); refused {
		t.Fatalf("dry report_usage = %s", text)
	}
	if text, _ = c.call("usage_status", `{}`); strings.Contains(text, "frozen") {
		t.Errorf("a dry report was recorded: %s", text)
	}
	if _, writes := c.gh.counts(); writes != 0 {
		t.Errorf("%d writes reached GitHub", writes)
	}
}

func TestContributorMCPNeedsTheApp(t *testing.T) {
	c := newContributorToolRig(t)
	c.deps.GHClient.SetAppBotLogin("")
	if text, refused := c.call("list_tasks", `{}`); !refused || !strings.Contains(text, "no GitHub App") {
		t.Fatalf("list_tasks = %s", text)
	}
	// The reaper is a no-op too, rather than acting under no identity.
	c.s.reapExternalAgentClaims(context.Background(), true)
	if reads, writes := c.gh.counts(); reads+writes != 0 {
		t.Errorf("%d reads and %d writes without an App", reads, writes)
	}
}
