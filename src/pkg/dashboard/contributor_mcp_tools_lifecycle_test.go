package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/contributorqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// contributorLifecycleRig adds what a claim needs after it is made to the
// tool rig: editing the ledger comment, and reading pull request #7.
type contributorLifecycleRig struct {
	*contributorToolRig
	host string
	// pr is the answer for pull request #7; nil is a failed read.
	pr map[string]any
}

func newContributorLifecycleRig(t *testing.T) *contributorLifecycleRig {
	t.Helper()
	c := &contributorLifecycleRig{contributorToolRig: newContributorToolRig(t)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/myorg/repo1/pulls/7" {
			if c.pr == nil {
				http.Error(w, `{"message":"secret upstream detail"}`, http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(c.pr)
			return
		}
		id, ok := strings.CutPrefix(r.URL.Path, "/repos/myorg/repo1/issues/comments/")
		if !ok || r.Method != http.MethodPatch {
			c.gh.ServeHTTP(w, r)
			return
		}
		var edit map[string]any
		_ = json.NewDecoder(r.Body).Decode(&edit)
		c.gh.mu.Lock()
		defer c.gh.mu.Unlock()
		for _, comments := range c.gh.comments {
			for _, comment := range comments {
				if strconv.Itoa(comment["id"].(int)) == id {
					comment["body"] = edit["body"]
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(comment)
					return
				}
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	c.host = strings.TrimPrefix(srv.URL, "http://")
	client := ghpkg.NewClientForTest(srv.URL, "myorg", []string{"repo1"}, dfLogger())
	client.SetAppBotLogin("hive[bot]")
	c.deps.GHClient = client
	return c
}

func (c *contributorLifecycleRig) claim(number int) {
	c.t.Helper()
	if text, refused := c.call("claim_task", `{"repo":"myorg/repo1","number":`+strconv.Itoa(number)+`}`); refused {
		c.t.Fatalf("claim #%d: %s", number, text)
	}
}

func (c *contributorLifecycleRig) issue(n string) (labels []string, ledger string) {
	c.gh.mu.Lock()
	defer c.gh.mu.Unlock()
	if len(c.gh.comments[n]) > 0 {
		ledger, _ = c.gh.comments[n][0]["body"].(string)
	}
	return slices.Clone(c.gh.labels[n]), ledger
}

func TestContributorMCPSubmitWork(t *testing.T) {
	c := newContributorLifecycleRig(t)
	c.claim(1)

	// A pull request on another repository is refused.
	other := `{"repo":"myorg/repo1","number":1,"pr_url":"https://` + c.host + `/myorg/private/pull/7"}`
	if text, refused := c.call("submit_work", other); !refused || !strings.Contains(text, "not on myorg/repo1") {
		t.Fatalf("foreign PR = refused %v %q", refused, text)
	}

	// A failed read says only that it failed.
	args := `{"repo":"myorg/repo1","number":1,"pr_url":"https://` + c.host + `/myorg/repo1/pull/7?cc=@octocat","summary":"fixed, thanks @octocat","tests":"unit"}`
	text, refused := c.call("submit_work", args)
	if !refused || !strings.Contains(text, "could not finish this on GitHub") || strings.Contains(text, "secret upstream detail") {
		t.Fatalf("failed read = refused %v %q", refused, text)
	}

	canonical := "https://github.example/myorg/repo1/pull/7"
	c.pr = map[string]any{"number": 7, "state": "open", "title": "fix", "body": "Closes #1", "html_url": canonical,
		"base": map[string]any{"repo": map[string]any{"full_name": "myorg/repo1"}}}
	if text, refused = c.call("submit_work", args); refused {
		t.Fatalf("submit: %s", text)
	}
	labels, ledger := c.issue("1")
	if !slices.Contains(labels, contributorqueue.StageCoveredByPR) || slices.Contains(labels, contributorqueue.StageClaimed) {
		t.Errorf("labels after submit = %v", labels)
	}
	if !strings.Contains(ledger, canonical) || strings.Contains(ledger, "?cc=") || strings.Contains(ledger, "thanks @octocat") {
		t.Errorf("ledger = %q", ledger)
	}
	if text, _ = c.call("whoami", `{}`); strings.Contains(text, `"number": 1`) {
		t.Errorf("claim survived submit: %s", text)
	}
}

func TestContributorMCPSubmitNeedsItsScope(t *testing.T) {
	c := newContributorLifecycleRig(t)
	identity := externalAgentIdentity{Identity: "sponsor/muse", Tier: externalAgentTier,
		Scopes: []string{scopeContributorClaim}, MaxClaims: externalAgentMaxClaims}
	result, rpcErr := c.s.callExternalAgentTool(context.Background(), identity, mcpToolCallParams{Name: "submit_work",
		Arguments: json.RawMessage(`{"repo":"myorg/repo1","number":1,"pr_url":"https://` + c.host + `/myorg/repo1/pull/7"}`)})
	got, ok := result.(mcpToolResult)
	if rpcErr != nil || !ok || !got.IsError || !strings.Contains(got.Content[0].Text, scopeContributorSubmit) {
		t.Fatalf("submit without the scope = %+v, %+v", result, rpcErr)
	}
	if reads, writes := c.gh.counts(); reads+writes != 0 {
		t.Errorf("%d reads and %d writes without the scope", reads, writes)
	}
}

func TestContributorMCPGivesClaimsBack(t *testing.T) {
	c := newContributorLifecycleRig(t)

	c.claim(1)
	if text, refused := c.call("heartbeat", `{"repo":"myorg/repo1","number":1,"status":"testing","note":"cc @octocat"}`); refused {
		t.Fatalf("heartbeat: %s", text)
	}
	if _, ledger := c.issue("1"); !strings.Contains(ledger, "testing") || strings.Contains(ledger, "cc @octocat") {
		t.Errorf("ledger after heartbeat = %q", ledger)
	}
	if text, refused := c.call("release_task", `{"repo":"myorg/repo1","number":1,"reason":"out of time"}`); refused {
		t.Fatalf("release: %s", text)
	}
	if labels, _ := c.issue("1"); !slices.Contains(labels, contributorqueue.StageActionable) || slices.Contains(labels, contributorqueue.StageClaimed) {
		t.Errorf("labels after release = %v", labels)
	}

	c.claim(3)
	if text, refused := c.call("report_blocked", `{"repo":"myorg/repo1","number":3,"reason":"needs-decision","needs_human":true}`); refused {
		t.Fatalf("report_blocked: %s", text)
	}
	if labels, _ := c.issue("3"); !slices.Contains(labels, contributorqueue.StageNeedsDecision) || !slices.Contains(labels, contributorqueue.NeedsHumanLabel) {
		t.Errorf("labels after report_blocked = %v", labels)
	}
}

// A claim an earlier process left behind is returned by the sweep only.
func TestContributorMCPReaperSweepsLeftoverClaims(t *testing.T) {
	c := newContributorLifecycleRig(t)
	c.gh.mu.Lock()
	c.gh.labels["1"] = []string{contributorqueue.StageClaimed, contributorqueue.ClaimedByLabel, "approved-direction"}
	c.gh.comments["1"] = []map[string]any{{"id": 500, "user": map[string]string{"login": "hive[bot]"},
		"body": contributorqueue.Marker("sponsor/gone", time.Now().Add(-time.Hour))}}
	c.gh.mu.Unlock()

	c.s.reapExternalAgentClaims(context.Background(), false)
	if labels, _ := c.issue("1"); !slices.Contains(labels, contributorqueue.StageClaimed) {
		t.Fatalf("labels after a reap without sweep = %v", labels)
	}
	c.s.reapExternalAgentClaims(context.Background(), true)
	labels, _ := c.issue("1")
	if !slices.Contains(labels, contributorqueue.StageActionable) || slices.Contains(labels, contributorqueue.StageClaimed) ||
		slices.Contains(labels, contributorqueue.ClaimedByLabel) {
		t.Errorf("labels after the sweep = %v", labels)
	}
	if !slices.ContainsFunc(c.s.audit.Recent(20), func(e AuditEntry) bool {
		return e.Action == "external_agent_claim_expired" && e.Repo == "myorg/repo1" && e.Target == 1
	}) {
		t.Error("the expiry is not in the hive's audit log")
	}
}
