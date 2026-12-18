package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestAdminMCPScannerSettingsOwnerAndReadBack(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	srv := newFullServer(t)
	srv.authToken = "secret"
	srv.deps.Config.Scanner.Autoscale.Cooldown = "10m"
	h := srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux)))
	member := adminMCPAs(t, h, map[string]string{"X-Hive-User": "alice", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	const preview = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"scanner.settings","args":{"autoscale":{"enabled":true,"max":2}}}}}`
	confirm := func(id string) string {
		return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`
	}
	if got := member(confirm(confirmationID(t, member(preview)))); !strings.Contains(got, "owner access required") {
		t.Fatalf("member confirm = %s", got)
	}
	if srv.deps.Config.Scanner.Autoscale.Enabled {
		t.Fatal("refused confirmation enabled scanner autoscale")
	}
	got := owner(confirm(confirmationID(t, owner(preview))))
	if !strings.Contains(got, `"write_result"`) ||
		!strings.Contains(got, `"after":{"autoscale.enabled":true,"autoscale.max":2}`) {
		t.Fatalf("owner confirm = %s", got)
	}
	if as := srv.deps.Config.Scanner.Autoscale; !as.Enabled || as.Max != 2 || as.Cooldown != "10m" {
		t.Fatalf("scanner autoscale = %+v", as)
	}
}

func TestAdminMCPScannerSettingsPassesEndpointRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, autoscale, want string
		sharedLane            bool
	}{
		{"min above max", `{"enabled":true,"min":3,"max":2}`, "scanner.autoscale: min 3 is greater than max 2", false},
		{"bad cooldown", `{"enabled":true,"cooldown":"bad"}`, "is not a positive duration", false},
		{"shared lane", `{"enabled":true}`, "already the reviewer autoscale lane", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
			t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
			srv := newFullServer(t)
			srv.authToken = "secret"
			if tc.sharedLane {
				srv.deps.Config.Review.ReviewerAgents = []string{"scanner"}
				srv.deps.Config.Review.Reviewers.Autoscale.Enabled = true
				srv.deps.Config.Review.Reviewers.Autoscale.Agent = "scanner"
			}
			h := srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux)))
			owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
			preview := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"scanner.settings","args":{"autoscale":` + tc.autoscale + `}}}}`
			id := confirmationID(t, owner(preview))
			got := owner(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`)
			if !strings.Contains(got, `"hive-refusal"`) ||
				!strings.Contains(got, `"status_code":400`) || !strings.Contains(got, tc.want) {
				t.Fatalf("confirm = %s", got)
			}
			if as := srv.deps.Config.Scanner.Autoscale; as.Enabled || as.Min != 0 || as.Max != 0 || as.Cooldown != "" {
				t.Fatalf("refusal changed scanner autoscale to %+v", as)
			}
		})
	}
}
