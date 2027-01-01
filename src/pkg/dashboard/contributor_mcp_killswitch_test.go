package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/contributortrust"
)

// kill sends an owner's kill-switch request as user; owner=false sends it
// as a non-owner (read-write) with valid proxy proof.
func (c *contributorToolRig) kill(method, path, body, user string, owner bool) *httptest.ResponseRecorder {
	c.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if owner {
		r.Header.Set("X-Hive-Role", "owner")
	} else {
		r.Header.Set("X-Hive-Role", "read-write")
	}
	if user != "" {
		r.Header.Set("X-Hive-User", user)
	}
	r.Header.Set(proxyAuthHeader, c.s.authToken)
	w := httptest.NewRecorder()
	c.s.Handler().ServeHTTP(w, r)
	return w
}

func (c *contributorToolRig) mustKill(decision, body string) {
	c.t.Helper()
	if w := c.kill(http.MethodPost, "/api/contributors/mcp/kill/"+decision, body, "alice", true); w.Code != http.StatusOK {
		c.t.Fatalf("%s %s: HTTP %d %s", decision, body, w.Code, w.Body.String())
	}
}

func TestContributorMCPKillSwitchIsOwnerOnly(t *testing.T) {
	c := newContributorToolRig(t)
	const stop = "/api/contributors/mcp/kill/stop"
	for _, tc := range []struct {
		method, path, body string
		owner              bool
		want               int
	}{
		{http.MethodPost, stop, `{"agent":"sponsor/muse","reason":"x"}`, false, http.StatusForbidden},
		{http.MethodGet, "/api/contributors/mcp/kill", ``, false, http.StatusForbidden},
		{http.MethodPost, stop, `{"agent":"sponsor/muse"}`, true, http.StatusBadRequest},
		{http.MethodPost, stop, `{"repo":"not-a-repo","reason":"x"}`, true, http.StatusBadRequest},
		{http.MethodPost, stop, `{"agent":"sponsor/muse","repo":"myorg/","reason":"x"}`, true, http.StatusBadRequest},
		{http.MethodPost, stop, `{"repo":"/repo1","reason":"x"}`, true, http.StatusBadRequest},
		{http.MethodPost, stop, `{"agent":"sponsor/muse","reason":"x","tier":"all"}`, true, http.StatusBadRequest},
		{http.MethodPost, stop, `{"agent":"sponsor/muse","reason":"a\nb"}`, true, http.StatusBadRequest},
		{http.MethodPost, "/api/contributors/mcp/kill/pause", `{"reason":"x"}`, true, http.StatusBadRequest},
		{http.MethodPost, "/api/contributors/mcp/kill/resume", `{"agent":"sponsor/muse"}`, true, http.StatusNotFound},
	} {
		if w := c.kill(tc.method, tc.path, tc.body, "alice", tc.owner); w.Code != tc.want {
			t.Errorf("%s %s %s owner=%v = %d, want %d: %s", tc.method, tc.path, tc.body, tc.owner, w.Code, tc.want, w.Body.String())
		}
	}
	if got := c.s.externalAgentJoin.tools.policy.Kill.List(); len(got) != 0 {
		t.Fatalf("a refused request threw a switch: %v", got)
	}
	c.deps.Config.Contribute.ExternalAgentJoin = false
	if w := c.kill(http.MethodPost, stop, `{"agent":"sponsor/muse","reason":"x"}`, "alice", true); w.Code != http.StatusNotFound {
		t.Errorf("setting off = %d", w.Code)
	}
}

// A stopped agent is refused every mutating tool with the switch's reason and
// scope, while reads and the wind-down tools keep working so it can hand its
// claims back; stop and resume are audited under the owner.
func TestContributorMCPKillSwitchStopsButWindsDown(t *testing.T) {
	c := newContributorLifecycleRig(t)
	c.claim(1)
	c.mustKill("stop", `{"agent":"sponsor/muse","repo":"myorg/repo1","reason":"claim spam"}`)
	const want = "stopped by alice (sponsor/muse@myorg/repo1): claim spam"
	for tool, args := range map[string]string{
		"claim_task": `{"repo":"myorg/repo1","number":1}`,
		"heartbeat":  `{"repo":"myorg/repo1","number":1}`,
	} {
		if text, refused := c.call(tool, args); !refused || !strings.Contains(text, want) {
			t.Errorf("%s while stopped = refused %v %q", tool, refused, text)
		}
	}
	for _, tool := range []string{"whoami", "list_tasks", "usage_status"} {
		if text, refused := c.call(tool, `{}`); refused {
			t.Errorf("%s while stopped: %s", tool, text)
		}
	}
	if text, refused := c.call("report_blocked", `{"repo":"myorg/repo1","number":1,"reason":"needs-decision"}`); refused {
		t.Fatalf("report_blocked while stopped: %s", text)
	}
	if text, refused := c.call("claim_task", `{"repo":"myorg/repo1","number":3}`); !refused || !strings.Contains(text, want) {
		t.Fatalf("claim with no claim held = refused %v %q", refused, text)
	}

	w := c.kill(http.MethodGet, "/api/contributors/mcp/kill", "", "alice", true)
	var listed []contributortrust.Switch
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil || len(listed) != 1 || listed[0].Scope() != "sponsor/muse@myorg/repo1" || listed[0].By != "alice" {
		t.Fatalf("list = %d %s", w.Code, w.Body.String())
	}

	c.mustKill("resume", `{"agent":"sponsor/muse","repo":"myorg/repo1"}`)
	c.claim(3)
	// An agent-wide stop refuses it too, and release still goes through.
	c.mustKill("stop", `{"agent":"sponsor/muse","reason":"second look"}`)
	if text, refused := c.call("heartbeat", `{"repo":"myorg/repo1","number":3}`); !refused || !strings.Contains(text, "(sponsor/muse): second look") {
		t.Errorf("heartbeat under an agent switch = refused %v %q", refused, text)
	}
	if text, refused := c.call("release_task", `{"repo":"myorg/repo1","number":3,"reason":"stopped"}`); refused {
		t.Fatalf("release_task while stopped: %s", text)
	}

	var stops, resumes int
	for _, e := range c.s.audit.Recent(50) {
		switch e.Action {
		case "external_agent_stop":
			if e.User != "alice" || !strings.Contains(e.Detail, "sponsor/muse") {
				t.Errorf("stop audit = %+v", e)
			}
			stops++
		case "external_agent_resume":
			if e.User != "alice" || !strings.Contains(e.Detail, "sponsor/muse@myorg/repo1") {
				t.Errorf("resume audit = %+v", e)
			}
			resumes++
		}
	}
	if stops != 2 || resumes != 1 {
		t.Errorf("audited %d stops and %d resumes, want 2 and 1", stops, resumes)
	}
}

// A switch thrown before a restart still refuses after it, and a resume
// before a restart stays resumed (KillSwitch.Restore at start-up).
func TestContributorMCPKillSwitchSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "contributor-kill-switch.json")
	before := newContributorToolRigAt(t, path)
	before.mustKill("stop", `{"repo":"myorg/repo1","reason":"maintenance"}`)
	before.mustKill("stop", `{"agent":"sponsor/other","reason":"unrelated"}`)

	after := newContributorToolRigAt(t, path)
	if got := after.s.externalAgentJoin.tools.policy.Kill.List(); len(got) != 2 {
		t.Fatalf("restored %d switches, want 2: %v", len(got), got)
	}
	if text, refused := after.call("claim_task", `{"repo":"myorg/repo1","number":1}`); !refused || !strings.Contains(text, "stopped by alice (myorg/repo1): maintenance") {
		t.Fatalf("claim after restart = refused %v %q", refused, text)
	}
	if text, refused := after.call("whoami", `{}`); refused {
		t.Fatalf("whoami after restart: %s", text)
	}
	after.mustKill("resume", `{"repo":"myorg/repo1"}`)

	again := newContributorToolRigAt(t, path)
	if got := again.s.externalAgentJoin.tools.policy.Kill.List(); len(got) != 1 || got[0].Agent != "sponsor/other" {
		t.Fatalf("after a resume and a restart = %v", got)
	}
	if text, refused := again.call("claim_task", `{"repo":"myorg/repo1","number":1}`); refused {
		t.Fatalf("claim after resume and restart: %s", text)
	}
}

// A saved set the hive cannot read stops the whole endpoint instead of
// lifting every switch, and the file is left for an owner to inspect.
func TestContributorMCPKillSwitchUnreadableFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "contributor-kill-switch.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := newContributorToolRigAt(t, path)
	if text, refused := c.call("claim_task", `{"repo":"myorg/repo1","number":1}`); !refused || !strings.Contains(text, "could not read its saved kill switches") {
		t.Fatalf("claim = refused %v %q", refused, text)
	}
	if data, _ := os.ReadFile(path); string(data) != "{not json" {
		t.Fatalf("the unreadable file was overwritten: %q", data)
	}
	c.mustKill("resume", `{}`)
	if text, refused := c.call("claim_task", `{"repo":"myorg/repo1","number":1}`); refused {
		t.Fatalf("claim after the owner resumed: %s", text)
	}
	if got, err := loadContributorKillSwitches(path); err != nil || !slices.Equal(got, []contributortrust.Switch{}) {
		t.Fatalf("saved set after resume = %v, %v", got, err)
	}
}
