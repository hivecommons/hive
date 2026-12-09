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
