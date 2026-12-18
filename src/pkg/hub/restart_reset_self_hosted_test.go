package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
)

// hivecommons/hive#20454: on a self-hosted hub every spoke registers by
// heartbeat and has no SaaS record, yet the restart-storm pill offered a
// reset link whose handler can only answer 404 "hive not found".

// TestMyHivesMarksHubProvisionedHives: the row flag the reset link reads is
// set only for a hive the hub's SaaS store holds.
func TestMyHivesMarksHubProvisionedHives(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	t.Cleanup(cleanup)
	const hostedID = "hosted-acme"
	if err := saveSaaSHive(&SaaSHive{ID: hostedID, Owner: "spoke-owner"}); err != nil {
		t.Fatalf("save hive: %v", err)
	}
	mustSaveAccessOwnerRoleUser(t, "spoke-owner", map[string]string{})
	s := newHandlerHub()
	s.registry.Hives = []RegistryEntry{
		{ID: selfRegisteredHiveID, Owner: "spoke-owner", Online: true},
		{ID: hostedID, Owner: "spoke-owner", Online: true},
	}

	rec := httptest.NewRecorder()
	s.handleMyHives(rec, reqWithUser(http.MethodGet, "/api/saas/my-hives", "", "spoke-owner"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var resp struct {
		Hives []MyHiveEntry `json:"hives"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := map[string]MyHiveEntry{}
	for _, h := range resp.Hives {
		got[h.ID] = h
	}
	self, ok := got[selfRegisteredHiveID]
	if !ok {
		t.Fatal("self-registered hive missing from My Hives")
	}
	if self.HubProvisioned {
		t.Errorf("heartbeat-registered hive marked hubProvisioned")
	}
	hosted, ok := got[hostedID]
	if !ok {
		t.Fatal("hosted hive missing from My Hives")
	}
	if !hosted.HubProvisioned {
		t.Errorf("hub-provisioned hive not marked hubProvisioned")
	}
}

// TestResetAgentRestartsExplainsMissingSaaSRecord: a reset for a hive the
// hub only knows from heartbeats says what to do, not "hive not found".
func TestResetAgentRestartsExplainsMissingSaaSRecord(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	t.Cleanup(cleanup)
	s := newHubServerForTest(t)
	mkUser(t, "owner")
	s.registry.Hives = []RegistryEntry{{ID: selfRegisteredHiveID, Owner: "owner", Agents: []AgentSummary{{Name: "scanner"}}}}

	req := httptest.NewRequest(http.MethodPost, "/api/saas/hives/"+selfRegisteredHiveID+"/agents/scanner/restarts/reset", nil)
	req.SetPathValue("id", selfRegisteredHiveID)
	req.SetPathValue("agent", "scanner")
	req.AddCookie(testAuthCookie("owner"))
	rec := httptest.NewRecorder()
	s.handleResetAgentRestarts(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "hive not found") || !strings.Contains(body, "not provisioned by this hub") {
		t.Fatalf("body = %s, want the not-provisioned explanation", body)
	}
}

// TestRestartStormResetLinkOnlyForHubProvisionedHives renders the pill for
// a heartbeat-registered hive and a hub-provisioned one: only the latter,
// whose SaaS record can hold the reset, carries the link.
func TestRestartStormResetLinkOnlyForHubProvisionedHives(t *testing.T) {
	src := strings.Join([]string{
		"function esc(s) { return String(s || ''); }",
		"function escAttr(s) { return String(s || ''); }",
		jsFunc(t, "roleAtLeast"),
		jsFunc(t, "restartStormCount"),
		jsFunc(t, "restartStormSummary"),
		"var storm = [{name: 'scanner', restartProblem: 'agent restarts: scanner ×5/24h (crash)', restarts: {last_24h: 5}}];",
		"var result = {",
		"  heartbeat: restartStormSummary({id: 'self-registered', role: 'owner', agentVerdicts: storm}),",
		"  provisioned: restartStormSummary({id: 'hosted-acme', role: 'owner', hubProvisioned: true, agentVerdicts: storm}),",
		"  reader: restartStormSummary({id: 'hosted-acme', role: 'read', hubProvisioned: true, agentVerdicts: storm}),",
		"};",
		"process.stdout.write(JSON.stringify(result));",
	}, "\n")
	cmd := exec.Command("node", "-e", src)
	stdout, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("node failed: %v\nstderr:\n%s", err, ee.Stderr)
		}
		t.Skipf("node unavailable: %v", err)
	}
	var got struct{ Heartbeat, Provisioned, Reader string }
	if err := json.Unmarshal(stdout, &got); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	const link = "reset-agent-restarts"
	if !strings.Contains(got.Heartbeat, "agent restarts: scanner") {
		t.Fatalf("heartbeat hive pill missing: %s", got.Heartbeat)
	}
	if strings.Contains(got.Heartbeat, link) {
		t.Errorf("heartbeat-registered hive shows the reset link: %s", got.Heartbeat)
	}
	if !strings.Contains(got.Provisioned, link) {
		t.Errorf("hub-provisioned hive lacks the reset link: %s", got.Provisioned)
	}
	if strings.Contains(got.Reader, link) {
		t.Errorf("non-owner sees the reset link: %s", got.Reader)
	}
}
