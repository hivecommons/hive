package dashboard

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// PUT /api/workflows/sticky-label-removal saves workflow.sticky_label_removal
// (hivecommons/hive#20979): owner-gated, default on, persisted, applied live.
func TestWorkflowStickyLabelRemovalPut(t *testing.T) {
	s := workflowTestServer(t, true)
	s.deps.Config.SourcePath = filepath.Join(t.TempDir(), "hive.yaml")
	const path = "/api/workflows/sticky-label-removal"
	if !s.deps.Config.Workflow.StickyLabelRemovalEnabled() {
		t.Fatal("default must be on")
	}
	if rec := wfReq(s, http.MethodPut, path, map[string]bool{"enabled": false}, false); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner: %d", rec.Code)
	}
	for _, bad := range []string{"{", "{}"} {
		if rec := wfReq(s, http.MethodPut, path, bad, true); rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: %d", bad, rec.Code)
		}
	}
	rec := wfReq(s, http.MethodPut, path, map[string]bool{"enabled": false}, true)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"changed":true`) || s.deps.Config.Workflow.StickyLabelRemovalEnabled() {
		t.Fatalf("turn off: %d %s", rec.Code, rec.Body)
	}
	saved, err := os.ReadFile(s.deps.Config.SourcePath)
	if err != nil || !strings.Contains(string(saved), "sticky_label_removal: false") {
		t.Fatalf("not persisted: %v\n%s", err, saved)
	}
	if rec = wfReq(s, http.MethodGet, "/api/workflows", nil, false); !strings.Contains(rec.Body.String(), `"sticky_label_removal":false`) {
		t.Fatalf("list: %s", rec.Body)
	}
	if rec = wfReq(s, http.MethodPut, path, map[string]bool{"enabled": false}, true); !strings.Contains(rec.Body.String(), `"changed":false`) {
		t.Fatalf("no-op: %s", rec.Body)
	}
	s.deps.Config.SourcePath = filepath.Join(t.TempDir(), "missing", "hive.yaml")
	if rec = wfReq(s, http.MethodPut, path, map[string]bool{"enabled": true}, true); rec.Code != http.StatusInternalServerError || s.deps.Config.Workflow.StickyLabelRemovalEnabled() {
		t.Fatalf("unsaveable: %d", rec.Code)
	}
}
