package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// project.filed_for_help_release_after (hivecommons/hive#23288) is edited from
// the Labels tab and validated by config.ValidateFiledForHelpReleaseAfter.
func TestHandleGovernorLabels_FiledForHelpReleaseAfterRoundTrip(t *testing.T) {
	srv := newFullServer(t)
	w := httptest.NewRecorder()
	srv.handleGovernorLabels(w, ownerPUT(t, "/api/config/governor/labels", `{"filed_for_help_release_after":" 24h "}`))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if got := srv.deps.Config.Project.FiledForHelpReleaseAfter; got != "24h" {
		t.Fatalf("filed_for_help_release_after = %q, want trimmed 24h", got)
	}
	if got := decodeGovernorConfigGet(t, srv)["filedForHelpReleaseAfter"]; got != "24h" {
		t.Fatalf("GET filedForHelpReleaseAfter = %v, want 24h", got)
	}

	w = httptest.NewRecorder()
	srv.handleGovernorLabels(w, ownerPUT(t, "/api/config/governor/labels", `{"filed_for_help_release_after":"soon"}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid value status = %d, want 400", w.Code)
	}
	if got := srv.deps.Config.Project.FiledForHelpReleaseAfter; got != "24h" {
		t.Fatalf("rejected save mutated the key to %q", got)
	}

	for _, v := range []string{"off", ""} {
		w = httptest.NewRecorder()
		srv.handleGovernorLabels(w, ownerPUT(t, "/api/config/governor/labels", `{"filed_for_help_release_after":"`+v+`"}`))
		if w.Code != http.StatusOK {
			t.Fatalf("%q status = %d: %s", v, w.Code, w.Body.String())
		}
		if got := srv.deps.Config.Project.FiledForHelpReleaseAfter; got != v {
			t.Fatalf("filed_for_help_release_after = %q, want %q", got, v)
		}
	}
}

// project.filed_for_help_release writes the key through the Labels endpoint,
// owner only, and refuses an invalid value at preview.
func TestAdminMCPFiledForHelpReleaseOp(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	srv := newFullServer(t)
	srv.authToken = "secret"
	h := srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux)))
	member := adminMCPAs(t, h, map[string]string{"X-Hive-User": "alice", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	preview := func(v string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"project.filed_for_help_release","args":{"release_after":"` + v + `"}}}}`
	}
	confirm := func(id string) string {
		return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`
	}

	if got := member(confirm(confirmationID(t, member(preview("24h"))))); !strings.Contains(got, "owner access required") {
		t.Fatalf("a read-write member's confirm = %s, want the endpoint's owner refusal", got)
	}
	if got := srv.deps.Config.Project.FiledForHelpReleaseAfter; got != "" {
		t.Fatalf("a refused write changed the key to %q", got)
	}
	if got := owner(preview("soon")); !strings.Contains(got, "release_after") || strings.Contains(got, "confirmation_id") {
		t.Fatalf("an invalid value was previewed: %s", got)
	}
	if got := owner(confirm(confirmationID(t, owner(preview("24h"))))); !strings.Contains(got, `"write_result"`) {
		t.Fatalf("the owner's confirm = %s", got)
	}
	if got := srv.deps.Config.Project.FiledForHelpReleaseAfter; got != "24h" {
		t.Fatalf("filed_for_help_release_after = %q, want 24h", got)
	}
}

// A Settings save reaches the GitHub client's claim gate at once, not at the
// next restart: the gate reads the value cached by SetFiledForHelpRelease.
func TestHandleGovernorLabels_FiledForHelpReleaseAfterReachesGitHubClient(t *testing.T) {
	srv := newFullServer(t)
	gh := ghpkg.NewClientForTest("http://127.0.0.1:0", "myorg", []string{"repo1"}, acmmEvalTestLogger())
	srv.deps.GHClient = gh

	w := httptest.NewRecorder()
	srv.handleGovernorLabels(w, ownerPUT(t, "/api/config/governor/labels", `{"filed_for_help_release_after":"24h"}`))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if off, after := gh.FiledForHelpRelease(); off || after != 24*time.Hour {
		t.Fatalf("client FiledForHelpRelease = (%v, %v), want (false, 24h)", off, after)
	}

	w = httptest.NewRecorder()
	srv.handleGovernorLabels(w, ownerPUT(t, "/api/config/governor/labels", `{"filed_for_help_release_after":"off"}`))
	if w.Code != http.StatusOK {
		t.Fatalf("off status = %d: %s", w.Code, w.Body.String())
	}
	if off, _ := gh.FiledForHelpRelease(); !off {
		t.Fatal("client FiledForHelpRelease off = false after saving \"off\"")
	}
}
