package dashboard

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/planengine"
	// Linked so the optional engine names validate here exactly as they do
	// in the cmd/hive binary, which links every engine package.
	_ "github.com/hivecommons/hive/pkg/openspec"
	_ "github.com/hivecommons/hive/pkg/speckit"
)

// The runs.* keys round-trip through the Features PUT/GET; invalid values are
// rejected without changing anything, an absent key leaves its value
// untouched, and the vibe-kanban mcp_command is never written.
func TestGovernorFeaturesRunsSettingsRoundTrip(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.Runs.External.VibeKanban.MCPCommand = "npx vibe-kanban --mcp"
	before := s.deps.Config.Runs

	for _, bad := range []map[string]any{
		{"runsWaitTimeoutSeconds": -1},
		{"runsWaitSeverity": "urgent"},
		{"runsTriageMinBodyChars": -1},
		{"runsTriageClarityGateThreshold": -1},
		{"runsTriageClarityGateThreshold": 101},
		{"runsTriagePriorArtKinds": "feature, bug"},
		{"runsTriagePriorArtMaxFindings": -1},
		{"runsTriagePriorArtMaxParksPerCycle": -1},
		{"runsTriagePriorArtBotCloseTtl": "-1h"},
		{"runsTriagePriorArtBotCloseTtl": "soon"},
		{"extFlueEndpoint": "ftp://flue.example"},
		{"extFlueEndpoint": "http://user:secret@127.0.0.1:8585"},
		{"extFlueWorkflowVersion": "has space"},
		{"extOmpWorkflowVersion": strings.Repeat("v", maxRunsSettingLen+1)},
		{"extVibeKanbanMode": "publish"},
		{"extVibeKanbanStateDir": "relative/state"},
		{"runsTriageEnabled": true, "runsWaitSeverity": "nope"},
	} {
		if rec := doPut(s, opsFeaturesPath, bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("%v: expected 400, got %d", bad, rec.Code)
		}
	}
	if s.deps.Config.Runs.Triage.Enabled != before.Triage.Enabled || s.deps.Config.Runs.WaitSeverity != before.WaitSeverity {
		t.Fatal("a rejected PUT changed the config")
	}

	if rec := doPut(s, opsFeaturesPath, map[string]any{
		"runsCheckpointSpec":      false,
		"runsCheckpointPlan":      true,
		"runsCheckpointImplement": false,
		"runsWaitTimeoutSeconds":  7200,
		"runsWaitSeverity":        " Info ",

		"runsTriageEnabled":        true,
		"runsTriageMinBodyChars":   120,
		"runsTriageClarifyComment": false,

		"runsTriageClarityGateEnabled":   true,
		"runsTriageClarityGateThreshold": 70,

		"runsTriagePriorArtKinds":            " RFC, epic,rfc",
		"runsTriagePriorArtMaxFindings":      3,
		"runsTriagePriorArtMaxParksPerCycle": 2,
		"runsTriagePriorArtBotCloseTtl":      "48h",

		"extFlueEndpoint":        "http://127.0.0.1:8585/",
		"extFlueWorkflowVersion": "flue-fixture/1.0.0",
		"extOmpWorkflowVersion":  "omp/2",

		"extVibeKanbanEnabled":         true,
		"extVibeKanbanMode":            config.FlueBindingModeReportOnly,
		"extVibeKanbanProjectId":       "proj-123",
		"extVibeKanbanStateDir":        "/data/vk",
		"extVibeKanbanWorkflowVersion": "vk/1",
		"extVibeKanbanMcpCommand":      "rm -rf /",
	}); rec.Code != http.StatusOK {
		t.Fatalf("runs PUT: %d — %s", rec.Code, rec.Body.String())
	}
	r := s.deps.Config.Runs
	if r.CheckpointBlocks("spec") || !r.CheckpointBlocks("plan") || r.Checkpoints.Implement == nil || *r.Checkpoints.Implement {
		t.Fatalf("checkpoints not applied: %+v", r.Checkpoints)
	}
	if r.WaitTimeoutSeconds != 7200 || r.WaitSeverity != "info" {
		t.Fatalf("wait settings not applied: %d %q", r.WaitTimeoutSeconds, r.WaitSeverity)
	}
	if !r.Triage.Enabled || r.Triage.MinBodyChars != 120 || r.Triage.ShouldClarifyComment() {
		t.Fatalf("triage not applied: %+v", r.Triage)
	}
	if !r.Triage.ClarityGate.Enabled || r.Triage.ClarityGate.Threshold != 70 {
		t.Fatalf("clarity gate not applied: %+v", r.Triage.ClarityGate)
	}
	if pa := r.Triage.PriorArt; !slices.Equal(pa.Kinds, []string{"rfc", "epic"}) || pa.MaxFindings != 3 || pa.MaxParksPerCycle != 2 || pa.BotCloseTTL != 48*time.Hour {
		t.Fatalf("prior-art gate not applied: %+v", pa)
	}
	if r.External.Flue.Endpoint != "http://127.0.0.1:8585" || r.External.Flue.WorkflowVersion != "flue-fixture/1.0.0" || r.External.OMP.WorkflowVersion != "omp/2" {
		t.Fatalf("flue/omp not applied: %+v", r.External)
	}
	vk := r.External.VibeKanban
	if vk != (config.VibeKanbanBindingConfig{Enabled: true, Mode: config.FlueBindingModeReportOnly, MCPCommand: "npx vibe-kanban --mcp", ProjectID: "proj-123", StateDir: "/data/vk", WorkflowVersion: "vk/1"}) {
		t.Fatalf("vibe-kanban not applied (or mcp_command written): %+v", vk)
	}

	// A partial PUT changes only what it carries; empty values reset to the
	// default.
	if rec := doPut(s, opsFeaturesPath, map[string]any{
		"runsWaitSeverity":      "",
		"extFlueEndpoint":       "",
		"extVibeKanbanStateDir": "",
	}); rec.Code != http.StatusOK {
		t.Fatalf("partial PUT: %d — %s", rec.Code, rec.Body.String())
	}
	r = s.deps.Config.Runs
	if r.WaitSeverity != "" || r.WaitTimeoutSeconds != 7200 ||
		r.External.Flue.Endpoint != "" || r.External.Flue.WorkflowVersion != "flue-fixture/1.0.0" ||
		r.External.VibeKanban.StateDir != "" || r.External.VibeKanban.ProjectID != "proj-123" {
		t.Fatalf("partial PUT changed unrelated keys or did not reset: %+v", r)
	}

	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET governor config: %d", rec.Code)
	}
	var payload struct {
		Features struct {
			CheckpointSpec      bool                   `json:"runsCheckpointSpec"`
			CheckpointImplement bool                   `json:"runsCheckpointImplement"`
			WaitTimeoutSeconds  int                    `json:"runsWaitTimeoutSeconds"`
			TriageMinBodyChars  int                    `json:"runsTriageMinBodyChars"`
			TriageClarify       bool                   `json:"runsTriageClarifyComment"`
			ClarityGateEnabled  bool                   `json:"runsTriageClarityGateEnabled"`
			ClarityThreshold    int                    `json:"runsTriageClarityGateThreshold"`
			FlueWorkflowVersion string                 `json:"extFlueWorkflowVersion"`
			VKEnabled           bool                   `json:"extVibeKanbanEnabled"`
			VKMode              string                 `json:"extVibeKanbanMode"`
			VKModeSetting       string                 `json:"extVibeKanbanModeSetting"`
			VKMcpCommand        string                 `json:"extVibeKanbanMcpCommand"`
			VKLinked            *bool                  `json:"extVibeKanbanLinked"`
			Defaults            map[string]interface{} `json:"runsDefaults"`
		} `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding governor payload: %v", err)
	}
	f := payload.Features
	if f.CheckpointSpec || f.CheckpointImplement || f.WaitTimeoutSeconds != 7200 || f.TriageMinBodyChars != 120 || f.TriageClarify {
		t.Fatalf("runs payload = %+v", f)
	}
	if !f.ClarityGateEnabled || f.ClarityThreshold != 70 || f.Defaults["runsTriageClarityGateThreshold"] != float64(config.DefaultClarityGateThreshold) {
		t.Fatalf("clarity gate payload = %+v", f)
	}
	if f.FlueWorkflowVersion != "flue-fixture/1.0.0" {
		t.Fatalf("flue payload = %+v", f)
	}
	for _, retired := range []string{"spektacularRecheckEnabled", "spektacularRecheckDefaultInterval", "spektacularDiscoveryEnabled"} {
		if strings.Contains(rec.Body.String(), `"`+retired+`"`) {
			t.Fatalf("retired recheck key %q still in the governor payload", retired)
		}
	}
	if !f.VKEnabled || f.VKMode != config.FlueBindingModeReportOnly || f.VKModeSetting != config.FlueBindingModeReportOnly ||
		f.VKMcpCommand != "npx vibe-kanban --mcp" || f.VKLinked == nil {
		t.Fatalf("vibe-kanban payload = %+v", f)
	}
	if f.Defaults["runsWaitSeverity"] != config.DefaultRunsWaitSeverity {
		t.Fatalf("runsDefaults = %v", f.Defaults)
	}
}

// Every newly exposed runs.* key is rendered on the Features tab with its
// YAML-key hint and a control bound to the Features dirty map.
func TestRunsSettingsRenderEveryKey(t *testing.T) {
	body := extractJSFunction(t, indexHTML(t), "renderGovFeatures")
	for _, c := range []struct{ yaml, control string }{
		{"runs.checkpoints.spec", `data-section="features" data-key="runsCheckpointSpec"`},
		{"runs.checkpoints.plan", `data-section="features" data-key="runsCheckpointPlan"`},
		{"runs.checkpoints.implement", `data-section="features" data-key="runsCheckpointImplement"`},
		{"runs.wait_timeout_seconds", `data-arg0="features" data-arg1="runsWaitTimeoutSeconds" data-arg-types="s,s,N"`},
		{"runs.wait_severity", `data-arg0="features" data-arg1="runsWaitSeverity" data-arg-types="s,s,v"`},
		{"runs.triage.enabled", `data-section="features" data-key="runsTriageEnabled"`},
		{"runs.triage.clarify_comment", `data-section="features" data-key="runsTriageClarifyComment"`},
		{"runs.triage.min_body_chars", `data-arg0="features" data-arg1="runsTriageMinBodyChars" data-arg-types="s,s,N"`},
		{"runs.triage.clarity_gate.enabled", `data-section="features" data-key="runsTriageClarityGateEnabled"`},
		{"runs.triage.clarity_gate.threshold", `data-arg0="features" data-arg1="runsTriageClarityGateThreshold" data-arg-types="s,s,N"`},
		{"runs.triage.prior_art.kinds[]", `data-arg0="features" data-arg1="runsTriagePriorArtKinds" data-arg-types="s,s,w"`},
		{"runs.triage.prior_art.max_findings", `data-arg0="features" data-arg1="runsTriagePriorArtMaxFindings" data-arg-types="s,s,N"`},
		{"runs.triage.prior_art.max_parks_per_cycle", `data-arg0="features" data-arg1="runsTriagePriorArtMaxParksPerCycle" data-arg-types="s,s,N"`},
		{"runs.triage.prior_art.bot_close_ttl", `data-arg0="features" data-arg1="runsTriagePriorArtBotCloseTtl" data-arg-types="s,s,w"`},
		{"runs.spektacular.binary", `data-arg0="features" data-arg1="spektacularBinary" data-arg-types="s,s,w"`},
		{"runs.engine", `data-arg0="features" data-arg1="runsEngine" data-arg-types="s,s,v"`},
		{"runs.openspec.enabled", `data-section="features" data-key="openspecEnabled"`},
		{"runs.openspec.binary", `data-arg0="features" data-arg1="openspecBinary" data-arg-types="s,s,w"`},
		{"runs.openspec.poll_interval_s", `data-arg0="features" data-arg1="openspecPollIntervalS" data-arg-types="s,s,N"`},
		{"runs.speckit.enabled", `data-section="features" data-key="speckitEnabled"`},
		{"runs.speckit.binary", `data-arg0="features" data-arg1="speckitBinary" data-arg-types="s,s,w"`},
		{"runs.speckit.poll_interval_s", `data-arg0="features" data-arg1="speckitPollIntervalS" data-arg-types="s,s,N"`},
		{"runs.external.flue.mode", `data-arg0="features" data-arg1="extFlueMode" data-arg-types="s,s,v"`},
		{"runs.external.flue.endpoint", `data-arg0="features" data-arg1="extFlueEndpoint" data-arg-types="s,s,w"`},
		{"runs.external.flue.workflow_version", `data-arg0="features" data-arg1="extFlueWorkflowVersion" data-arg-types="s,s,w"`},
		{"runs.external.omp.mode", `data-arg0="features" data-arg1="extOmpMode" data-arg-types="s,s,v"`},
		{"runs.external.omp.workflow_version", `data-arg0="features" data-arg1="extOmpWorkflowVersion" data-arg-types="s,s,w"`},
		{"runs.external.vibe_kanban.enabled", `data-section="features" data-key="extVibeKanbanEnabled"`},
		{"runs.external.vibe_kanban.mode", `data-arg0="features" data-arg1="extVibeKanbanMode" data-arg-types="s,s,v"`},
		{"runs.external.vibe_kanban.project_id", `data-arg0="features" data-arg1="extVibeKanbanProjectId" data-arg-types="s,s,w"`},
		{"runs.external.vibe_kanban.state_dir", `data-arg0="features" data-arg1="extVibeKanbanStateDir" data-arg-types="s,s,w"`},
		{"runs.external.vibe_kanban.workflow_version", `data-arg0="features" data-arg1="extVibeKanbanWorkflowVersion" data-arg-types="s,s,w"`},
		{"runs.external.vibe_kanban.mcp_command", `value="${esc(f.extVibeKanbanMcpCommand || '')}" placeholder="not set" readonly`},
	} {
		if !strings.Contains(body, "yamlHint('"+c.yaml+"')") {
			t.Errorf("%s has no YAML-key hint", c.yaml)
		}
		if !strings.Contains(body, c.control) {
			t.Errorf("%s has no Features control (%s)", c.yaml, c.control)
		}
	}
	if strings.Contains(body, "Endpoint and workflow version are yaml-only") {
		t.Error("runs help text still claims exposed keys are yaml-only")
	}
}

// The runs engine selector round-trips through the Features PUT/GET: an
// unknown engine is rejected without changing anything, an absent key leaves
// the selection untouched, and the registered names are reported so the
// dialog can render the choices.
func TestGovernorFeaturesRunsEngineRoundTrip(t *testing.T) {
	s := covApiServer(t)
	for _, name := range []string{config.RunsEngineOpenSpec, config.RunsEngineSpecKit} {
		if _, ok := planengine.Lookup(name); !ok {
			t.Fatalf("the %s engine package must be linked for this test", name)
		}
	}
	before := s.deps.Config.Runs.Engine

	if rec := doPut(s, opsFeaturesPath, map[string]any{"runsEngine": "nonesuch"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown engine: expected 400, got %d", rec.Code)
	}
	if s.deps.Config.Runs.Engine != before {
		t.Fatal("a rejected engine PUT changed the config")
	}
	if rec := doPut(s, opsFeaturesPath, map[string]any{"runsEngine": " OpenSpec "}); rec.Code != http.StatusOK {
		t.Fatalf("engine PUT: %d - %s", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Runs.Engine; got != "openspec" {
		t.Fatalf("engine = %q, want openspec", got)
	}
	if rec := doPut(s, opsFeaturesPath, map[string]any{"runsEngine": ""}); rec.Code != http.StatusOK {
		t.Fatalf("engine reset PUT: %d", rec.Code)
	}
	if got := s.deps.Config.Runs.EngineOrDefault(); got != config.DefaultRunsEngine {
		t.Fatalf("engine after reset = %q, want the default", got)
	}

	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET governor config: %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`"runsEngine"`, `"runsEngines"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("governor payload missing %s", want)
		}
	}
}

// The optional planning engines' own blocks round-trip through the Features
// PUT/GET (#22712). Each block is independent of runsEngine and of the other
// engine, a selector-only PUT leaves both blocks untouched, and a poll
// interval below the minimum is rejected without changing anything.
func TestGovernorFeaturesOptionalPlanningEnginesRoundTrip(t *testing.T) {
	s := covApiServer(t)
	before := s.deps.Config.Runs
	for _, bad := range []map[string]any{
		{"openspecPollIntervalS": 0},
		{"openspecPollIntervalS": -5},
		{"speckitPollIntervalS": 0},
		{"openspecBinary": "openspec\n--flag"},
		{"speckitBinary": "specify\r\n--flag"},
	} {
		if rec := doPut(s, opsFeaturesPath, bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("%v: expected 400, got %d", bad, rec.Code)
		}
	}
	if s.deps.Config.Runs.OpenSpec != before.OpenSpec || s.deps.Config.Runs.SpecKit != before.SpecKit {
		t.Fatal("a rejected PUT changed an engine block")
	}

	if rec := doPut(s, opsFeaturesPath, map[string]any{
		"runsEngine":            "openspec",
		"openspecEnabled":       true,
		"openspecBinary":        " /opt/openspec/bin/openspec ",
		"openspecPollIntervalS": 45,
		"speckitEnabled":        true,
		"speckitBinary":         "specify",
		"speckitPollIntervalS":  15,
	}); rec.Code != http.StatusOK {
		t.Fatalf("optional engines PUT: %d - %s", rec.Code, rec.Body.String())
	}
	r := s.deps.Config.Runs
	if !r.OpenSpec.Enabled || r.OpenSpec.Binary != "/opt/openspec/bin/openspec" || r.OpenSpec.PollIntervalS != 45 {
		t.Fatalf("openspec block not applied: %+v", r.OpenSpec)
	}
	if !r.SpecKit.Enabled || r.SpecKit.Binary != "specify" || r.SpecKit.PollIntervalS != 15 {
		t.Fatalf("speckit block not applied: %+v", r.SpecKit)
	}
	if !s.deps.Config.Governor.WorkSource.RunStages {
		t.Fatal("enabling an optional engine must turn on the run-stage work source")
	}
	if r.EngineOrDefault() != config.RunsEngineOpenSpec || !r.PlanningEngineEnabled() {
		t.Fatalf("engine selection = %q enabled=%v", r.EngineOrDefault(), r.PlanningEngineEnabled())
	}

	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET governor config: %d", rec.Code)
	}
	var payload struct {
		Features struct {
			RunsEngine            string                 `json:"runsEngine"`
			RunsEngines           []string               `json:"runsEngines"`
			OpenSpecEnabled       bool                   `json:"openspecEnabled"`
			OpenSpecBinary        string                 `json:"openspecBinary"`
			OpenSpecPollIntervalS int                    `json:"openspecPollIntervalS"`
			SpecKitEnabled        bool                   `json:"speckitEnabled"`
			SpecKitBinary         string                 `json:"speckitBinary"`
			SpecKitPollIntervalS  int                    `json:"speckitPollIntervalS"`
			Defaults              map[string]interface{} `json:"runsDefaults"`
		} `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding governor payload: %v", err)
	}
	f := payload.Features
	if f.RunsEngine != config.RunsEngineOpenSpec || !slices.Contains(f.RunsEngines, config.RunsEngineOpenSpec) || !slices.Contains(f.RunsEngines, config.RunsEngineSpecKit) {
		t.Fatalf("engine payload = %+v", f)
	}
	if !f.OpenSpecEnabled || f.OpenSpecBinary != "/opt/openspec/bin/openspec" || f.OpenSpecPollIntervalS != 45 {
		t.Fatalf("openspec payload = %+v", f)
	}
	if !f.SpecKitEnabled || f.SpecKitBinary != "specify" || f.SpecKitPollIntervalS != 15 {
		t.Fatalf("speckit payload = %+v", f)
	}
	if f.Defaults["openspecBinary"] != config.DefaultOpenSpecBinary || f.Defaults["openspecPollIntervalS"] != float64(config.DefaultOpenSpecPollS) ||
		f.Defaults["speckitBinary"] != config.DefaultSpecKitBinary || f.Defaults["speckitPollIntervalS"] != float64(config.DefaultSpecKitPollS) {
		t.Fatalf("runsDefaults = %v", f.Defaults)
	}

	// Moving the selector alone leaves both engine blocks as they were.
	if rec := doPut(s, opsFeaturesPath, map[string]any{"runsEngine": "speckit"}); rec.Code != http.StatusOK {
		t.Fatalf("selector-only PUT: %d - %s", rec.Code, rec.Body.String())
	}
	r = s.deps.Config.Runs
	if !r.OpenSpec.Enabled || r.OpenSpec.PollIntervalS != 45 || !r.SpecKit.Enabled || r.SpecKit.PollIntervalS != 15 {
		t.Fatalf("selector-only PUT changed an engine block: %+v", r)
	}
	if r.EngineOrDefault() != config.RunsEngineSpecKit || !r.PlanningEngineEnabled() {
		t.Fatalf("engine after selector-only PUT = %q enabled=%v", r.EngineOrDefault(), r.PlanningEngineEnabled())
	}

	// Each block can be turned back off, and turning it off does not disturb
	// the other block or the selector.
	if rec := doPut(s, opsFeaturesPath, map[string]any{"openspecEnabled": false, "speckitEnabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("disable PUT: %d - %s", rec.Code, rec.Body.String())
	}
	r = s.deps.Config.Runs
	if r.OpenSpec.Enabled || r.SpecKit.Enabled {
		t.Fatalf("engine blocks not disabled: %+v %+v", r.OpenSpec, r.SpecKit)
	}
	if r.OpenSpec.Binary != "/opt/openspec/bin/openspec" || r.OpenSpec.PollIntervalS != 45 ||
		r.SpecKit.Binary != "specify" || r.SpecKit.PollIntervalS != 15 {
		t.Fatalf("disabling an engine changed its own settings: %+v %+v", r.OpenSpec, r.SpecKit)
	}
	if r.EngineOrDefault() != config.RunsEngineSpecKit || r.PlanningEngineEnabled() {
		t.Fatalf("engine after disable = %q enabled=%v", r.EngineOrDefault(), r.PlanningEngineEnabled())
	}
}

// The Planning engine select is bound to runsEngine, offers the engine names
// the API reported, and marks the configured one selected.
func TestPlanningEngineSelectorRendersRegisteredEngines(t *testing.T) {
	html := indexHTML(t)
	body := extractJSFunction(t, html, "renderGovFeatures")
	for _, want := range []string{
		`id="runs-engine"`,
		"yamlHint('runs.engine')",
		"runsEngineOptions",
		"'Spektacular (default)'",
		"'OpenSpec'",
		"'Spec Kit'",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("Planning engine select is missing %q", want)
		}
	}
	runNodeScript(t, `
const assert = require('node:assert/strict');
function esc(s) { return String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'); }
const f = { runsEngine: 'openspec', runsEngines: ['spektacular', 'openspec', 'speckit'], runsDefaults: { runsEngine: 'spektacular' } };
`+jsLineStartingWith(t, html, "const runsEngineLabels")+"\n"+
		jsLineStartingWith(t, html, "const runsEngines")+"\n"+
		jsLineStartingWith(t, html, "const runsEngineSelected")+"\n"+
		jsLineStartingWith(t, html, "const runsEngineOptions")+`
assert.equal(runsEngineOptions.match(/<option/g).length, 3);
assert(runsEngineOptions.includes('value="spektacular">Spektacular (default)</option>'));
assert(runsEngineOptions.includes('value="openspec" selected>OpenSpec</option>'));
assert(runsEngineOptions.includes('value="speckit">Spec Kit</option>'));
`)
}
