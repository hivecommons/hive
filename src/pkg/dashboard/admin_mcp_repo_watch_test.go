package dashboard

import (
	"strings"
	"testing"
)

func TestAdminMCPRepositoryAndUpstreamWatchRoundTrip(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	srv := newFullServer(t)
	srv.authToken = "secret"
	owner := adminMCPAs(t, srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux))), map[string]string{"Authorization": "Bearer secret"})
	write := func(op, args string) {
		t.Helper()
		preview := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"` + op + `","args":` + args + `}}}`
		id := confirmationID(t, owner(preview))
		confirm := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`
		if got := owner(confirm); !strings.Contains(got, `"write_result"`) {
			t.Fatalf("confirm %s: %s", op, got)
		}
	}
	write("project.repos", `{"add":["testorg/fork"]}`)
	write("upstream_watch", `{"enabled":true,"interval":"6h","repos":{"fork":{"upstream":"parent/fork","sources":["prs"],"pr_labels":["ready"],"max_issues_per_run":3,"label":"upstream","start_from":"2026-01-01"}}}`)
	got := srv.deps.Config.UpstreamWatch
	if !got.Enabled || got.Repos["fork"].Upstream != "parent/fork" || got.Repos["fork"].MaxIssuesPerRun != 3 {
		t.Fatalf("upstream watch = %+v", got)
	}
	write("project.repos", `{"remove":["testorg/fork"]}`)
	if _, ok := srv.deps.Config.UpstreamWatch.Repos["fork"]; ok {
		t.Fatal("removing fork did not prune upstream watch")
	}
}
