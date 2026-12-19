package dashboard

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/prnotice"
)

const prEventsPreviewJSON = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"pr_events_set","args":{"enabled":true,"settle_window_seconds":60,"allowed_channels":["slack"]}}}}`

func prPrefsPreviewJSON() string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"pr_prefs_set","args":{"events":{"merged":{"enabled":true,"channels":[{"kind":"slack"}],"repos":["hive"]}}}}}}`
}

const prFollowPreviewJSON = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"pr_follow_set","args":{"repo":"hive","number":7,"watching":true}}}}`

func prConfirmJSON(id string) string {
	return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`
}

// adminMCPPRServer wires the admin MCP over the PR notification test hive and
// returns an owner and a read-write caller.
func adminMCPPRServer(t *testing.T) (owner, member func(string) string, deps *Dependencies, store *prnotice.Store) {
	t.Helper()
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	s, st := prNotificationTestServer(t)
	s.authToken = "secret"
	h := s.authenticate(s.roleEnforcement(s.securityHeaders(s.mux)))
	owner = adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	member = adminMCPAs(t, h, map[string]string{"X-Hive-User": "mallory", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})
	return owner, member, s.deps, st
}

// hivecommons/hive#25217: pr_events_set previews without changing anything and
// its confirm produces the same settings a direct dashboard PUT does.
func TestAdminMCPPREventsSetMatchesDashboardPut(t *testing.T) {
	owner, member, deps, _ := adminMCPPRServer(t)

	// A read-write caller cannot preview the owner-only switch: the section
	// read omits the events part, so the operation says what role it needs.
	if text := member(prEventsPreviewJSON); strings.Contains(text, "confirmation_id") || !strings.Contains(text, "owner only") {
		t.Fatalf("read-write caller preview = %s, want an owner-only refusal", text)
	}
	if deps.Config.Notifications.PREvents.Enabled {
		t.Fatal("a refused preview changed the settings")
	}

	text := owner(prEventsPreviewJSON)
	id := confirmationID(t, text)
	if deps.Config.Notifications.PREvents.Enabled {
		t.Fatal("write_preview changed the hive-wide switch")
	}
	if !strings.Contains(text, "Widening") || !strings.Contains(text, "/api/notifications/pr-events") {
		t.Fatalf("owner preview = %s, want the endpoint and a widening disclosure", text)
	}
	got := owner(prConfirmJSON(id))
	if !strings.Contains(got, `"write_result"`) {
		t.Fatalf("owner write_confirm = %s", got)
	}

	// The same change made in the dashboard: a fresh hive and the panel's PUT.
	direct, _ := prNotificationTestServer(t)
	rec := prnDo(t, direct, http.MethodPut, "/api/notifications/pr-events", "owner", config.RoleOwner, map[string]any{
		"enabled":             true,
		"settleWindowSeconds": 60,
		"allowedChannels":     []string{"slack"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard PUT = %d (%s)", rec.Code, rec.Body.String())
	}
	if !reflect.DeepEqual(deps.Config.Notifications.PREvents, direct.deps.Config.Notifications.PREvents) {
		t.Fatalf("MCP confirm = %+v, dashboard PUT = %+v", deps.Config.Notifications.PREvents, direct.deps.Config.Notifications.PREvents)
	}
}

// hivecommons/hive#25217: pr_prefs_set writes only the caller's own record,
// and the confirmed store matches the dashboard PUT.
func TestAdminMCPPRPrefsSetMatchesDashboardPut(t *testing.T) {
	_, member, _, store := adminMCPPRServer(t)

	text := member(prPrefsPreviewJSON())
	id := confirmationID(t, text)
	if prefs, _ := store.Prefs("mallory"); len(prefs.Watches) != 0 || (prefs.Events[prnotice.EventMerged] != nil && prefs.Events[prnotice.EventMerged].Enabled) {
		t.Fatalf("write_preview changed the store: %+v", prefs)
	}
	if got := member(prConfirmJSON(id)); !strings.Contains(got, `"write_result"`) {
		t.Fatalf("write_confirm = %s", got)
	}
	mcpPrefs, _ := store.Prefs("mallory")
	merged, ok := mcpPrefs.Events[prnotice.EventMerged]
	if !ok || merged == nil || !merged.Enabled || len(merged.Channels) != 1 || merged.Channels[0].Kind != "slack" {
		t.Fatalf("stored merged event = %+v, want enabled on slack", merged)
	}
	if len(merged.Repos) != 1 || merged.Repos[0] != "acme/hive" {
		t.Fatalf("stored merged repos = %v", merged.Repos)
	}

	// The same body through the dashboard's own PUT into a fresh store.
	direct, directStore := prNotificationTestServer(t)
	body := map[string]any{"events": map[string]any{}}
	body["events"].(map[string]any)[prnotice.EventMerged] = map[string]any{
		"enabled":  true,
		"channels": []any{map[string]any{"kind": "slack"}},
		"repos":    []any{"acme/hive"},
	}
	if rec := prnDo(t, direct, http.MethodPut, "/api/notifications/pr-prefs", "mallory", config.RoleReadWrite, body); rec.Code != http.StatusOK {
		t.Fatalf("dashboard PUT = %d (%s)", rec.Code, rec.Body.String())
	}
	directPrefs, _ := directStore.Prefs("mallory")
	directMerged := directPrefs.Events[prnotice.EventMerged]
	if !reflect.DeepEqual(merged, directMerged) {
		t.Fatalf("MCP confirm stored %+v, dashboard PUT stored %+v", merged, directMerged)
	}
}

// hivecommons/hive#25217: pr_follow_set previews without watching and its
// confirm matches the Activity monitor's POST.
func TestAdminMCPPRFollowSetMatchesDashboardPost(t *testing.T) {
	_, member, _, store := adminMCPPRServer(t)

	text := member(prFollowPreviewJSON)
	id := confirmationID(t, text)
	if watches := store.Watches("mallory"); len(watches) != 0 {
		t.Fatalf("write_preview watched a PR: %v", watches)
	}
	if got := member(prConfirmJSON(id)); !strings.Contains(got, `"write_result"`) {
		t.Fatalf("write_confirm = %s", got)
	}
	if watches := store.Watches("mallory"); len(watches) != 1 || watches[0] != "acme/hive#7" {
		t.Fatalf("watches = %v, want acme/hive#7", watches)
	}

	direct, directStore := prNotificationTestServer(t)
	if rec := prnDo(t, direct, http.MethodPost, "/api/pr-follow", "mallory", config.RoleReadWrite, map[string]any{"repo": "acme/hive", "number": 7, "watching": true}); rec.Code != http.StatusOK {
		t.Fatalf("dashboard POST = %d (%s)", rec.Code, rec.Body.String())
	}
	if !reflect.DeepEqual(store.Watches("mallory"), directStore.Watches("mallory")) {
		t.Fatalf("MCP confirm watches %v, dashboard POST watches %v", store.Watches("mallory"), directStore.Watches("mallory"))
	}
}

// hivecommons/hive#25217: audit_log's action filter lists the PR notices sent
// and suppressed with their reasons, the example the operator guide gives.
func TestAuditLogListsPRNoticeRowsByPrefix(t *testing.T) {
	noAuditFiles(t)
	now := time.Now().UTC()
	s := &Server{audit: &AuditLog{}}
	s.audit.ring = append(s.audit.ring,
		AuditEntry{Timestamp: now.Add(-3 * time.Minute).Format(time.RFC3339), User: "alice", Action: prnotice.ActionSent, Repo: "acme/hive", Target: 7, Detail: "reason=sent channel=slack"},
		AuditEntry{Timestamp: now.Add(-2 * time.Minute).Format(time.RFC3339), User: "alice", Action: prnotice.ActionSuppressed, Repo: "acme/hive", Target: 7, Detail: "reason=scope channel=slack"},
		AuditEntry{Timestamp: now.Add(-time.Minute).Format(time.RFC3339), User: "hive", Action: "pr_merged", Repo: "acme/hive", Target: 7},
	)
	_, body := auditGet(t, s, "/api/audit?action=notify_pr_*&since=24h", config.RoleReadWrite)
	if body.Matched != 2 {
		t.Fatalf("notify_pr_* matched %d rows, want the sent and suppressed notices: %#v", body.Matched, body.Entries)
	}
	got := []string{}
	for _, e := range body.Entries {
		got = append(got, e.Action+":"+e.Detail)
	}
	if !strings.Contains(strings.Join(got, " "), prnotice.ActionSent+":reason=sent") || !strings.Contains(strings.Join(got, " "), prnotice.ActionSuppressed+":reason=scope") {
		t.Fatalf("rows = %v, want both notice rows with their reasons", got)
	}

	// The admin MCP's audit_log sends the same filter.
	path, err := adminmcp.AuditLogReadPath(map[string]any{"action": "notify_pr_*", "since": "24h"})
	if err != nil || path != "/api/audit?action=notify_pr_%2A&since=24h" {
		t.Fatalf("audit_log path = %q, %v", path, err)
	}
}

// A read-only role cannot write at all, and a refused request changes nothing.
func TestAdminMCPPRNotificationsRoleDenial(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	s, store := prNotificationTestServer(t)
	s.authToken = "secret"
	h := s.authenticate(s.roleEnforcement(s.securityHeaders(s.mux)))
	for name, body := range map[string]string{"events": prEventsPreviewJSON, "prefs": prPrefsPreviewJSON(), "follow": prFollowPreviewJSON} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, adminmcp.EndpointPath, strings.NewReader(body))
		req.Header.Set("X-Hive-User", "carol")
		req.Header.Set("X-Hive-Role", config.RoleRead)
		req.Header.Set(proxyAuthHeader, "secret")
		h.ServeHTTP(rec, req)
		// The admin MCP refuses a read-only caller's write request outright.
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "read-only") {
			t.Fatalf("%s preview for a read-only caller = %d %s, want the read-only refusal", name, rec.Code, rec.Body.String())
		}
	}
	if watches := store.Watches("carol"); len(watches) != 0 {
		t.Fatalf("a read-only caller watched a PR: %v", watches)
	}
}
