package dashboard

import (
	"path/filepath"
	"strings"
	"testing"
)

// An owner can set and clear the router aliases through the admin MCP, as on
// Settings > Dashboard, without touching the other ranking settings.
func TestAdminMCPRouterAliasesPreviewAndConfirm(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", filepath.Join(t.TempDir(), "pending.json"))
	s := newFullServer(t)
	s.authToken = "secret"
	dir := t.TempDir()
	s.SetContributorsDir(dir)
	if s.contributeHub != nil {
		s.contributeHub.taskRunLogFile = filepath.Join(dir, taskRunLogFileName)
	}
	saved := &s.deps.Config.Dashboard.EffectiveModels
	saved.MinMergedPRs = 7
	h := s.authenticate(s.roleEnforcement(s.securityHeaders(s.mux)))
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	preview := func(args string) string {
		return owner(codeScanningMCPCall("write_preview", `{"operation":"dashboard.effective_models","args":`+args+`}`))
	}
	confirm := func(preview string) string {
		return owner(codeScanningMCPCall("write_confirm", `{"confirmation_id":"`+confirmationID(t, preview)+`"}`))
	}

	set := preview(`{"router_aliases":{"team/glm":"glm-5.3"}}`)
	if !strings.Contains(set, "confirmation_id") {
		t.Fatalf("router alias preview was refused: %s", set)
	}
	for _, want := range []string{
		"router_aliases: none → team/glm = glm-5.3 (saved)",
		"This preview does not project the verdict changes they cause",
	} {
		if !strings.Contains(set, want) {
			t.Errorf("preview missing %q: %s", want, set)
		}
	}
	if strings.Contains(set, "no verdict changes") {
		t.Errorf("preview claims no verdict changes for a new alias: %s", set)
	}
	if len(saved.RouterAliases) != 0 {
		t.Fatal("preview saved the alias")
	}
	if got := confirm(set); !strings.Contains(got, `"write_result"`) {
		t.Fatalf("confirm = %s", got)
	}
	if saved.RouterAliases["team/glm"] != "glm-5.3" || saved.MinMergedPRs != 7 {
		t.Fatalf("saved = %+v, want the alias and the old minimum of 7", *saved)
	}

	// A change made after the preview makes the confirmation stale.
	stale := preview(`{"router_aliases":{}}`)
	saved.RouterAliases = map[string]string{"team/glm": "glm-5.3", "team/other": "gpt-6.2-sol"}
	if got := confirm(stale); !strings.Contains(got, "stale") || len(saved.RouterAliases) != 2 {
		t.Fatalf("confirm after the aliases changed = %s; saved = %+v", got, *saved)
	}

	cleared := preview(`{"router_aliases":{}}`)
	if want := "router_aliases: team/glm = glm-5.3, team/other = gpt-6.2-sol → none (saved)"; !strings.Contains(cleared, want) {
		t.Errorf("clearing preview missing %q: %s", want, cleared)
	}
	confirm(cleared)
	if len(saved.RouterAliases) != 0 || saved.MinMergedPRs != 7 {
		t.Fatalf("saved after clearing = %+v", *saved)
	}

	for _, bad := range []string{
		`{"router_aliases":"team/glm=glm-5.3"}`,
		`{"router_aliases":{"team/glm":5}}`,
		`{"router_aliases":{"team/glm":"unknown"}}`,
	} {
		if got := preview(bad); strings.Contains(got, "confirmation_id") {
			t.Errorf("invalid aliases accepted: %s → %s", bad, got)
		}
	}
}
