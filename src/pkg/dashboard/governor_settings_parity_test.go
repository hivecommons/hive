package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const generalAdvancedPath = "/api/config/governor/general-advanced"

// The governor eval-loop pacing keys round-trip through
// PUT /api/config/governor/general-advanced; invalid values are rejected
// without changing anything, a cleared field restores the default, and
// thresholds_source is reported read-only.
func TestGovernorLoopSettingsParityBatch7RoundTrip(t *testing.T) {
	s := covApiServer(t)
	g := &s.deps.Config.Governor
	g.EvalIntervalS = 300
	g.EvalIntervalMaxS = 1800
	g.EvalIntervalWebhookS = 900
	g.ConserveIntervalMultiplier = 2
	g.OptionalSweepEveryNCycles = 1
	before := *g

	for _, bad := range []map[string]any{
		{"eval_interval_max_s": -1},
		{"eval_interval_max_s": 86401},
		{"eval_interval_webhook_s": -1},
		{"conserve_interval_multiplier": -1},
		{"optional_sweep_every_n_cycles": -1},
		{"provider_budget_probe_interval_s": -1},
		{"provider_budget_probe_interval_s": 86401},
		{"eval_interval_max_s": 200},
		{"eval_interval_s": 2000},
		{"eval_interval_s": 2000, "eval_interval_max_s": 0},
		{"explain_mode": "brief", "conserve_interval_multiplier": -3},
	} {
		if rec := doPut(s, generalAdvancedPath, bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("%v: expected 400, got %d — %s", bad, rec.Code, rec.Body.String())
		}
	}
	if g.EvalIntervalS != before.EvalIntervalS || g.EvalIntervalMaxS != before.EvalIntervalMaxS ||
		g.ConserveIntervalMultiplier != before.ConserveIntervalMultiplier || g.ExplainMode != before.ExplainMode {
		t.Fatal("a rejected PUT changed the config")
	}

	rec := doPut(s, generalAdvancedPath, map[string]any{
		"eval_interval_max_s":              3600,
		"eval_interval_webhook_s":          600,
		"webhook_wake_debounce_s":          5,
		"webhook_wake_min_gap_s":           45,
		"conserve_interval_multiplier":     3,
		"optional_sweep_every_n_cycles":    2,
		"provider_budget_probe_interval_s": 900,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("general-advanced PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if g.EvalIntervalMaxS != 3600 || g.EvalIntervalWebhookS != 600 || g.ConserveIntervalMultiplier != 3 ||
		g.WebhookWakeDebounceS != 5 || g.WebhookWakeMinGapS != 45 ||
		g.OptionalSweepEveryNCycles != 2 || g.ProviderBudget.ProbeIntervalS != 900 {
		t.Fatalf("loop settings not applied: %+v", *g)
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]float64{
		"eval_interval_max_s":              3600,
		"eval_interval_webhook_s":          600,
		"webhook_wake_debounce_s":          5,
		"webhook_wake_min_gap_s":           45,
		"conserve_interval_multiplier":     3,
		"optional_sweep_every_n_cycles":    2,
		"provider_budget_probe_interval_s": 900,
	} {
		if resp[key] != want {
			t.Errorf("response %s = %v, want %v", key, resp[key], want)
		}
	}

	// A partial PUT changes only what it carries.
	if rec := doPut(s, generalAdvancedPath, map[string]any{"explain_mode": "brief"}); rec.Code != http.StatusOK {
		t.Fatalf("partial PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if g.EvalIntervalMaxS != 3600 || g.ConserveIntervalMultiplier != 3 || g.ExplainMode != "brief" {
		t.Fatalf("partial PUT changed unrelated keys: %+v", *g)
	}

	// Clearing restores the defaults applyDefaults would set at Load.
	if rec := doPut(s, generalAdvancedPath, map[string]any{
		"eval_interval_max_s":              0,
		"eval_interval_webhook_s":          0,
		"webhook_wake_debounce_s":          0,
		"webhook_wake_min_gap_s":           0,
		"conserve_interval_multiplier":     0,
		"optional_sweep_every_n_cycles":    0,
		"provider_budget_probe_interval_s": 0,
	}); rec.Code != http.StatusOK {
		t.Fatalf("clearing loop settings: %d — %s", rec.Code, rec.Body.String())
	}
	if g.EvalIntervalMaxS != 1800 || g.EvalIntervalWebhookS != 900 || g.ConserveIntervalMultiplier != 2 ||
		g.WebhookWakeDebounceS != 10 || g.WebhookWakeMinGapS != 30 ||
		g.OptionalSweepEveryNCycles != 1 || g.ProviderBudget.ProbeIntervalS != 0 {
		t.Fatalf("cleared loop settings did not restore defaults: %+v", *g)
	}

	g.ThresholdsSource = "pack"
	rec = doOwnerGet(s, generalAdvancedPath)
	if rec.Code != http.StatusOK {
		t.Fatalf("general-advanced GET: %d", rec.Code)
	}
	resp = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["thresholds_source"] != "pack" {
		t.Fatalf("thresholds_source = %v, want pack", resp["thresholds_source"])
	}
	if _, ok := resp["loop_defaults"].(map[string]any); !ok {
		t.Fatalf("loop_defaults missing: %v", resp["loop_defaults"])
	}
	// thresholds_source is display-only: the PUT does not accept it.
	if rec := doPut(s, generalAdvancedPath, map[string]any{"thresholds_source": ""}); rec.Code != http.StatusOK {
		t.Fatalf("unknown-field PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if g.ThresholdsSource != "pack" {
		t.Fatal("general-advanced PUT wrote thresholds_source")
	}
}

// The merger queue label round-trips through PUT /api/config/governor/labels
// and is reported, with its default, by GET /api/config/governor.
func TestGovernorAutomergeLabelParityBatch7(t *testing.T) {
	s := covApiServer(t)
	for _, bad := range []map[string]any{
		{"automerge": "<b>lgtm</b>"},
		{"automerge": "lgtm,approved"},
	} {
		if rec := doPut(s, "/api/config/governor/labels", bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("%v: expected 400, got %d", bad, rec.Code)
		}
	}
	if s.deps.Config.Governor.Labels.AutoMerge != "" {
		t.Fatal("a rejected PUT changed the automerge label")
	}
	if rec := doPut(s, "/api/config/governor/labels", map[string]any{"automerge": " approved "}); rec.Code != http.StatusOK {
		t.Fatalf("labels PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Governor.Labels.AutoMerge; got != "approved" {
		t.Fatalf("automerge = %q, want approved", got)
	}

	rec := doGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("governor GET: %d", rec.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["automergeLabel"] != "approved" || got["automergeLabelDefault"] != "lgtm" {
		t.Fatalf("automergeLabel = %v, default = %v", got["automergeLabel"], got["automergeLabelDefault"])
	}

	if rec := doPut(s, "/api/config/governor/labels", map[string]any{"automerge": ""}); rec.Code != http.StatusOK {
		t.Fatalf("clear PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.Governor.Labels.AutoMerge != "" {
		t.Fatal("clearing the automerge label did not restore the default")
	}
}

// The claim mirroring keys and the rotation headroom source round-trip
// through the Features PUT.
func TestGovernorFeaturesParityBatch7RoundTrip(t *testing.T) {
	s := covApiServer(t)
	if rec := doPut(s, opsFeaturesPath, map[string]any{"rotationHeadroomSource": "nope"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad headroom source: expected 400, got %d", rec.Code)
	}
	if s.deps.Config.Governor.Rotation.HeadroomSource != "" {
		t.Fatal("a rejected PUT changed the headroom source")
	}

	if rec := doPut(s, opsFeaturesPath, map[string]any{
		"claimsComment":             false,
		"claimsLabel":               false,
		"claimsEscalateAfterClaims": 4,
		"claimsNeverClaimLabels":    " Epic, tracking ,",
		"rotationHeadroomSource":    " CCLeft ",
	}); rec.Code != http.StatusOK {
		t.Fatalf("features PUT: %d — %s", rec.Code, rec.Body.String())
	}
	c := s.deps.Config.Governor.Claims
	if c.CommentEnabled() || c.LabelEnabled() || c.EscalateAfterClaims != 4 || c.EscalationThreshold() != 4 {
		t.Fatalf("claims settings not applied: %+v", c)
	}
	if got := strings.Join(c.NeverClaimLabels, ","); got != "Epic,tracking" {
		t.Fatalf("never_claim_labels = %q, want Epic,tracking", got)
	}
	if got := s.deps.Config.Governor.Rotation.HeadroomSource; got != "ccleft" {
		t.Fatalf("headroom source = %q, want ccleft", got)
	}

	rec := doGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("governor GET: %d", rec.Code)
	}
	var got struct {
		Features map[string]any `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	f := got.Features
	if f["claimsNeverClaimLabels"] != "Epic, tracking" || f["claimsNeverClaimDefault"] != "epic" {
		t.Fatalf("never-claim features response: %v / %v", f["claimsNeverClaimLabels"], f["claimsNeverClaimDefault"])
	}
	if f["claimsComment"] != false || f["claimsLabel"] != false || f["claimsEscalateAfterClaims"] != float64(4) ||
		f["rotationHeadroomSource"] != "ccleft" {
		t.Fatalf("features response: claimsComment=%v claimsLabel=%v escalate=%v headroom=%v",
			f["claimsComment"], f["claimsLabel"], f["claimsEscalateAfterClaims"], f["rotationHeadroomSource"])
	}

	// Negative turns the stall gate off; builtin is stored as the default.
	if rec := doPut(s, opsFeaturesPath, map[string]any{"claimsEscalateAfterClaims": -5, "rotationHeadroomSource": "builtin", "claimsNeverClaimLabels": "none"}); rec.Code != http.StatusOK {
		t.Fatalf("reset PUT: %d — %s", rec.Code, rec.Body.String())
	}
	c = s.deps.Config.Governor.Claims
	if c.NeverClaimLabels == nil || len(c.NeverClaimLabels) != 0 || len(c.EffectiveNeverClaimLabels()) != 0 {
		t.Fatalf("\"none\" must store an explicit empty never_claim_labels, got %#v", c.NeverClaimLabels)
	}
	if rec := doPut(s, opsFeaturesPath, map[string]any{"claimsNeverClaimLabels": "  "}); rec.Code != http.StatusOK {
		t.Fatalf("blank PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if c = s.deps.Config.Governor.Claims; c.NeverClaimLabels != nil || c.EffectiveNeverClaimLabels()[0] != "epic" {
		t.Fatalf("blank must restore the default never_claim_labels, got %#v", c.NeverClaimLabels)
	}
	if c.EscalateAfterClaims != -1 || c.EscalationThreshold() != 0 || c.CommentEnabled() {
		t.Fatalf("reset PUT did not reset only what it carried: %+v", c)
	}
	if s.deps.Config.Governor.Rotation.HeadroomSource != "" {
		t.Fatal("builtin was not stored as the default")
	}
}

// Every governor key this batch exposes renders with its YAML-key hint next
// to a control bound to the right save path.
func TestParityBatch7SettingsRenderEveryKey(t *testing.T) {
	html := indexHTML(t)

	loop := extractJSFunction(t, html, "renderGovLoopPacing")
	for _, c := range []struct{ yaml, control string }{
		{"governor.eval_interval_max_s", `num('eval_interval_max_s'`},
		{"governor.eval_interval_webhook_s", `num('eval_interval_webhook_s'`},
		{"governor.webhook_wake_debounce_s", `num('webhook_wake_debounce_s'`},
		{"governor.webhook_wake_min_gap_s", `num('webhook_wake_min_gap_s'`},
		{"governor.conserve_interval_multiplier", `num('conserve_interval_multiplier'`},
		{"governor.optional_sweep_every_n_cycles", `num('optional_sweep_every_n_cycles'`},
		{"governor.provider_budget.probe_interval_s", `num('provider_budget_probe_interval_s'`},
	} {
		if !strings.Contains(loop, c.control) || !strings.Contains(loop, "'"+c.yaml+"'") {
			t.Errorf("%s has no loop-pacing control with its YAML hint (%s)", c.yaml, c.control)
		}
	}
	if !strings.Contains(loop, `data-arg0="general-advanced"`) {
		t.Error("loop-pacing fields do not stage into the general-advanced section")
	}
	if !strings.Contains(loop, "yamlHint('governor.thresholds_source')") || strings.Contains(loop, `data-arg1="thresholds_source"`) {
		t.Error("governor.thresholds_source must render read-only with its YAML hint")
	}

	general := extractJSFunction(t, html, "renderGovGeneral")
	for _, yaml := range []string{"governor.eval_interval_s", "governor.explain_mode"} {
		if !strings.Contains(general, "yamlHint('"+yaml+"')") {
			t.Errorf("%s has no YAML-key hint on the General tab", yaml)
		}
	}
	if !strings.Contains(general, "renderGovLoopPacing(") {
		t.Error("the General tab does not render the loop-pacing block")
	}

	labels := extractJSFunction(t, html, "renderGovLabels")
	if !strings.Contains(labels, "yamlHint('governor.labels.automerge')") || !strings.Contains(labels, `data-arg0="labels" data-arg1="automerge"`) {
		t.Error("governor.labels.automerge has no Labels-tab control with its YAML hint")
	}

	features := extractJSFunction(t, html, "renderGovFeatures")
	for _, c := range []struct{ yaml, control string }{
		{"governor.claims.comment", `data-section="features" data-key="claimsComment"`},
		{"governor.claims.label", `data-section="features" data-key="claimsLabel"`},
		{"governor.claims.escalate_after_claims", `data-arg1="claimsEscalateAfterClaims" data-arg-types="s,s,N"`},
		{"governor.claims.never_claim_labels", `data-arg1="claimsNeverClaimLabels" data-arg-types="s,s,s"`},
		{"governor.rotation.headroom_source", `data-arg1="rotationHeadroomSource" data-arg-types="s,s,v"`},
	} {
		if !strings.Contains(features, "yamlHint('"+c.yaml+"')") {
			t.Errorf("%s has no YAML-key hint", c.yaml)
		}
		if !strings.Contains(features, c.control) {
			t.Errorf("%s has no Features control (%s)", c.yaml, c.control)
		}
	}

	// Existing controls that gained a YAML hint in this batch.
	for _, yaml := range []string{
		"governor.cadence_scope",
		"governor.threshold_scaling",
		"governor.health.model_lock",
		"governor.sensing.ttl_seconds",
		"governor.sensing.pullback_seconds",
		"governor.budget.usd",
	} {
		if !strings.Contains(html, "yamlHint('"+yaml+"')") {
			t.Errorf("%s has no YAML-key hint on its existing control", yaml)
		}
	}
}

// governor.ci's workflow-approval keys (hivecommons/hive#16603) round-trip
// through the Features PUT: the flag, the actor list as typed, "none" for an
// explicit empty list and blank for the default.
func TestGovernorFeaturesWorkflowApprovalRoundTrip(t *testing.T) {
	s := covApiServer(t)
	if rec := doPut(s, opsFeaturesPath, map[string]any{"ciAutoApproveWorkflowActors": "dependabot[bot], some one"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("an actor with a space: expected 400, got %d", rec.Code)
	}
	if s.deps.Config.Governor.CI.AutoApproveWorkflowActors != nil {
		t.Fatal("a rejected PUT changed the actor list")
	}
	if rec := doPut(s, opsFeaturesPath, map[string]any{
		"ciAutoApproveWorkflows":      false,
		"ciAutoApproveWorkflowActors": " renovate[bot], github-actions[bot] ,",
	}); rec.Code != http.StatusOK {
		t.Fatalf("features PUT: %d — %s", rec.Code, rec.Body.String())
	}
	ci := s.deps.Config.Governor.CI
	if ci.AutoApproveWorkflowsEnabled() {
		t.Fatal("auto_approve_workflows not turned off")
	}
	if got := strings.Join(ci.WorkflowApprovalActors(), ","); got != "renovate[bot],github-actions[bot]" {
		t.Fatalf("auto_approve_workflow_actors = %q", got)
	}

	rec := doGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("governor GET: %d", rec.Code)
	}
	var got struct {
		Features map[string]any `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	f := got.Features
	if f["ciAutoApproveWorkflows"] != false || f["ciAutoApproveWorkflowActors"] != "renovate[bot], github-actions[bot]" || f["ciAutoApproveActorsDefault"] != "dependabot[bot], renovate[bot]" {
		t.Fatalf("features response: %v / %v / %v", f["ciAutoApproveWorkflows"], f["ciAutoApproveWorkflowActors"], f["ciAutoApproveActorsDefault"])
	}

	if rec := doPut(s, opsFeaturesPath, map[string]any{"ciAutoApproveWorkflowActors": "none"}); rec.Code != http.StatusOK {
		t.Fatalf("none PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if a := s.deps.Config.Governor.CI.AutoApproveWorkflowActors; a == nil || len(*a) != 0 || len(s.deps.Config.Governor.CI.WorkflowApprovalActors()) != 0 {
		t.Fatalf("\"none\" must store an explicit empty list, got %#v", a)
	}
	if rec := doPut(s, opsFeaturesPath, map[string]any{"ciAutoApproveWorkflowActors": " "}); rec.Code != http.StatusOK {
		t.Fatalf("blank PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if ci = s.deps.Config.Governor.CI; ci.AutoApproveWorkflowActors != nil || ci.WorkflowApprovalActors()[0] != "dependabot[bot]" {
		t.Fatalf("blank must restore the default actors, got %#v", ci.AutoApproveWorkflowActors)
	}
	if ci.AutoApproveWorkflowsEnabled() {
		t.Fatal("a PUT that did not carry the flag changed it")
	}
}

// Both governor.ci keys render on Settings → Features with their YAML-key
// hint next to a control bound to the Features save path.
func TestWorkflowApprovalSettingsRender(t *testing.T) {
	features := extractJSFunction(t, indexHTML(t), "renderGovFeatures")
	for _, c := range []struct{ yaml, control string }{
		{"governor.ci.auto_approve_workflows", `data-section="features" data-key="ciAutoApproveWorkflows"`},
		{"governor.ci.auto_approve_workflow_actors", `data-arg1="ciAutoApproveWorkflowActors" data-arg-types="s,s,s"`},
	} {
		if !strings.Contains(features, "yamlHint('"+c.yaml+"')") {
			t.Errorf("%s has no YAML-key hint", c.yaml)
		}
		if !strings.Contains(features, c.control) {
			t.Errorf("%s has no Features control (%s)", c.yaml, c.control)
		}
	}
}

// shared_ci_rerun.enabled round-trips through the Features PUT and renders on
// Settings → Features → Quality with its YAML-key hint. A hive whose App has
// no Actions write (optional) turns it off to stop the rerun attempts.
func TestGovernorFeaturesSharedCIRerunRoundTrip(t *testing.T) {
	s := covApiServer(t)
	if !s.deps.Config.SharedCIRerun.IsEnabled() {
		t.Fatal("shared_ci_rerun must default on")
	}
	if rec := doPut(s, opsFeaturesPath, map[string]any{"sharedCiRerunEnabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("features PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.SharedCIRerun.IsEnabled() {
		t.Fatal("shared_ci_rerun.enabled not turned off")
	}
	rec := doGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("governor GET: %d", rec.Code)
	}
	var got struct {
		Features map[string]any `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Features["sharedCiRerunEnabled"] != false {
		t.Fatalf("features response sharedCiRerunEnabled = %v", got.Features["sharedCiRerunEnabled"])
	}
	if rec := doPut(s, opsFeaturesPath, map[string]any{"ciAutoApproveWorkflows": true}); rec.Code != http.StatusOK {
		t.Fatalf("unrelated PUT: %d", rec.Code)
	}
	if s.deps.Config.SharedCIRerun.IsEnabled() {
		t.Fatal("a PUT that did not carry the flag changed it")
	}

	features := extractJSFunction(t, indexHTML(t), "renderGovFeatures")
	if !strings.Contains(features, "yamlHint('shared_ci_rerun.enabled')") || !strings.Contains(features, `data-section="features" data-key="sharedCiRerunEnabled"`) {
		t.Error("shared_ci_rerun.enabled has no Features control with its YAML-key hint")
	}
}

// consolidator.stack_prs.enabled (the consolidator's inbound half,
// hivecommons/hive#22620) round-trips through the Features API and renders
// with its YAML-key hint, the same contract shared_ci_rerun has.
func TestGovernorFeaturesConsolidatorStackPRsRoundTrip(t *testing.T) {
	s := covApiServer(t)
	if !s.deps.Config.Consolidator.StackPRs.IsEnabled() {
		t.Fatal("consolidator.stack_prs must default on")
	}
	if rec := doPut(s, opsFeaturesPath, map[string]any{"consolidatorStackPRsEnabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("features PUT: %d - %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.Consolidator.StackPRs.IsEnabled() {
		t.Fatal("consolidator.stack_prs.enabled not turned off")
	}
	rec := doGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("governor GET: %d", rec.Code)
	}
	var got struct {
		Features map[string]any `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Features["consolidatorStackPRsEnabled"] != false {
		t.Fatalf("features response consolidatorStackPRsEnabled = %v", got.Features["consolidatorStackPRsEnabled"])
	}
	if rec := doPut(s, opsFeaturesPath, map[string]any{"ciAutoApproveWorkflows": true}); rec.Code != http.StatusOK {
		t.Fatalf("unrelated PUT: %d", rec.Code)
	}
	if s.deps.Config.Consolidator.StackPRs.IsEnabled() {
		t.Fatal("a PUT that did not carry the flag changed it")
	}

	features := extractJSFunction(t, indexHTML(t), "renderGovFeatures")
	if !strings.Contains(features, "yamlHint('consolidator.stack_prs.enabled')") || !strings.Contains(features, `data-section="features" data-key="consolidatorStackPRsEnabled"`) {
		t.Error("consolidator.stack_prs.enabled has no Features control with its YAML-key hint")
	}
}
