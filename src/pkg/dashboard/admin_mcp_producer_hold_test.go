package dashboard

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func decodeMCPData[T any](t *testing.T, text string) T {
	t.Helper()
	var env struct {
		Data T `json:"data"`
	}
	if err := json.Unmarshal([]byte(text), &env); err != nil {
		t.Fatalf("decode MCP data %q: %v", text, err)
	}
	return env.Data
}

func TestAdminMCPProducerHoldReadMatchesDashboardState(t *testing.T) {
	s, _ := drainTestServer(t)
	s.authToken = "secret"
	s.statusMu.Lock()
	s.status = &StatusPayload{
		HiveID:   "test-hive",
		Governor: FrontendGovernor{Active: true, Mode: "quiet"},
	}
	s.statusMu.Unlock()

	dashState := engageDrain(t, s, map[string]any{
		"action": "hold",
		"for_s":  7200,
		"reason": "maintenance window",
	})
	if !dashState.Engaged || dashState.Until == "" || dashState.SetBy == "" || dashState.SetAt == "" {
		t.Fatalf("dashboard engage = %+v, want engaged with until, set_by, set_at", dashState)
	}

	h := s.authenticate(s.roleEnforcement(s.securityHeaders(s.mux)))
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})

	// 1. settings_read section producer_hold matches dashboard state.
	rawSection := owner(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"settings_read","arguments":{"section":"producer_hold"}}}`)
	gotSection := decodeMCPData[producerHoldState](t, rawSection)
	if !gotSection.Engaged || gotSection.Until != dashState.Until || gotSection.Reason != "maintenance window" ||
		gotSection.SavedCount != 4 || gotSection.SetBy != dashState.SetBy || gotSection.SetAt != dashState.SetAt {
		t.Fatalf("settings_read(producer_hold) = %+v, want %+v", gotSection, dashState)
	}
	if len(gotSection.Producers) != 1 || gotSection.Producers[0] != "strategist" {
		t.Fatalf("settings_read(producer_hold) producers = %v, want [strategist]", gotSection.Producers)
	}

	// 2. hive_status reports the reduced governor.producer_hold summary without owner-only fields.
	rawSummary := owner(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"hive_status","arguments":{}}}`)
	gotSummary := decodeMCPData[struct {
		Governor struct {
			Mode         string         `json:"mode"`
			ProducerHold map[string]any `json:"producer_hold"`
		} `json:"governor"`
	}](t, rawSummary)
	if gotSummary.Governor.ProducerHold == nil || gotSummary.Governor.ProducerHold["engaged"] != true ||
		gotSummary.Governor.ProducerHold["until"] != dashState.Until || gotSummary.Governor.ProducerHold["saved_count"] != float64(4) {
		t.Fatalf("hive_status governor.producer_hold = %+v, want engaged with until=%q saved_count=4", gotSummary.Governor.ProducerHold, dashState.Until)
	}
	for _, secretKey := range []string{"reason", "set_by", "set_at", "producers"} {
		if _, leaked := gotSummary.Governor.ProducerHold[secretKey]; leaked {
			t.Fatalf("hive_status governor.producer_hold leaked owner-only key %q: %+v", secretKey, gotSummary.Governor.ProducerHold)
		}
	}

	// 3. fleet_status reports the reduced governor.producer_hold summary without owner-only fields.
	rawFleet := owner(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fleet_status","arguments":{}}}`)
	gotFleet := decodeMCPData[struct {
		Governor struct {
			Mode         string         `json:"mode"`
			ProducerHold map[string]any `json:"producer_hold"`
		} `json:"governor"`
	}](t, rawFleet)
	if gotFleet.Governor.ProducerHold == nil || gotFleet.Governor.ProducerHold["engaged"] != true ||
		gotFleet.Governor.ProducerHold["until"] != dashState.Until || gotFleet.Governor.ProducerHold["saved_count"] != float64(4) {
		t.Fatalf("fleet_status governor.producer_hold = %+v, want engaged with until=%q saved_count=4", gotFleet.Governor.ProducerHold, dashState.Until)
	}
	for _, secretKey := range []string{"reason", "set_by", "set_at", "producers"} {
		if _, leaked := gotFleet.Governor.ProducerHold[secretKey]; leaked {
			t.Fatalf("fleet_status governor.producer_hold leaked owner-only key %q: %+v", secretKey, gotFleet.Governor.ProducerHold)
		}
	}

	// After dashboard release, MCP reads reflect the released state immediately.
	doPost(s, "/api/producers/hold", map[string]any{"action": "release"})
	afterSection := decodeMCPData[producerHoldState](t, owner(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"settings_read","arguments":{"section":"producer_hold"}}}`))
	if afterSection.Engaged || afterSection.SavedCount != 0 {
		t.Fatalf("settings_read after release = %+v, want disengaged", afterSection)
	}
	afterSummary := decodeMCPData[struct {
		Governor struct {
			ProducerHold *producerHoldStatus `json:"producer_hold"`
		} `json:"governor"`
	}](t, owner(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"hive_status","arguments":{}}}`))
	if afterSummary.Governor.ProducerHold != nil {
		t.Fatalf("hive_status after release still reported producer_hold: %+v", afterSummary.Governor.ProducerHold)
	}
}

func TestAdminMCPProducerHoldWriteEngageExtendAndRelease(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")

	s, g := drainTestServer(t)
	s.authToken = "secret"
	original := copyCadences(g)

	h := s.authenticate(s.roleEnforcement(s.securityHeaders(s.mux)))
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})

	preview := func(args string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"governor.producer_hold","args":` + args + `}}}`
	}
	confirm := func(id string) string {
		return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`
	}

	// 1. Engage with action=hold, for_s=28800 (8h).
	before := time.Now().UTC()
	holdPreviewText := owner(preview(`{"action":"hold","for_s":28800,"reason":"overnight drain"}`))
	if !strings.Contains(holdPreviewText, "strategist") {
		t.Fatalf("hold preview did not name producer strategist: %s", holdPreviewText)
	}
	holdResultText := owner(confirm(confirmationID(t, holdPreviewText)))
	after := time.Now().UTC()
	if !strings.Contains(holdResultText, `"write_result"`) {
		t.Fatalf("hold confirm failed: %s", holdResultText)
	}

	if !g.ProducerHold.Engaged || g.ProducerHold.Until == nil {
		t.Fatalf("hold not engaged: %+v", g.ProducerHold)
	}
	wantMin := before.Add(8*time.Hour - 5*time.Second)
	wantMax := after.Add(8*time.Hour + 5*time.Second)
	if g.ProducerHold.Until.Before(wantMin) || g.ProducerHold.Until.After(wantMax) {
		t.Fatalf("until = %s, want within [%s, %s]", g.ProducerHold.Until.Format(time.RFC3339), wantMin.Format(time.RFC3339), wantMax.Format(time.RFC3339))
	}
	if g.ProducerHold.SetBy == "" || g.ProducerHold.SetAt == nil || g.ProducerHold.SetAt.IsZero() {
		t.Fatalf("expected set_by and set_at to be populated, got %+v", g.ProducerHold)
	}
	for modeName, mode := range g.Modes {
		if got := mode.Cadences["strategist"]; got != "pause" {
			t.Errorf("mode %s: strategist = %q, want pause", modeName, got)
		}
		for _, other := range []string{"scanner", "adjudicator", "reviewer"} {
			if got, want := mode.Cadences[other], original[modeName][other]; got != want {
				t.Errorf("mode %s: non-producer %s = %q, want %q", modeName, other, got, want)
			}
		}
	}

	holdAudits := s.audit.RecentWithPrefixSince(before.Add(-time.Second), "producer_hold")
	if len(holdAudits) != 1 || !strings.Contains(holdAudits[0].Detail, "via=admin-mcp") {
		t.Fatalf("producer_hold audit rows = %+v, want 1 row with via=admin-mcp", holdAudits)
	}

	// 2. Bare action=hold on an engaged timed hold is a no-op that preserves its deadline.
	savedSurge := g.ProducerHold.Saved["surge"]["strategist"]
	firstUntil := *g.ProducerHold.Until
	barePreviewText := owner(preview(`{"action":"hold"}`))
	if !strings.Contains(barePreviewText, "already engaged") || !strings.Contains(barePreviewText, "no-op") {
		t.Fatalf("bare hold preview while engaged = %s, want already engaged / no-op", barePreviewText)
	}
	if got := owner(confirm(confirmationID(t, barePreviewText))); !strings.Contains(got, `"write_result"`) {
		t.Fatalf("bare hold confirm failed: %s", got)
	}
	if g.ProducerHold.Until == nil || !g.ProducerHold.Until.Equal(firstUntil) {
		t.Fatalf("bare hold removed or changed deadline: got %v, want %v", g.ProducerHold.Until, firstUntil)
	}
	if g.ProducerHold.Reason != "overnight drain" {
		t.Fatalf("bare hold altered reason: got %q, want overnight drain", g.ProducerHold.Reason)
	}
	if holdAudits = s.audit.RecentWithPrefixSince(before.Add(-time.Second), "producer_hold"); len(holdAudits) != 1 {
		t.Fatalf("bare hold wrote extra audit rows: %+v", holdAudits)
	}

	// 3. Extend the active hold without overwriting saved originals.
	extPreviewText := owner(preview(`{"action":"hold","for_s":43200}`))
	if !strings.Contains(extPreviewText, "strategist") {
		t.Fatalf("extend preview did not name producer strategist: %s", extPreviewText)
	}
	if got := owner(confirm(confirmationID(t, extPreviewText))); !strings.Contains(got, `"write_result"`) {
		t.Fatalf("extend confirm failed: %s", got)
	}
	if g.ProducerHold.Saved["surge"]["strategist"] != savedSurge {
		t.Fatalf("extend overwrote saved surge cadence: got %q, want %q", g.ProducerHold.Saved["surge"]["strategist"], savedSurge)
	}
	if !g.ProducerHold.Until.After(firstUntil) {
		t.Fatalf("extend did not move until forward: first=%s now=%s", firstUntil.Format(time.RFC3339), g.ProducerHold.Until.Format(time.RFC3339))
	}
	if g.ProducerHold.Reason != "overnight drain" {
		t.Fatalf("extend cleared reason: got %q, want overnight drain", g.ProducerHold.Reason)
	}
	holdAudits = s.audit.RecentWithPrefixSince(before.Add(-time.Second), "producer_hold")
	if len(holdAudits) != 2 || !strings.Contains(holdAudits[1].Detail, "via=admin-mcp") || !strings.Contains(holdAudits[1].Detail, "extended=true") {
		t.Fatalf("extend audit rows = %+v, want 2nd row with via=admin-mcp and extended=true", holdAudits)
	}

	// 4. Release restores saved cadences byte-for-byte and writes via=admin-mcp.
	relPreviewText := owner(preview(`{"action":"release"}`))
	if !strings.Contains(relPreviewText, "strategist") {
		t.Fatalf("release preview did not name producer strategist: %s", relPreviewText)
	}
	if got := owner(confirm(confirmationID(t, relPreviewText))); !strings.Contains(got, `"write_result"`) {
		t.Fatalf("release confirm failed: %s", got)
	}
	if g.ProducerHold.Engaged || g.ProducerHold.Saved != nil {
		t.Fatalf("release left Drain mode engaged or saved non-nil: %+v", g.ProducerHold)
	}
	for modeName, agents := range original {
		for agent, cad := range agents {
			if got := g.Modes[modeName].Cadences[agent]; got != cad {
				t.Errorf("%s/%s = %q after release, want %q", modeName, agent, got, cad)
			}
		}
	}
	relAudits := s.audit.RecentWithPrefixSince(before.Add(-time.Second), "producer_release")
	if len(relAudits) != 1 || !strings.Contains(relAudits[0].Detail, "via=admin-mcp") {
		t.Fatalf("producer_release audit rows = %+v, want 1 row with via=admin-mcp", relAudits)
	}
}

func TestAdminMCPProducerHoldIsOwnerOnly(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")

	s, g := drainTestServer(t)
	s.authToken = "secret"
	h := s.authenticate(s.roleEnforcement(s.securityHeaders(s.mux)))
	member := adminMCPAs(t, h, map[string]string{"X-Hive-User": "alice", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})

	if got := member(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"settings_read","arguments":{"section":"producer_hold"}}}`); !strings.Contains(got, "owner access required") {
		t.Fatalf("read-write settings_read(producer_hold) = %s, want owner access required", got)
	}
	if got := member(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"governor.producer_hold","args":{"action":"hold","for_s":3600}}}}`); !strings.Contains(got, "owner access required") {
		t.Fatalf("read-write write_preview(governor.producer_hold) = %s, want owner access required", got)
	}
	if g.ProducerHold.Engaged {
		t.Fatal("refused non-owner request engaged Drain mode")
	}

	// Engage Drain mode as owner and verify non-owner status endpoints only see
	// the reduced summary {engaged, until, saved_count} without owner-only fields.
	s.statusMu.Lock()
	s.status = &StatusPayload{
		HiveID:   "test-hive",
		Governor: FrontendGovernor{Active: true, Mode: "quiet"},
	}
	s.statusMu.Unlock()
	dashState := engageDrain(t, s, map[string]any{
		"action": "hold",
		"for_s":  7200,
		"reason": "owner-only incident note",
	})
	for _, tc := range []struct {
		tool string
		req  string
	}{
		{"hive_status", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"hive_status","arguments":{}}}`},
		{"fleet_status", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fleet_status","arguments":{}}}`},
	} {
		raw := member(tc.req)
		got := decodeMCPData[struct {
			Governor struct {
				ProducerHold map[string]any `json:"producer_hold"`
			} `json:"governor"`
		}](t, raw)
		if got.Governor.ProducerHold == nil || got.Governor.ProducerHold["engaged"] != true ||
			got.Governor.ProducerHold["until"] != dashState.Until || got.Governor.ProducerHold["saved_count"] != float64(4) {
			t.Fatalf("non-owner %s governor.producer_hold = %+v, want reduced summary", tc.tool, got.Governor.ProducerHold)
		}
		for _, secretKey := range []string{"reason", "set_by", "set_at", "producers"} {
			if _, leaked := got.Governor.ProducerHold[secretKey]; leaked {
				t.Fatalf("non-owner %s leaked owner-only key %q: %+v", tc.tool, secretKey, got.Governor.ProducerHold)
			}
		}
		if strings.Contains(raw, "owner-only incident note") {
			t.Fatalf("non-owner %s leaked drain reason in payload: %s", tc.tool, raw)
		}
	}
}

func TestAdminMCPProducerHoldRemovedFromParityAllowlist(t *testing.T) {
	data, err := os.ReadFile("settings_parity_allowlist.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "governor.producer_hold.") {
			t.Errorf("settings_parity_allowlist.txt still allowlists %q", trimmed)
		}
	}
}
