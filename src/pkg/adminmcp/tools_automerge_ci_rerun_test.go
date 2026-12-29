package adminmcp

import (
	"context"
	"strings"
	"testing"
)

// The auto_merge.ci_rerun block travels as the endpoint's three flat fields.
// Turning the re-runs on, or allowing more of them, is widening: a pull
// request a red optional run held can then merge with no person involved.
func TestAutoMergeUpdateCIRerun(t *testing.T) {
	settings := autoMergeFixture()
	settings["ci_rerun_enabled"] = false
	settings["ci_rerun_max_per_head"] = 2
	settings["ci_rerun_required_check_report_grace"] = "1h0m0s"
	p := &autoMergeProvider{settings: settings}
	h := autoMergeHandler(p)

	preview, id := autoMergePreview(t, h, map[string]any{
		"ci_rerun_enabled": true, "ci_rerun_max_per_head": float64(3), "ci_rerun_required_check_report_grace": "90m",
	})
	want := `{"ci_rerun_enabled":true,"ci_rerun_max_per_head":3,"ci_rerun_required_check_report_grace":"1h30m0s"}`
	if got := compactJSON(preview.Request.Body); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	for _, part := range []string{"Widening:", "ci_rerun_enabled turned on", "ci_rerun_max_per_head 2 → 3"} {
		if !strings.Contains(preview.WideningDisclosure, part) {
			t.Fatalf("disclosure does not say %q: %s", part, preview.WideningDisclosure)
		}
	}
	if strings.Contains(preview.WideningDisclosure, "report_grace") {
		t.Fatalf("the grace is not widening: %s", preview.WideningDisclosure)
	}
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if len(p.requests) != 1 || compactJSON(p.requests[0].Body) != want {
		t.Fatalf("executed %+v, want body %s", p.requests, want)
	}

	// Turning it off again, with fewer re-runs and no missing-check rule.
	p.settings["ci_rerun_enabled"] = true
	preview, _ = autoMergePreview(t, h, map[string]any{
		"ci_rerun_enabled": false, "ci_rerun_max_per_head": float64(1), "ci_rerun_required_check_report_grace": "0",
	})
	want = `{"ci_rerun_enabled":false,"ci_rerun_max_per_head":1,"ci_rerun_required_check_report_grace":"0s"}`
	if got := compactJSON(preview.Request.Body); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	if !strings.HasPrefix(preview.WideningDisclosure, "No widening:") {
		t.Fatalf("turning the re-runs off is not widening: %s", preview.WideningDisclosure)
	}

	// A hive that does not report the setting yet is refused, not guessed at.
	old := autoMergeHandler(&autoMergeProvider{settings: autoMergeFixture()})
	_, err := old.PreviewWrite(context.Background(), map[string]any{"operation": WriteOpAutoMergeUpdate, "args": map[string]any{"ci_rerun_enabled": true}})
	if err == nil || !strings.Contains(err.Error(), "do not report ci_rerun_enabled") {
		t.Fatalf("preview on an older hive: err = %v, want it to say the setting is not reported", err)
	}
}

// hivecommons/hive#27632: a hive that never set auto_merge.ci_rerun.enabled
// reports it as false and still re-runs CI when a worker asks. Asking for
// false there is the only way to stop that, so it is sent and not dropped as
// "already as requested". Once the hive says the worker's re-run is off too,
// the same request changes nothing.
func TestAutoMergeUpdateCIRerunSwitchOffWhenUnset(t *testing.T) {
	settings := autoMergeFixture()
	settings["ci_rerun_enabled"] = false
	settings["ci_rerun_worker_request_enabled"] = true
	settings["ci_rerun_max_per_head"] = 2
	settings["ci_rerun_required_check_report_grace"] = "1h0m0s"
	p := &autoMergeProvider{settings: settings}
	h := autoMergeHandler(p)
	preview, _ := autoMergePreview(t, h, map[string]any{"ci_rerun_enabled": false})
	if got, want := compactJSON(preview.Request.Body), `{"ci_rerun_enabled":false}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}

	p.settings["ci_rerun_worker_request_enabled"] = false
	_, err := h.PreviewWrite(context.Background(), map[string]any{"operation": WriteOpAutoMergeUpdate, "args": map[string]any{"ci_rerun_enabled": false}})
	if err == nil || !strings.Contains(err.Error(), "nothing would change") {
		t.Fatalf("already switched off: err = %v, want nothing to change", err)
	}
}

// auto_merge.ci_rerun.before_asking travels as ci_rerun_before_asking. Turning
// it on is widening: the hive then takes steps on a pull request without the
// owner being asked first. Turning it off is not.
func TestAutoMergeUpdateCIRerunBeforeAsking(t *testing.T) {
	settings := autoMergeFixture()
	settings["ci_rerun_before_asking"] = true
	p := &autoMergeProvider{settings: settings}
	h := autoMergeHandler(p)
	preview, _ := autoMergePreview(t, h, map[string]any{"ci_rerun_before_asking": false})
	if got, want := compactJSON(preview.Request.Body), `{"ci_rerun_before_asking":false}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	if !strings.HasPrefix(preview.WideningDisclosure, "No widening:") {
		t.Fatalf("asking the owner again is not widening: %s", preview.WideningDisclosure)
	}

	p.settings["ci_rerun_before_asking"] = false
	preview, _ = autoMergePreview(t, h, map[string]any{"ci_rerun_before_asking": true})
	if !strings.Contains(preview.WideningDisclosure, "ci_rerun_before_asking turned on") {
		t.Fatalf("disclosure does not say the setting is turned on: %s", preview.WideningDisclosure)
	}
}

// auto_merge.ci_rerun.request_workflow travels as ci_rerun_request_workflow.
func TestAutoMergeUpdateCIRerunRequestWorkflow(t *testing.T) {
	settings := autoMergeFixture()
	settings["ci_rerun_request_workflow"] = false
	h := autoMergeHandler(&autoMergeProvider{settings: settings})
	preview, _ := autoMergePreview(t, h, map[string]any{"ci_rerun_request_workflow": true})
	if got, want := compactJSON(preview.Request.Body), `{"ci_rerun_request_workflow":true}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	if !strings.Contains(preview.WideningDisclosure, "ci_rerun_request_workflow turned on") {
		t.Fatalf("disclosure does not say the setting is turned on: %s", preview.WideningDisclosure)
	}
}
