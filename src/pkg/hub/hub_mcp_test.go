package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/adminmcp"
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
	if !strings.Contains(catalog, `"name":"list_hives"`) || !strings.Contains(catalog, `"name":"list_registry"`) || strings.Contains(catalog, "write_apply") {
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
	post("alice", strings.Replace(call, "list_hives", "write_apply", 1), http.StatusOK, "tools/call", "invalid_params")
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
			{Name: "scanner", State: "running", Backend: "claude", Model: "claude-fixture-model", Enabled: true, BackendAuthLastError: "token fixture-secret expired"},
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
	first, _ := details[0].(map[string]any)
	second, _ := details[1].(map[string]any)
	if first["model"] != "claude-fixture-model" {
		t.Fatalf("scanner should report its effective model: %#v", first)
	}
	if _, reported := second["model"]; reported {
		t.Fatalf("fixer reported no model, so the field must be omitted: %#v", second)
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

// hubMCPToolCall posts one request to the hub MCP as user and returns the
// tool result's data (nil on an RPC error), the raw body and the one audit
// record the call wrote.
func hubMCPToolCall(t *testing.T, s *HubServer, audit *bytes.Buffer, user, body string) (map[string]any, string, map[string]any) {
	t.Helper()
	audit.Reset()
	r := httptest.NewRequest(http.MethodPost, "/api/hub/mcp", strings.NewReader(body))
	r.Header.Set("Origin", "https://hub.example.com")
	r.AddCookie(testAuthCookie(user))
	w := httptest.NewRecorder()
	s.handleHubMCP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var event map[string]any
	if err := json.Unmarshal(audit.Bytes(), &event); err != nil || event["actor"] != user {
		t.Fatalf("want one audit record for %q; got %s", user, audit.String())
	}
	var resp struct {
		Result struct {
			Content []struct{ Text string }
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid response: %s", w.Body.String())
	}
	if len(resp.Result.Content) != 1 {
		return nil, w.Body.String(), event
	}
	var envelope struct{ Data map[string]any }
	if err := json.Unmarshal([]byte(resp.Result.Content[0].Text), &envelope); err != nil {
		t.Fatalf("invalid tool result: %s", resp.Result.Content[0].Text)
	}
	return envelope.Data, w.Body.String(), event
}

type hubMCPFakeWriter struct {
	mu   sync.Mutex
	reqs []adminmcp.WriteRequest
}

func (f *hubMCPFakeWriter) ExecuteWrite(_ context.Context, req adminmcp.WriteRequest) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	return map[string]any{"status": "paused", "dashboard_token": "spoke-fixture-secret"}, nil
}

func (f *hubMCPFakeWriter) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.reqs {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

func TestHubMCPWritesForwardAsCallerToHostedHive(t *testing.T) {
	defer helperSetupTempDirs(t)()
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hub.example.com")
	mkUser(t, "alice")
	mkUser(t, "bob")
	for _, u := range []*SaaSUser{
		{GitHubUsername: "carol", Hives: map[string]string{"alice-hive": "read-write"}},
		{GitHubUsername: "dave", Hives: map[string]string{"alice-hive": "read"}},
	} {
		if err := saveSaaSUser(u); err != nil {
			t.Fatal(err)
		}
	}
	if err := saveSaaSHive(&SaaSHive{ID: "alice-hive", Owner: "alice", WebhookRelayKey: "relay-fixture-secret"}); err != nil {
		t.Fatal(err)
	}
	s := newHandlerHub()
	var audit bytes.Buffer
	s.logger = slog.New(slog.NewJSONHandler(&audit, nil))
	s.registry.Hives = []RegistryEntry{
		{ID: "alice-hive", HiveType: "hosted", LastHeartbeat: time.Now().Format(time.RFC3339)},
		{ID: "byo-hive", HiveType: SelfServiceHiveType, IsPublic: true, LastHeartbeat: time.Now().Format(time.RFC3339)},
	}

	// The fake spoke stands in for the hosted hive's ingress and its admin
	// MCP: it resolves the caller from the forwarded hub session (as the
	// ingress auth-check does) and runs the real admin MCP handler, which
	// re-checks writes_enabled at confirm and binds confirmations to the actor.
	var writesOn atomic.Bool
	writesOn.Store(true)
	var hits atomic.Int32
	var forwarded sync.Map
	writer := &hubMCPFakeWriter{}
	pending := adminmcp.NewMemoryPendingStore()
	spokeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/api/admin/mcp" || r.Header.Get("Authorization") != "" || r.Header.Get(proxyAuthHeader) != "" || r.Header.Get("X-Hive-User") != "" {
			t.Errorf("hub sent a credential or identity header, or the wrong path: %s %v", r.URL.Path, r.Header)
		}
		login := ""
		for _, v := range hubSessionCookieValues(r) {
			forwarded.Store(v, true)
			if l, ok := s.verifyHubUserCookie(v); ok {
				login = l
			}
		}
		if login == "" {
			http.Error(w, "unauthenticated", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Set-Cookie", "hive_session=spoke-fixture-secret")
		adminmcp.NewHandler(nil,
			adminmcp.WithWritesEnabled(writesOn.Load()),
			adminmcp.WithActor(login),
			adminmcp.WithWriteClient(writer),
			adminmcp.WithPendingStore(pending),
			adminmcp.WithHiveID("dashboard"),
		).ServeHTTP(w, r)
	}))
	defer spokeSrv.Close()
	origEndpoint, origGuard := hubMCPSpokeEndpoint, hiveConfigSSRFGuard
	hubMCPSpokeEndpoint = func(id string) string { return spokeSrv.URL + "/api/admin/mcp" }
	hiveConfigSSRFGuard = func(context.Context, string) bool { return false }
	t.Cleanup(func() { hubMCPSpokeEndpoint, hiveConfigSSRFGuard = origEndpoint, origGuard })

	preview := func(user, hive, op string) (map[string]any, string, map[string]any) {
		return hubMCPToolCall(t, s, &audit, user, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"hive":"`+hive+`","operation":"`+op+`","args":{"agent":"scanner"}}}}`)
	}
	confirm := func(user, hive, id string) (map[string]any, string, map[string]any) {
		return hubMCPToolCall(t, s, &audit, user, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"hive":"`+hive+`","confirmation_id":"`+id+`"}}}`)
	}
	wantAudit := func(event map[string]any, outcome, target, operation string) {
		t.Helper()
		if event["outcome"] != outcome || event["target"] != target || event["operation"] != operation {
			t.Fatalf("audit = %v, want outcome %q target %q operation %q", event, outcome, target, operation)
		}
	}
	noCredential := func(body string) {
		t.Helper()
		if strings.Contains(body, "fixture-secret") || strings.Contains(body, "hive_session") || strings.Contains(body, "hive_hub_user") {
			t.Fatalf("credential crossed the hub response: %s", body)
		}
		forwarded.Range(func(session, _ any) bool {
			if strings.Contains(body, session.(string)) {
				t.Fatalf("the caller's session crossed the hub response: %s", body)
			}
			return true
		})
	}

	_, catalog, _ := hubMCPToolCall(t, s, &audit, "alice", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if !strings.Contains(catalog, `"name":"write_preview"`) || !strings.Contains(catalog, `"name":"write_confirm"`) || !strings.Contains(catalog, `"readOnlyHint":false`) {
		t.Fatalf("write tools missing or marked read-only: %s", catalog)
	}

	data, body, event := preview("alice", "alice-hive", "agent.pause")
	id, _ := data["confirmation_id"].(string)
	if data["type"] != "write_preview" || data["hive"] != "alice-hive" || id == "" {
		t.Fatalf("unexpected preview: %s", body)
	}
	noCredential(body)
	wantAudit(event, "ok", "alice-hive", "agent.pause")

	// A hub session without a role on the target is refused at confirm,
	// before anything reaches the hive.
	before := hits.Load()
	data, _, event = confirm("bob", "alice-hive", id)
	if data["error"] != "no_write_role" || hits.Load() != before {
		t.Fatalf("bob must be refused at the hub: %#v", data)
	}
	wantAudit(event, "no_write_role", "alice-hive", "")

	// A role held at preview but revoked before confirm is refused at confirm.
	data, _, _ = preview("carol", "alice-hive", "agent.pause")
	carolID, _ := data["confirmation_id"].(string)
	if carolID == "" {
		t.Fatalf("read-write grant should preview: %#v", data)
	}
	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "carol", Hives: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	before = hits.Load()
	if data, _, event = confirm("carol", "alice-hive", carolID); data["error"] != "no_write_role" || hits.Load() != before {
		t.Fatalf("revoked caller must be refused at confirm: %#v", data)
	}
	wantAudit(event, "no_write_role", "alice-hive", "agent.pause")
	if data, _, _ = preview("dave", "alice-hive", "agent.pause"); data["error"] != "no_write_role" {
		t.Fatalf("a read grant must not write: %#v", data)
	}

	// Only a confirmation the hub issued to this caller for this hive is
	// sent. One pending on the hive for alice but previewed outside the hub
	// (here an operation off the hub allowlist) is refused before the hive
	// is reached, as is the hub's own id named against another hive.
	if err := pending.Put(context.Background(), adminmcp.PendingConfirmation{ID: "off-hub-id", Operation: "hive.restart", Hive: "dashboard", Actor: "alice", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := saveSaaSHive(&SaaSHive{ID: "alice-other", Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	before = hits.Load()
	for _, c := range []struct{ hive, id string }{{"alice-hive", "off-hub-id"}, {"alice-hive", "never-issued"}, {"alice-other", id}} {
		data, _, event = confirm("alice", c.hive, c.id)
		if data["error"] != "unknown_confirmation" || hits.Load() != before {
			t.Fatalf("confirm %s on %s must be refused at the hub: %#v", c.id, c.hive, data)
		}
		wantAudit(event, "unknown_confirmation", c.hive, "")
	}

	data, body, event = confirm("alice", "alice-hive", id)
	if data["type"] != "write_result" || data["hive"] != "alice-hive" || strings.Join(writer.paths(), ",") != "POST /api/pause/scanner" {
		t.Fatalf("alice's confirm should run once as the pause: %s", body)
	}
	noCredential(body)
	wantAudit(event, "ok", "alice-hive", "agent.pause")
	aliceRan := id

	// The target turning writes off after the preview refuses the confirm.
	data, _, _ = preview("alice", "alice-hive", "agent.resume")
	id, _ = data["confirmation_id"].(string)
	writesOn.Store(false)
	data, _, event = confirm("alice", "alice-hive", id)
	if msg, _ := data["message"].(string); data["error"] != "hive_refused" || !strings.Contains(msg, "disabled") || len(writer.paths()) != 1 {
		t.Fatalf("writes disabled on the target must refuse the confirm: %#v", data)
	}
	wantAudit(event, "hive_refused", "alice-hive", "agent.resume")

	// A confirmation that ran is forgotten: naming it again is refused at
	// the hub.
	before = hits.Load()
	if data, _, _ = confirm("alice", "alice-hive", aliceRan); data["error"] != "unknown_confirmation" || hits.Load() != before {
		t.Fatalf("a used confirmation must not be sent again: %#v", data)
	}

	// An expired confirmation is refused at the hub.
	s.hubMCPConfirms.issue("alice", "alice-hive", "agent.pause", map[string]any{"confirmation_id": "stale-id"}, time.Now().Add(-time.Hour))
	if _, ok := s.hubMCPConfirms.lookup("alice", "alice-hive", "stale-id", time.Now()); ok {
		t.Fatal("an expired confirmation must not be honoured")
	}

	before = hits.Load()
	data, _, event = preview("alice", "byo-hive", "agent.pause")
	if data["error"] != "self_hosted_writes_unsupported" || hits.Load() != before {
		t.Fatalf("self-hosted target must be refused: %#v", data)
	}
	wantAudit(event, "self_hosted_writes_unsupported", "byo-hive", "agent.pause")

	if _, _, event = preview("alice", "alice-hive", "hive.restart"); event["outcome"] != "invalid_params" {
		t.Fatalf("an operation outside the hub allowlist must be invalid: %v", event)
	}
	if _, _, event = preview("alice", "Alice-Hive.evil.example", "agent.pause"); event["outcome"] != "invalid_params" {
		t.Fatalf("a hive that is not one DNS label must be invalid: %v", event)
	}
}

func TestHubMCPRegistryAndTrustTiersArePublicOnly(t *testing.T) {
	defer helperSetupTempDirs(t)()
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hub.example.com")
	mkUser(t, "bob")
	if err := saveSaaSHive(&SaaSHive{ID: "bob-private", Owner: "bob"}); err != nil {
		t.Fatal(err)
	}
	s := newHandlerHub()
	var audit bytes.Buffer
	s.logger = slog.New(slog.NewJSONHandler(&audit, nil))
	now := time.Now().Format(time.RFC3339)
	s.registry.Hives = []RegistryEntry{
		{ID: "hosted-public", Name: "Hosted", HiveType: "hosted", IsPublic: true, Org: "acme", Repos: []string{"acme/app"}, Version: "6.1.0", LastHeartbeat: now,
			DashboardURL: "https://spoke.example.com/?token=fixture-secret", InferenceAuthError: "bearer fixture-secret",
			Leaderboard: []LeaderboardEntry{{GitHubUsername: "alice", TrustTier: "trusted"}}},
		{ID: "byo-public", Name: "BYO", HiveType: SelfServiceHiveType, IsPublic: true, Online: true, LastHeartbeat: now,
			Leaderboard: []LeaderboardEntry{{GitHubUsername: "Alice", TrustTier: "new"}}},
		{ID: "bob-private", Name: "Private", HiveType: "hosted", LastHeartbeat: now,
			Leaderboard: []LeaderboardEntry{{GitHubUsername: "alice", TrustTier: "maintainer"}}},
	}
	call := func(name, args string) (map[string]any, string, map[string]any) {
		return hubMCPToolCall(t, s, &audit, "bob", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`)
	}

	// bob owns bob-private, but the registry lists public hives only.
	data, body, event := call("list_registry", `{}`)
	hives, _ := data["hives"].([]any)
	if event["outcome"] != "ok" || len(hives) != 2 {
		t.Fatalf("want the two public hives: %s", body)
	}
	first, _ := hives[0].(map[string]any)
	repos, _ := first["repos"].([]any)
	if len(first) != 8 || first["id"] != "byo-public" || first["hive_type"] != SelfServiceHiveType || hives[1].(map[string]any)["org"] != "acme" || len(repos) != 0 {
		t.Fatalf("unexpected registry rows: %s", body)
	}
	if lower := strings.ToLower(body); strings.Contains(lower, "secret") || strings.Contains(lower, "http") || strings.Contains(lower, "bearer") {
		t.Fatalf("non-public field in registry answer: %s", body)
	}

	data, body, _ = call("contributor_trust_tiers", `{"login":"ALICE"}`)
	tiers, _ := data["hives"].([]any)
	if len(tiers) != 2 || tiers[0].(map[string]any)["trust_tier"] != "new" || tiers[1].(map[string]any)["trust_tier"] != "trusted" || strings.Contains(body, "maintainer") {
		t.Fatalf("want alice's tiers on public hives only: %s", body)
	}
	if _, _, event = call("contributor_trust_tiers", `{}`); event["outcome"] != "invalid_params" {
		t.Fatalf("login is required: %v", event)
	}
	if _, _, event = call("list_registry", `{"hive":"bob-private"}`); event["outcome"] != "invalid_params" {
		t.Fatalf("unknown argument must be invalid: %v", event)
	}
}

// TestHubMCPPublicRowsAgreeAcrossSurfaces pins #23626: list_hives,
// list_registry and GET /api/registry decide public rows with one rule, so
// they never disagree about the same hive.
func TestHubMCPPublicRowsAgreeAcrossSurfaces(t *testing.T) {
	defer helperSetupTempDirs(t)()
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hub.example.com")
	mkUser(t, "alice")
	for _, h := range []*SaaSHive{
		{ID: "hosted-public", Owner: "bob", IsPublic: true},
		// Made private since its last heartbeat: the registry row still says public.
		{ID: "hosted-flipped", Owner: "bob"},
	} {
		if err := saveSaaSHive(h); err != nil {
			t.Fatal(err)
		}
	}
	s := newHandlerHub()
	var audit bytes.Buffer
	s.logger = slog.New(slog.NewJSONHandler(&audit, nil))
	beat := func(ago time.Duration) string { return time.Now().Add(-ago).Format(time.RFC3339) }
	s.registry.Hives = []RegistryEntry{
		{ID: "hosted-public", Name: "Shared", HiveType: "hosted", IsPublic: true, Online: true, LastHeartbeat: beat(time.Minute)},
		{ID: "hosted-flipped", Name: "Flipped", HiveType: "hosted", IsPublic: true, Online: true, LastHeartbeat: beat(time.Minute)},
		// Duplicate BYO rows of the public hosted hive: the stored Online flag
		// is stale in both, so only the swept flag decides.
		{ID: "byo-dup-offline", Name: "Shared", HiveType: SelfServiceHiveType, IsPublic: true, Online: true, LastHeartbeat: beat(10 * time.Minute)},
		{ID: "byo-dup-online", Name: "Shared", HiveType: SelfServiceHiveType, IsPublic: true, LastHeartbeat: beat(time.Minute)},
	}
	want := []string{"byo-dup-online", "hosted-public"}

	ids := func(rows []any) []string {
		out := []string{}
		for _, r := range rows {
			out = append(out, r.(map[string]any)["id"].(string))
		}
		slices.Sort(out)
		return out
	}
	for _, tool := range []string{"list_hives", "list_registry"} {
		data, body, _ := hubMCPToolCall(t, s, &audit, "alice", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":{}}}`)
		rows, _ := data["hives"].([]any)
		if got := ids(rows); !slices.Equal(got, want) {
			t.Fatalf("%s listed %v, want %v: %s", tool, got, want, body)
		}
	}

	w := httptest.NewRecorder()
	s.handleRegistry(w, httptest.NewRequest(http.MethodGet, "/api/registry", nil))
	var reg struct{ Hives []RegistryEntry }
	if err := json.Unmarshal(w.Body.Bytes(), &reg); err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, h := range reg.Hives {
		got = append(got, h.ID)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("/api/registry listed %v, want %v", got, want)
	}
}
