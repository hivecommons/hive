package hub

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/hub/spoke"
)

func TestHubMCPVisibilityAndAudit(t *testing.T) {
	defer helperSetupTempDirs(t)()
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hub.example.com")
	mkUser(t, "alice")
	mkUser(t, "bob")
	if err := saveSaaSHive(&SaaSHive{ID: "hosted-private", Owner: "bob", WebhookRelayKey: "private-fixture-key"}); err != nil {
		t.Fatal(err)
	}
	s := newHandlerHub()
	var audit bytes.Buffer
	s.logger = slog.New(slog.NewJSONHandler(&audit, nil))
	s.registry.Hives = []RegistryEntry{
		{ID: "byo-public", HiveType: SelfServiceHiveType, IsPublic: true, LastHeartbeat: time.Now().Add(-time.Minute).Format(time.RFC3339), DashboardURL: "https://spoke.example.com/?token=fixture-secret"},
		{ID: "hosted-private", HiveType: "hosted", LastHeartbeat: time.Now().Add(-10 * time.Minute).Format(time.RFC3339)},
	}
	post := func(user, body string, status int, tool, outcome string) string {
		t.Helper()
		audit.Reset()
		r := httptest.NewRequest(http.MethodPost, "/api/hub/mcp", strings.NewReader(body))
		r.Header.Set("Origin", "https://hub.example.com")
		if user != "" {
			r.AddCookie(testAuthCookie(user))
		}
		w := httptest.NewRecorder()
		s.handleHubMCP(w, r)
		if w.Code != status {
			t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body.String())
		}
		var event map[string]any
		if err := json.Unmarshal(audit.Bytes(), &event); err != nil || event["actor"] != user || event["tool"] != tool || event["outcome"] != outcome {
			t.Fatalf("want one audit record for %q %q %q; got %s", user, tool, outcome, audit.String())
		}
		return w.Body.String()
	}
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	const call = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_hives"}}`
	post("", list, http.StatusUnauthorized, "", "unauthenticated")
	catalog := post("alice", list, http.StatusOK, "tools/list", "ok")
	if !strings.Contains(catalog, `"name":"list_hives"`) || strings.Contains(catalog, "write_preview") {
		t.Fatalf("unexpected tool catalogue: %s", catalog)
	}
	for _, tc := range []struct {
		user string
		want int
	}{{"alice", 1}, {"bob", 2}} {
		body := post(tc.user, call, http.StatusOK, "list_hives", "ok")
		var resp struct {
			Result struct {
				Content []struct{ Text string }
			}
		}
		if err := json.Unmarshal([]byte(body), &resp); err != nil || len(resp.Result.Content) != 1 {
			t.Fatalf("invalid response: %s", body)
		}
		var envelope struct {
			Data struct{ Hives []map[string]any }
		}
		text := resp.Result.Content[0].Text
		if err := json.Unmarshal([]byte(text), &envelope); err != nil || len(envelope.Data.Hives) != tc.want {
			t.Fatalf("%s got %s, want %d hives", tc.user, text, tc.want)
		}
		for i, hive := range envelope.Data.Hives {
			wantID := []string{"byo-public", "hosted-private"}[i]
			age, ok := hive["heartbeat_age_seconds"].(float64)
			if len(hive) != 5 || hive["id"] != wantID || hive["online"] != (i == 0) || !ok || age < float64(60+540*i) {
				t.Fatalf("unexpected row for %s: %#v", tc.user, hive)
			}
		}
		if strings.Contains(text, "token") || strings.Contains(text, "fixture") {
			t.Fatalf("credential-shaped data in answer: %s", text)
		}
	}
	post("alice", strings.Replace(call, "list_hives", "write_preview", 1), http.StatusOK, "tools/call", "invalid_params")
}

func TestHubMCPFleetHealthOwnerOnlyAndAudit(t *testing.T) {
	defer helperSetupTempDirs(t)()
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hub.example.com")
	mkUser(t, "alice")
	mkUser(t, "bob")
	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "carol", Hives: map[string]string{"bob-hive": "read"}}); err != nil {
		t.Fatal(err)
	}
	for _, h := range []*SaaSHive{
		{ID: "alice-hive", Owner: "alice", ProjectName: "Alice", WebhookRelayKey: "relay-fixture-secret"},
		{ID: "bob-hive", Owner: "bob", IsPublic: true, WebhookRelayKey: "relay-fixture-secret"},
	} {
		if err := saveSaaSHive(h); err != nil {
			t.Fatal(err)
		}
	}
	s := newHandlerHub()
	var audit bytes.Buffer
	s.logger = slog.New(slog.NewJSONHandler(&audit, nil))
	spend, limit, exhausted := int64(40), int64(100), false
	s.registry.Hives = []RegistryEntry{{
		ID: "alice-hive", HiveType: "hosted", LastHeartbeat: time.Now().Add(-time.Minute).Format(time.RFC3339),
		DashboardURL: "https://spoke.example.com/?token=fixture-secret", InferenceAuthError: "bearer fixture-secret rejected",
		GitHubAppTokenError: "fixture-secret", AuditChainHead: "fixture-secret",
		Agents: []AgentSummary{
			{Name: "scanner", State: "running", Backend: "claude", Enabled: true, BackendAuthLastError: "token fixture-secret expired"},
			{Name: "fixer", State: "stopped", Backend: "codex", QuotaExhausted: true, PausedReason: "fixture-secret"},
		},
		Providers:          []crux.ProviderStatus{{Provider: "claude", AuthState: "ok", AvailabilityState: "available", Evidence: "fixture-secret"}},
		BudgetCurrentSpend: &spend, BudgetLimit: &limit, BudgetExhausted: &exhausted,
		DataVolume: &spoke.DataVolumeReport{Bytes: 512, CapacityBytes: 1024, Percent: 50},
	}, {
		ID: "bob-hive", HiveType: "hosted", IsPublic: true, LastHeartbeat: time.Now().Format(time.RFC3339),
		Agents: []AgentSummary{{Name: "bob-agent", State: "running", Backend: "claude"}},
	}}
	post := func(user, body, tool, outcome string) []map[string]any {
		t.Helper()
		audit.Reset()
		r := httptest.NewRequest(http.MethodPost, "/api/hub/mcp", strings.NewReader(body))
		r.Header.Set("Origin", "https://hub.example.com")
		r.AddCookie(testAuthCookie(user))
		w := httptest.NewRecorder()
		s.handleHubMCP(w, r)
		var event map[string]any
		if err := json.Unmarshal(audit.Bytes(), &event); err != nil || event["actor"] != user || event["tool"] != tool || event["outcome"] != outcome {
			t.Fatalf("want one audit record for %q %q %q; got %s", user, tool, outcome, audit.String())
		}
		var resp struct {
			Result struct {
				Content []struct{ Text string }
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != http.StatusOK {
			t.Fatalf("invalid response %d: %s", w.Code, w.Body.String())
		}
		if len(resp.Result.Content) != 1 {
			return nil
		}
		text := resp.Result.Content[0].Text
		if lower := strings.ToLower(text); strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "bearer") || strings.Contains(lower, "http") {
			t.Fatalf("credential-shaped data in answer: %s", text)
		}
		var envelope struct {
			Data struct{ Hives []map[string]any }
		}
		if err := json.Unmarshal([]byte(text), &envelope); err != nil {
			t.Fatalf("invalid tool result: %s", text)
		}
		return envelope.Data.Hives
	}
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"fleet_health"}}`
	catalog := func() string {
		audit.Reset()
		r := httptest.NewRequest(http.MethodPost, "/api/hub/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Origin", "https://hub.example.com")
		r.AddCookie(testAuthCookie("alice"))
		w := httptest.NewRecorder()
		s.handleHubMCP(w, r)
		return w.Body.String()
	}()
	if !strings.Contains(catalog, `"name":"fleet_health"`) || !strings.Contains(catalog, `"name":"list_hives"`) {
		t.Fatalf("unexpected tool catalogue: %s", catalog)
	}

	hives := post("alice", call, "fleet_health", "ok")
	if len(hives) != 1 || hives[0]["id"] != "alice-hive" || hives[0]["name"] != "Alice" || hives[0]["online"] != true {
		t.Fatalf("alice should see only her hive: %#v", hives)
	}
	agents, _ := hives[0]["agents"].(map[string]any)
	disk, _ := hives[0]["disk"].(map[string]any)
	quota, _ := hives[0]["quota"].(map[string]any)
	details, _ := hives[0]["agent_details"].([]any)
	if agents["running"] != float64(1) || agents["stopped"] != float64(1) || agents["quota_exhausted"] != float64(1) ||
		disk["bytes"] != float64(512) || quota["budget_limit"] != float64(100) || len(details) != 2 {
		t.Fatalf("unexpected health row: %#v", hives[0])
	}
	if hives := post("bob", call, "fleet_health", "ok"); len(hives) != 1 || hives[0]["id"] != "bob-hive" {
		t.Fatalf("bob should see only his hive: %#v", hives)
	}
	// A read grant on a public hive is not owner access to its health.
	if hives := post("carol", call, "fleet_health", "ok"); len(hives) != 0 {
		t.Fatalf("carol must not see health for hives she does not own: %#v", hives)
	}
	post("alice", strings.Replace(call, `"fleet_health"}`, `"fleet_health","arguments":{"hive":"bob-hive"}}`, 1), "fleet_health", "invalid_params")
}
