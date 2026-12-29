package dashboard

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// ciRerunSettings reads the three values the Settings dialog prefills from.
func ciRerunSettings(t *testing.T, s *Server) map[string]any {
	t.Helper()
	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("governor GET: %d: %s", rec.Code, rec.Body.String())
	}
	am, _ := decodeJSON(t, rec)["auto_merge"].(map[string]any)
	return map[string]any{
		"enabled": am["ci_rerun_enabled"],
		"grace":   am["ci_rerun_required_check_report_grace"],
		"max":     am["ci_rerun_max_per_head"],
	}
}

// TestCIRerunSettingsRoundTrip checks the auto_merge.ci_rerun block: the GET
// resolves the defaults, a PUT is live and saved, and a PUT changes only the
// keys it sends.
func TestCIRerunSettingsRoundTrip(t *testing.T) {
	s, deps := apiServer(t)
	overlay := capTestLayers(t, deps.Config)
	defaults := map[string]any{"enabled": false, "grace": "1h0m0s", "max": float64(2)}
	if got := ciRerunSettings(t, s); !reflect.DeepEqual(got, defaults) {
		t.Fatalf("defaults: got %v, want %v", got, defaults)
	}

	on := true
	saved := config.CIRerunConfig{Enabled: &on, MaxPerHead: 4, RequiredCheckReportGrace: "90m"}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{
		"ci_rerun_enabled": true, "ci_rerun_max_per_head": 4, "ci_rerun_required_check_report_grace": " 90m ",
	}); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d: %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.AutoMerge.CIRerun; !reflect.DeepEqual(got, saved) {
		t.Fatalf("live config: got %+v, want %+v", got, saved)
	}
	if got := readOverlayConfig(t, overlay).AutoMerge.CIRerun; !reflect.DeepEqual(got, saved) {
		t.Fatalf("saved config: got %+v, want %+v", got, saved)
	}
	want := map[string]any{"enabled": true, "grace": "1h30m0s", "max": float64(4)}
	if got := ciRerunSettings(t, s); !reflect.DeepEqual(got, want) {
		t.Fatalf("GET after PUT: got %v, want %v", got, want)
	}

	if e := lastCapAudit(t, s); e.Action != configAutoMergeAction || !strings.Contains(e.Detail, "ci_rerun=enabled; max_per_head; required_check_report_grace") {
		t.Fatalf("audit after the PUT: %+v", e)
	}

	// Only the bound is sent: the switch and the grace stay.
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"ci_rerun_max_per_head": 1}); rec.Code != http.StatusOK {
		t.Fatalf("bound-only PUT: %d: %s", rec.Code, rec.Body.String())
	}
	saved.MaxPerHead = 1
	if got := deps.Config.AutoMerge.CIRerun; !reflect.DeepEqual(got, saved) {
		t.Fatalf("bound-only PUT: got %+v, want %+v", got, saved)
	}
	// Another merge setting leaves the block alone.
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"max_merges": 7}); rec.Code != http.StatusOK {
		t.Fatalf("unrelated PUT: %d: %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.AutoMerge.CIRerun; !reflect.DeepEqual(got, saved) {
		t.Fatalf("unrelated PUT: got %+v, want %+v", got, saved)
	}
	if e := lastCapAudit(t, s); strings.Contains(e.Detail, "ci_rerun") {
		t.Fatalf("audit after an unrelated PUT: %+v", e)
	}

	// "0" turns the missing-check rule off; 0 and "" go back to the defaults.
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"ci_rerun_required_check_report_grace": "0"}); rec.Code != http.StatusOK {
		t.Fatalf("grace-off PUT: %d: %s", rec.Code, rec.Body.String())
	}
	if got := ciRerunSettings(t, s)["grace"]; got != "0s" {
		t.Fatalf("grace after turning it off: got %v, want 0s", got)
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{
		"ci_rerun_enabled": false, "ci_rerun_max_per_head": 0, "ci_rerun_required_check_report_grace": "",
	}); rec.Code != http.StatusOK {
		t.Fatalf("reset PUT: %d: %s", rec.Code, rec.Body.String())
	}
	if got := ciRerunSettings(t, s); !reflect.DeepEqual(got, defaults) {
		t.Fatalf("after the reset: got %v, want %v", got, defaults)
	}
}

// hivecommons/hive#27632: while auto_merge.ci_rerun.enabled is not set, the
// re-run a worker asked for is on and the settings say so. A PUT of false
// reads "off" before and after, and is still a change: it is saved, audited,
// and turns that re-run off.
func TestCIRerunSettingsSwitchOffWhenUnset(t *testing.T) {
	s, deps := apiServer(t)
	capTestLayers(t, deps.Config)
	workerRequest := func() any {
		t.Helper()
		rec := doOwnerGet(s, "/api/config/governor")
		if rec.Code != http.StatusOK {
			t.Fatalf("governor GET: %d: %s", rec.Code, rec.Body.String())
		}
		am, _ := decodeJSON(t, rec)["auto_merge"].(map[string]any)
		return am["ci_rerun_worker_request_enabled"]
	}
	if got := workerRequest(); got != true {
		t.Fatalf("not set: ci_rerun_worker_request_enabled = %v, want true", got)
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"ci_rerun_enabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d: %s", rec.Code, rec.Body.String())
	}
	if e := deps.Config.AutoMerge.CIRerun.Enabled; e == nil || *e {
		t.Fatalf("live config after the PUT: enabled = %v, want an explicit false", e)
	}
	if got := workerRequest(); got != false {
		t.Fatalf("switched off: ci_rerun_worker_request_enabled = %v, want false", got)
	}
	if e := lastCapAudit(t, s); !strings.Contains(e.Detail, "ci_rerun=enabled") {
		t.Fatalf("audit after the PUT: %+v", e)
	}
}

// TestCIRerunSettingsValidation refuses a bad value with a 400 that names the
// setting, and applies nothing from the refused request.
func TestCIRerunSettingsValidation(t *testing.T) {
	s := covApiServer(t)
	before := s.deps.Config.AutoMerge
	for _, tc := range []struct {
		name, key, want string
		value           any
	}{
		{"negative bound", "ci_rerun_max_per_head", "max_per_head must not be negative", -1},
		{"grace is not a duration", "ci_rerun_required_check_report_grace", "required_check_report_grace must be a duration", "soon"},
		{"negative grace", "ci_rerun_required_check_report_grace", "required_check_report_grace must be a duration", "-1m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doPut(s, "/api/config/auto-merge", map[string]any{"max_merges": 9, "ci_rerun_enabled": true, tc.key: tc.value})
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("got %d, want 400", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("the answer %s does not say %q", rec.Body.String(), tc.want)
			}
			if !reflect.DeepEqual(before, s.deps.Config.AutoMerge) {
				t.Fatal("a refused PUT changed the config")
			}
		})
	}
}

// TestCIRerunSettingsOwnerOnlyAndRollback: an owner turns the re-runs on;
// after that a non-owner cannot turn them off, and a change that could not be
// saved is not left running.
func TestCIRerunSettingsOwnerOnlyAndRollback(t *testing.T) {
	s := covApiServer(t)
	rec := doPut(s, "/api/config/auto-merge", map[string]any{"ci_rerun_enabled": true})
	if rec.Code != http.StatusOK || !s.deps.Config.AutoMerge.CIRerun.IsEnabled() {
		t.Fatalf("owner update: got %d with the re-runs on: %v, want 200 with them on", rec.Code, s.deps.Config.AutoMerge.CIRerun.IsEnabled())
	}
	req := httptest.NewRequest(http.MethodPut, "/api/config/auto-merge", strings.NewReader(`{"ci_rerun_enabled":false}`))
	req.Header.Set("X-Hive-Role", config.RoleReadWrite)
	rec = httptest.NewRecorder()
	s.handleAutoMergePut(rec, req)
	if rec.Code != http.StatusForbidden || !s.deps.Config.AutoMerge.CIRerun.IsEnabled() {
		t.Fatalf("non-owner update: got %d with the re-runs on: %v, want 403 with them on", rec.Code, s.deps.Config.AutoMerge.CIRerun.IsEnabled())
	}
	// Fail the save guard before any file writes.
	s.deps.Config.SourcePath = "unwritten-ci-rerun.yaml"
	s.deps.Config.Project.Org = ""
	rec = doPut(s, "/api/config/auto-merge", map[string]any{"ci_rerun_max_per_head": 9})
	if rec.Code != http.StatusInternalServerError || s.deps.Config.AutoMerge.CIRerun.EffectiveMaxPerHead() != config.DefaultCIRerunMaxPerHead {
		t.Fatalf("unsaved change: got %d with a bound of %d, want 500 with the bound unchanged", rec.Code, s.deps.Config.AutoMerge.CIRerun.EffectiveMaxPerHead())
	}
}

// TestCIRerunSettingsRenderInFeatures checks that each key has a control on
// Settings → Features, next to its YAML key. The key is put together here
// because settings_parity_test.go counts a whole key in any Go file of this
// package as a control.
func TestCIRerunSettingsRenderInFeatures(t *testing.T) {
	html := indexHTML(t)
	features := extractJSFunction(t, html, "renderGovFeatures")
	for _, c := range []struct{ key, control string }{
		{"enabled", `data-arg1="auto-merge" data-arg2="ci_rerun_enabled"`},
		{"max_per_head", `data-arg1="ci_rerun_max_per_head" data-arg-types="s,s,N"`},
		{"required_check_report_grace", `data-arg1="ci_rerun_required_check_report_grace" data-arg-types="s,s,w"`},
	} {
		if !strings.Contains(features, "yamlHint('auto_merge.ci_rerun."+c.key+"')") {
			t.Errorf("ci_rerun %s has no YAML-key hint on the Features tab", c.key)
		}
		if !strings.Contains(features, c.control) {
			t.Errorf("ci_rerun %s has no control on the Features tab (%s)", c.key, c.control)
		}
	}
	if !strings.Contains(html, "label: 'Re-run red optional CI runs', key: 'auto_merge.ci_rerun."+"enabled'") {
		t.Error("the settings search has no entry for the CI re-runs")
	}
}

// The before_asking key of the auto_merge.ci_rerun block is on until it is
// switched off: the GET says so, a PUT of false is live, saved and audited,
// and it leaves the other keys of the block alone.
func TestCIRerunBeforeAskingSetting(t *testing.T) {
	s, deps := apiServer(t)
	overlay := capTestLayers(t, deps.Config)
	beforeAsking := func() any {
		t.Helper()
		rec := doOwnerGet(s, "/api/config/governor")
		if rec.Code != http.StatusOK {
			t.Fatalf("governor GET: %d: %s", rec.Code, rec.Body.String())
		}
		am, _ := decodeJSON(t, rec)["auto_merge"].(map[string]any)
		return am["ci_rerun_before_asking"]
	}
	if got := beforeAsking(); got != true {
		t.Fatalf("not set: ci_rerun_before_asking = %v, want true", got)
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"ci_rerun_before_asking": false}); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d: %s", rec.Code, rec.Body.String())
	}
	live := deps.Config.AutoMerge.CIRerun
	if live.ActsBeforeAsking() || live.Enabled != nil || live.MaxPerHead != 0 {
		t.Fatalf("live config after the PUT: %+v, want only before_asking switched off", live)
	}
	if saved := readOverlayConfig(t, overlay).AutoMerge.CIRerun; saved.ActsBeforeAsking() {
		t.Fatalf("saved config after the PUT: %+v, want before_asking switched off", saved)
	}
	if got := beforeAsking(); got != false {
		t.Fatalf("switched off: ci_rerun_before_asking = %v, want false", got)
	}
	if e := lastCapAudit(t, s); !strings.Contains(e.Detail, "ci_rerun=before_asking") {
		t.Fatalf("audit after the PUT: %+v", e)
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"ci_rerun_before_asking": true}); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d: %s", rec.Code, rec.Body.String())
	}
	if got := beforeAsking(); got != true {
		t.Fatalf("switched on again: ci_rerun_before_asking = %v, want true", got)
	}
}

// The request_workflow key of the auto_merge.ci_rerun block is on until it is
// switched off, and switching it off leaves the other keys alone.
func TestCIRerunRequestWorkflowSetting(t *testing.T) {
	s, deps := apiServer(t)
	overlay := capTestLayers(t, deps.Config)
	if !deps.Config.AutoMerge.CIRerun.RequestsWorkflow() {
		t.Fatal("not set: want on")
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"ci_rerun_request_workflow": false}); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d: %s", rec.Code, rec.Body.String())
	}
	live := deps.Config.AutoMerge.CIRerun
	if live.RequestsWorkflow() || !live.ActsBeforeAsking() || live.Enabled != nil {
		t.Fatalf("live config after the PUT: %+v, want only request_workflow switched off", live)
	}
	if saved := readOverlayConfig(t, overlay).AutoMerge.CIRerun; saved.RequestsWorkflow() {
		t.Fatalf("saved config after the PUT: %+v", saved)
	}
	am, _ := decodeJSON(t, doOwnerGet(s, "/api/config/governor"))["auto_merge"].(map[string]any)
	if am["ci_rerun_request_workflow"] != false {
		t.Fatalf("GET reports %v, want false", am["ci_rerun_request_workflow"])
	}
	if e := lastCapAudit(t, s); !strings.Contains(e.Detail, "ci_rerun=request_workflow") {
		t.Fatalf("audit after the PUT: %+v", e)
	}
}
