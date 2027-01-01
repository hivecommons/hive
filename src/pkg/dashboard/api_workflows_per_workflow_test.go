package dashboard

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// GET /api/workflows lists the settings each workflow runs with: its own
// workflow.per_workflow values, the hive's for the rest (hivecommons/hive#28680).
func TestWorkflowListPerWorkflowSettings(t *testing.T) {
	s := workflowTestServer(t, true)
	if _, err := s.deps.Config.SetWorkflowBinding("repo1", "cncf-techdocs", "1"); err != nil {
		t.Fatal(err)
	}
	off := false
	s.deps.Config.Workflow.StickyLabelRemoval = &off
	s.deps.Config.Workflow.PerWorkflow = map[string]config.WorkflowOverrides{
		"cncf-techdocs": {LabelGC: &off, HandoffRetry: &config.WorkflowHandoffRetryConfig{MaxAttempts: 5}},
		"unbound-yet":   {},
	}
	rec := wfReq(s, http.MethodGet, "/api/workflows", nil, false)
	var out struct {
		Enabled     bool                     `json:"enabled"`
		PerWorkflow []WorkflowSettingsStatus `json:"per_workflow"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if !out.Enabled || len(out.PerWorkflow) != 2 {
		t.Fatalf("%+v", out)
	}
	td := out.PerWorkflow[0]
	if td.Workflow != "cncf-techdocs" || td.LabelGC || td.StickyLabelRemoval || td.HandoffRetry.MaxAttempts != 5 ||
		td.HandoffRetry.CooldownS != int(config.DefaultWorkflowHandoffCooldown.Seconds()) || !slices.Equal(td.Overrides, []string{"label_gc", "handoff_retry"}) {
		t.Fatalf("cncf-techdocs %+v", td)
	}
	other := out.PerWorkflow[1]
	if other.Workflow != "unbound-yet" || !other.LabelGC || other.StickyLabelRemoval || other.HandoffRetry.MaxAttempts != config.DefaultWorkflowHandoffMaxAttempts || len(other.Overrides) != 0 {
		t.Fatalf("unbound-yet %+v", other)
	}
}
