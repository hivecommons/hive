package dashboard

import (
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestAdminMCPContributorModelNotice(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	srv := newFullServer(t)
	srv.authToken = "secret"
	hub := &srv.deps.Config.Hub
	hub.ContributeAllowModels = []string{`/^claude-opus-\d+$/`, "gpt-*"}
	hub.ContributeRejectUnknownModels = true

	h := srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux)))
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	preview := func(args string) string {
		return owner(codeScanningMCPCall("write_preview", `{"operation":"contribute.admission","args":`+args+`}`))
	}
	confirm := func(previewed string) {
		t.Helper()
		id := confirmationID(t, previewed)
		if got := owner(codeScanningMCPCall("write_confirm", `{"confirmation_id":"`+id+`"}`)); !strings.Contains(got, `"write_result"`) {
			t.Fatalf("confirm = %s, want a write_result", got)
		}
	}
	relay := &ContributeWSHub{server: srv}
	checkAdmission := func() {
		t.Helper()
		for model, want := range map[string]bool{
			"claude-opus-5": true, "gpt-5": true, "qwen3-coder": false, "": false,
		} {
			if got, _ := relay.checkModelAllowed(model); got != want {
				t.Errorf("admitted %q = %t, want %t", model, got, want)
			}
		}
	}

	before := srv.contributeModelNotice()
	checkAdmission()
	const requestURL = "https://example.com/models"
	change := preview(`{"accepted_model_names":[" Claude  Opus 5 ","claude opus 5"," ","Qwen3 Coder"],"model_request_url":" ` + requestURL + ` "}`)
	for _, want := range []string{
		"Display names that match no allowlist entry: Qwen3 Coder.",
		"Allowlist entries without a display name: gpt-*.",
	} {
		if !strings.Contains(change, want) {
			t.Errorf("preview missing %q: %s", want, change)
		}
	}
	if notice := srv.contributeModelNotice(); !slices.Equal(notice.Models, before.Models) || notice.RequestURL != before.RequestURL {
		t.Fatalf("preview changed the contributor notice: %+v", notice)
	}
	confirm(change)
	if got := srv.contributeModelNotice(); !slices.Equal(got.Models, []string{"Claude Opus 5", "Qwen3 Coder"}) ||
		got.ModelsArePatterns || got.RequestURL != requestURL {
		t.Fatalf("notice after confirm = %+v", got)
	}
	checkAdmission()

	clear := preview(`{"accepted_model_names":[],"model_request_url":""}`)
	if !strings.Contains(clear, "Fill in Accepted models shown to contributors") {
		t.Errorf("clear preview missing the warning for an enforced regex: %s", clear)
	}
	confirm(clear)
	if got := srv.contributeModelNotice(); !slices.Equal(got.Models, before.Models) ||
		got.ModelGuidance != before.ModelGuidance || got.RequestURL != config.DefaultContributeModelRequestURL("testorg/testrepo") {
		t.Fatalf("notice after clearing display settings = %+v", got)
	}
	checkAdmission()
}
