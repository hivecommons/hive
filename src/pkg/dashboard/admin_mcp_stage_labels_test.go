package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// governor.stage_labels writes governor.labels.stage.abandon_after and
// abandon_close_repos through the Labels endpoint, owner only, like the
// dashboard control.
func TestAdminMCPStageLabelsOpWritesBothKeysOwnerOnly(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	srv := newFullServer(t)
	srv.authToken = "secret"
	h := srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux)))
	member := adminMCPAs(t, h, map[string]string{"X-Hive-User": "alice", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	preview := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"governor.stage_labels","args":{"abandon_after":"168h","abandon_close_repos":{"add":["testrepo"]}}}}}`
	confirm := func(id string) string {
		return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`
	}
	stage := func() config.StageLabelsConfig { return srv.deps.Config.Governor.Labels.Stage }

	if got := member(confirm(confirmationID(t, member(preview)))); !strings.Contains(got, "owner access required") {
		t.Fatalf("a read-write member's confirm = %s, want the endpoint's owner refusal", got)
	}
	if st := stage(); st.AbandonAfter != "" || len(st.AbandonCloseRepos) != 0 {
		t.Fatalf("a refused write changed the settings: %+v", st)
	}
	if got := owner(confirm(confirmationID(t, owner(preview)))); !strings.Contains(got, `"write_result"`) {
		t.Fatalf("the owner's confirm = %s", got)
	}
	st := stage()
	if st.AbandonAfter != "168h" || len(st.AbandonCloseRepos) != 1 || st.AbandonCloseRepos[0] != "testorg/testrepo" {
		t.Fatalf("after the owner's write: abandon_after=%q abandon_close_repos=%v", st.AbandonAfter, st.AbandonCloseRepos)
	}
}

func TestAdminMCPStageLabelsOpPersistsAndClearsDebounce(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	srv := newFullServer(t)
	srv.authToken = "secret"
	cfg := srv.deps.Config
	cfg.Governor.Labels.Stage.AbandonAfter = "48h"
	h := srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux)))
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	preview := func(value string) string {
		return owner(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"governor.stage_labels","args":{"debounce":"` + value + `"}}}}`)
	}
	confirm := func(id string) string {
		return owner(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`)
	}
	for _, tc := range []struct {
		value string
		raw   string
		delay time.Duration
	}{
		{" 5m ", "5m", 5 * time.Minute},
		{"0s", "", 0},
		{"1m", "1m", time.Minute},
		{"", "", 0},
	} {
		if got := confirm(confirmationID(t, preview(tc.value))); !strings.Contains(got, `"write_result"`) {
			t.Fatalf("confirm debounce %q = %s", tc.value, got)
		}
		if stage := cfg.Governor.Labels.Stage; stage.Debounce != tc.raw || stage.StageLabelDebounce() != tc.delay || stage.AbandonAfter != "48h" {
			t.Fatalf("live stage after debounce %q: debounce=%q effective=%v abandon_after=%q", tc.value, stage.Debounce, stage.StageLabelDebounce(), stage.AbandonAfter)
		}
		reloaded, err := config.Load(cfg.SourcePath)
		if err != nil {
			t.Fatalf("load persisted stage settings: %v", err)
		}
		if stage := reloaded.Governor.Labels.Stage; stage.Debounce != tc.raw || stage.StageLabelDebounce() != tc.delay || stage.AbandonAfter != "48h" {
			t.Fatalf("persisted stage after debounce %q: debounce=%q effective=%v abandon_after=%q", tc.value, stage.Debounce, stage.StageLabelDebounce(), stage.AbandonAfter)
		}
	}
}

// governor.stage_labels also writes the person-PR takeover timer under
// governor.labels.stage.adoption (hivecommons/hive#19395) through the same
// endpoint.
func TestAdminMCPStageLabelsOpWritesPersonTakeoverKeys(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	srv := newFullServer(t)
	srv.authToken = "secret"
	h := srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux)))
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	preview := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"governor.stage_labels","args":{"person_after":"24h","person_grace":"12h","person_repos":{"add":["testrepo"]},"person_human_repos":{"add":["testrepo"]}}}}}`
	confirm := func(id string) string {
		return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`
	}
	if got := owner(confirm(confirmationID(t, owner(preview)))); !strings.Contains(got, `"write_result"`) {
		t.Fatalf("the owner's confirm = %s", got)
	}
	a := srv.deps.Config.Governor.Labels.Stage.Adoption
	if a.PersonAfter != "24h" || a.PersonGrace != "12h" {
		t.Fatalf("person_after=%q person_grace=%q, want 24h / 12h", a.PersonAfter, a.PersonGrace)
	}
	if len(a.PersonRepos) != 1 || a.PersonRepos[0] != "testorg/testrepo" || len(a.PersonHumanRepos) != 1 || a.PersonHumanRepos[0] != "testorg/testrepo" {
		t.Fatalf("person_repos=%v person_human_repos=%v, want [testorg/testrepo] each", a.PersonRepos, a.PersonHumanRepos)
	}
}

// governor.stage_labels writes governor.labels.stage.abandon_after_trusted
// through the same endpoint.
func TestAdminMCPStageLabelsOpWritesTheTrustedTimer(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	srv := newFullServer(t)
	srv.authToken = "secret"
	h := srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux)))
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	preview := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"governor.stage_labels","args":{"abandon_after":"48h","abandon_after_trusted":"168h"}}}}`
	confirm := func(id string) string {
		return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`
	}
	if got := owner(confirm(confirmationID(t, owner(preview)))); !strings.Contains(got, `"write_result"`) {
		t.Fatalf("the owner's confirm = %s", got)
	}
	if st := srv.deps.Config.Governor.Labels.Stage; st.AbandonAfter != "48h" || st.AbandonAfterTrusted != "168h" {
		t.Fatalf("abandon_after=%q abandon_after_trusted=%q, want 48h / 168h", st.AbandonAfter, st.AbandonAfterTrusted)
	}
}
