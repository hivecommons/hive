package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

type sessionsPublishReport struct {
	Publish          *bool  `json:"publish"`
	PublishEffective bool   `json:"publish_effective"`
	PublishSource    string `json:"publish_source"`
}

func readSessionsPublish(t *testing.T, s *Server) sessionsPublishReport {
	t.Helper()
	get := doOwnerGet(s, "/api/config/dashboard")
	if get.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", get.Code, get.Body.String())
	}
	var payload struct {
		Sessions sessionsPublishReport `json:"sessions"`
	}
	if err := json.Unmarshal(get.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	return payload.Sessions
}

// dashboard.sessions.publish (#23355) is off by default, an owner turns it on
// and off from Settings, and the effective value follows the saved one.
func TestDashboardSettingsAPISessionsPublishRoundTrip(t *testing.T) {
	s := govServer(t)
	t.Setenv(config.EnvSessionsPublish, "")

	if got := readSessionsPublish(t, s); got.Publish == nil || *got.Publish || got.PublishEffective || got.PublishSource != config.SessionsPublishSourceDefault {
		t.Fatalf("default = %+v, want saved off, effective off, source default", got)
	}

	put := doPut(s, "/api/config/dashboard", map[string]any{"sessions": map[string]any{"publish": true}})
	if put.Code != http.StatusOK {
		t.Fatalf("PUT on = %d: %s", put.Code, put.Body.String())
	}
	if !s.deps.Config.SessionsPublishEnabled() || !s.sessionPublishEnabled() {
		t.Fatal("saving publish on did not enable the publish routes")
	}
	if got := readSessionsPublish(t, s); !*got.Publish || !got.PublishEffective || got.PublishSource != config.SessionsPublishSourceConfig {
		t.Fatalf("after on = %+v", got)
	}
	var found bool
	for _, e := range s.audit.RecentWithPrefixSince(time.Now().Add(-time.Minute), "config_dashboard_settings") {
		found = found || strings.Contains(e.Detail, "sessions.publish")
	}
	if !found {
		t.Fatal("turning publish on left no audit entry naming sessions.publish")
	}

	// A PUT that omits publish leaves it alone.
	if put := doPut(s, "/api/config/dashboard", map[string]any{"sessions": map[string]any{"max_per_user": 3}}); put.Code != http.StatusOK {
		t.Fatalf("partial PUT = %d: %s", put.Code, put.Body.String())
	}
	if !s.deps.Config.SessionsPublishEnabled() {
		t.Fatal("a PUT that omits publish turned it off")
	}

	if put := doPut(s, "/api/config/dashboard", map[string]any{"sessions": map[string]any{"publish": false}}); put.Code != http.StatusOK {
		t.Fatalf("PUT off = %d: %s", put.Code, put.Body.String())
	}
	if s.deps.Config.SessionsPublishEnabled() {
		t.Fatal("saving publish off left the publish routes enabled")
	}
}

// Only an owner may change it.
func TestDashboardSettingsAPISessionsPublishOwnerOnly(t *testing.T) {
	s := govServer(t)
	t.Setenv(config.EnvSessionsPublish, "")
	for _, role := range []string{config.RoleReadWrite, config.RoleMerger, config.RoleRead} {
		rec := doPutAsRole(s, "/api/config/dashboard", role, map[string]any{"sessions": map[string]any{"publish": true}})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s PUT = %d, want 403", role, rec.Code)
		}
	}
	if s.deps.Config.Dashboard.Sessions.Publish != nil || s.deps.Config.SessionsPublishEnabled() {
		t.Fatal("a non-owner changed dashboard.sessions.publish")
	}
}

// HIVE_SESSIONS_PUBLISH decides over the saved value, and the response says
// so: the saved true never reads as effective while the variable says off.
func TestDashboardSettingsAPISessionsPublishEnvOverride(t *testing.T) {
	s := govServer(t)
	t.Setenv(config.EnvSessionsPublish, "false")
	if put := doPut(s, "/api/config/dashboard", map[string]any{"sessions": map[string]any{"publish": true}}); put.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", put.Code, put.Body.String())
	}
	got := readSessionsPublish(t, s)
	if !*got.Publish || got.PublishEffective || got.PublishSource != config.SessionsPublishSourceEnv {
		t.Fatalf("env off over saved on = %+v, want saved on, effective off, source env", got)
	}
	if s.sessionPublishEnabled() {
		t.Fatal("the publish routes followed the saved value instead of HIVE_SESSIONS_PUBLISH")
	}

	t.Setenv(config.EnvSessionsPublish, "true")
	if put := doPut(s, "/api/config/dashboard", map[string]any{"sessions": map[string]any{"publish": false}}); put.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", put.Code, put.Body.String())
	}
	if got := readSessionsPublish(t, s); *got.Publish || !got.PublishEffective || got.PublishSource != config.SessionsPublishSourceEnv {
		t.Fatalf("env on over saved off = %+v", got)
	}
}

// The admin MCP's sessions.publish writes through the same owner-only
// endpoint: a member is refused at the preview (it reads the owner-only
// GET /api/config/dashboard, so no confirmation is ever issued), an owner's
// confirmation turns it on, and settings_read reports the effective value
// and its source.
func TestAdminMCPSessionsPublishOwnerAndReadBack(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	t.Setenv(config.EnvSessionsPublish, "")
	srv := newFullServer(t)
	srv.authToken = "secret"
	h := srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux)))
	member := adminMCPAs(t, h, map[string]string{"X-Hive-User": "alice", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	const preview = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"sessions.publish","args":{"enabled":true}}}}`
	confirm := func(id string) string {
		return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`
	}
	if got := member(preview); !strings.Contains(got, "owner access required") || strings.Contains(got, "confirmation_id") {
		t.Fatalf("member preview = %s", got)
	}
	if srv.deps.Config.SessionsPublishEnabled() {
		t.Fatal("refused confirmation turned session publishing on")
	}
	got := owner(confirm(confirmationID(t, owner(preview))))
	if !strings.Contains(got, `"write_result"`) ||
		!strings.Contains(got, `"after":{"dashboard.sessions.publish":true,"effective":true,"source":"config"}`) {
		t.Fatalf("owner confirm = %s", got)
	}
	if !srv.deps.Config.SessionsPublishEnabled() {
		t.Fatal("owner confirmation did not turn session publishing on")
	}
	read := owner(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"settings_read","arguments":{"section":"dashboard"}}}`)
	for _, want := range []string{`publish_effective`, `publish_source`} {
		if !strings.Contains(read, want) {
			t.Fatalf("settings_read dashboard does not report %s: %s", want, read)
		}
	}
}
