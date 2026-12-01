package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/scheduler"
)

func putAutoMergeAs(s *Server, user string, body any) *httptest.ResponseRecorder {
	var b bytes.Buffer
	_ = json.NewEncoder(&b).Encode(body)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/config/auto-merge", &b)
	req.Header.Set("Content-Type", "application/json")
	markOwnerRequest(req)
	req.Header.Set("X-Hive-User", user)
	s.mux.ServeHTTP(rec, req)
	return rec
}

// A merge-settings save records which merge-policy fields it changed, for
// which repos, so the kick can tell an agent who changed a repo's
// human_merge_paths and when (Danathar/goodreads-mcp#488). A save that leaves
// a field as it was does not move that field's history.
func TestMergePolicyHistory_RecordsChangedFieldsPerRepo(t *testing.T) {
	s := repoPolicyServer(t)
	s.deps.Config.Dashboard.AuthorizedUserNames = map[string]string{"alice": "Alice Owner"}

	if rec := putAutoMergeAs(s, "alice", map[string]any{
		"human_merge_paths": map[string][]string{"api": {"CODEOWNERS"}},
		"required_checks":   []string{"build"},
	}); rec.Code != http.StatusOK {
		t.Fatalf("first PUT: %d %s", rec.Code, rec.Body.String())
	}
	detail := repoOverrideAuditDetails(s, "config_auto_merge")
	for _, want := range []string{"section=auto_merge", "human_merge_paths=acme/api", "required_checks=*"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("audit detail %q missing %q", detail, want)
		}
	}
	if strings.Contains(detail, "human_merge_pin_only=") {
		t.Fatalf("pin-only did not change, yet the audit names it: %q", detail)
	}

	h := s.MergePolicyHistory()
	paths, ok := h.LastChange(scheduler.MergePolicyHumanMergePaths, "ACME/API")
	if !ok || paths.By != "Alice Owner" || paths.At.IsZero() {
		t.Fatalf("human_merge_paths history = %+v, %v; want a dated change by Alice Owner", paths, ok)
	}
	if c, ok := h.LastChange(scheduler.MergePolicyRequiredChecks, scheduler.MergePolicyHiveWide); !ok || c.By != "Alice Owner" {
		t.Fatalf("required_checks history = %+v, %v", c, ok)
	}
	if _, ok := h.LastChange(scheduler.MergePolicyHumanMergePinOnly, "acme/api"); ok {
		t.Fatal("pin-only was never changed, yet history has a change for it")
	}
	if _, ok := h.LastChange(scheduler.MergePolicyHumanMergePaths, "acme/web"); ok {
		t.Fatal("acme/web was never changed, yet history has a change for it")
	}

	// Bob saves the same paths again: the save is recorded, the change is
	// still Alice's.
	if rec := putAutoMergeAs(s, "bob", map[string]any{
		"human_merge_paths": map[string][]string{"acme/api": {"CODEOWNERS"}},
	}); rec.Code != http.StatusOK {
		t.Fatalf("second PUT: %d %s", rec.Code, rec.Body.String())
	}
	h = s.MergePolicyHistory()
	if c, ok := h.LastChange(scheduler.MergePolicyHumanMergePaths, "acme/api"); !ok || c.By != "Alice Owner" {
		t.Fatalf("an unchanged re-save moved the history: %+v, %v", c, ok)
	}
	if h.LastSave == nil || h.LastSave.By != "bob" {
		t.Fatalf("last save = %+v, want bob's", h.LastSave)
	}

	// Bob removes the paths: that is a change, and it is his.
	if rec := putAutoMergeAs(s, "bob", map[string]any{
		"human_merge_paths": map[string][]string{},
	}); rec.Code != http.StatusOK {
		t.Fatalf("third PUT: %d %s", rec.Code, rec.Body.String())
	}
	if c, ok := s.MergePolicyHistory().LastChange(scheduler.MergePolicyHumanMergePaths, "acme/api"); !ok || c.By != "bob" {
		t.Fatalf("removing the paths was not recorded as bob's change: %+v, %v", c, ok)
	}
}

// The saver's raw login can be an OAuth email (X-Hive-User). It rides every
// kick and agents cite it in public Recommended: lines, so an email-like
// identity with no authorized display name is shown as unknown. A plain login
// still shows, and a display name still wins.
func TestMergePolicyHistory_NeverExposesEmailIdentity(t *testing.T) {
	s := repoPolicyServer(t)
	s.deps.Config.Dashboard.AuthorizedUserNames = map[string]string{"alice@example.com": "Alice Owner"}
	s.audit.Log("ops@example.com", configAutoMergeAction, "section=auto_merge, human_merge_paths=acme/api", "")
	s.audit.Log("carol", configAutoMergeAction, "section=auto_merge, human_merge_pin_only=acme/api", "")
	s.audit.Log("alice@example.com", configAutoMergeAction, "section=auto_merge, required_checks=*", "")

	h := s.MergePolicyHistory()
	if c, ok := h.LastChange(scheduler.MergePolicyHumanMergePaths, "acme/api"); !ok || c.By != "" {
		t.Fatalf("email-like saver = %+v, %v; want a dated change with no name", c, ok)
	}
	if c, ok := h.LastChange(scheduler.MergePolicyHumanMergePinOnly, "acme/api"); !ok || c.By != "carol" {
		t.Fatalf("plain login = %+v, %v; want carol", c, ok)
	}
	if c, ok := h.LastChange(scheduler.MergePolicyRequiredChecks, scheduler.MergePolicyHiveWide); !ok || c.By != "Alice Owner" {
		t.Fatalf("display name = %+v, %v; want Alice Owner", c, ok)
	}
	if h.LastSave == nil || strings.Contains(h.LastSave.By, "@") {
		t.Fatalf("last save exposes an email: %+v", h.LastSave)
	}
}
