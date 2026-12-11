package dashboard

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Copilot per-model reasoning effort (hivecommons/hive#23087).

const copilotEffortHelperOutput = `{"models":[
	{"id":"claude-sonnet-5.5","policyState":"enabled","efforts":["low","medium","high"],"defaultEffort":"medium"},
	{"id":"gpt-5.6-sol","policyState":"enabled","efforts":["low","medium","high","xhigh","bogus","low"],"defaultEffort":"none"},
	{"id":"mai-code-1-flash-picker","policyState":"enabled"},
	{"id":"auto","name":"Auto","efforts":["low"]}
]}`

// TestParseCopilotSDKModels_PreservesPerModelEfforts: the SDK's
// supportedReasoningEfforts/defaultReasoningEfforts survive parsing, keyed by
// canonical id; levels the CLI cannot parse are dropped, a default outside
// the model's levels is not reported, and a model with no levels (or auto)
// has no entry.
func TestParseCopilotSDKModels_PreservesPerModelEfforts(t *testing.T) {
	got, err := parseCopilotSDKModels([]byte(copilotEffortHelperOutput))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if want := []string{"claude-sonnet-5.5", "gpt-5.6-sol", "mai-code-1-flash-picker"}; !equalStrings(got.models, want) {
		t.Fatalf("models = %v, want %v", got.models, want)
	}
	wantEfforts := map[string][]string{
		"claude-sonnet-5.5": {"low", "medium", "high"},
		"gpt-5.6-sol":       {"low", "medium", "high", "xhigh"},
	}
	if !reflect.DeepEqual(got.efforts, wantEfforts) {
		t.Fatalf("efforts = %v, want %v", got.efforts, wantEfforts)
	}
	if want := map[string]string{"claude-sonnet-5.5": "medium"}; !reflect.DeepEqual(got.defaultEfforts, want) {
		t.Fatalf("default efforts = %v, want %v", got.defaultEfforts, want)
	}
}

// TestDiscoverCopilotModels_CarriesEffortsToBackendsAPI: a live SDK probe's
// per-model effort levels and defaults reach the cached result that
// /api/config/backends serves.
func TestDiscoverCopilotModels_CarriesEffortsToBackendsAPI(t *testing.T) {
	t.Setenv("COPILOT_GITHUB_TOKEN", "")
	now := time.Now()
	swapSDKHelper(t, func(ctx context.Context, token string) ([]byte, error) {
		return []byte(copilotEffortHelperOutput), nil
	})
	s := &Server{cliModels: newLastGoodTestCache(t, &now), logger: testLogger()}
	r := s.queryCLIModels("copilot")
	if r.fallback || r.degraded {
		t.Fatalf("SDK success must be live, got %+v", r)
	}
	if got := r.reasoningEfforts["claude-sonnet-5.5"]; !reflect.DeepEqual(got, []string{"low", "medium", "high"}) {
		t.Fatalf("claude-sonnet-5.5 efforts = %v", got)
	}
	if got := r.defaultReasoningEfforts["claude-sonnet-5.5"]; got != "medium" {
		t.Fatalf("claude-sonnet-5.5 default = %q, want medium", got)
	}
	levels, known := s.copilotReasoningEffortsForModel("claude-sonnet-5.5")
	if !known || !reflect.DeepEqual(levels, []string{"low", "medium", "high"}) {
		t.Fatalf("lookup = %v known=%v", levels, known)
	}
}

// TestCLIModelLastGood_PersistsCopilotEfforts: the effort capability survives
// a restart in the persisted last-good catalog, so a replayed list still
// offers (and validates) the picker.
func TestCLIModelLastGood_PersistsCopilotEfforts(t *testing.T) {
	now := time.Now()
	c := newLastGoodTestCache(t, &now)
	c.set("copilot", cliModelResult{
		models:                  []string{"claude-sonnet-5.5"},
		reasoningEfforts:        map[string][]string{"claude-sonnet-5.5": {"low", "high"}},
		defaultReasoningEfforts: map[string]string{"claude-sonnet-5.5": "low"},
	})
	raw, err := os.ReadFile(filepath.Join(cliModelLastGoodDir, "cli-models-last-good-copilot.json"))
	if err != nil {
		t.Fatalf("read persisted catalog: %v", err)
	}
	var f cliModelLastGoodFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !reflect.DeepEqual(f.ReasoningEfforts["claude-sonnet-5.5"], []string{"low", "high"}) || f.DefaultReasoningEfforts["claude-sonnet-5.5"] != "low" {
		t.Fatalf("persisted efforts = %v / %v", f.ReasoningEfforts, f.DefaultReasoningEfforts)
	}
	reloaded := newCLIModelCacheAt(func() time.Time { return now })
	last, ok := reloaded.lastGoodFor("copilot")
	if !ok || !reflect.DeepEqual(last.reasoningEfforts["claude-sonnet-5.5"], []string{"low", "high"}) || last.defaultReasoningEfforts["claude-sonnet-5.5"] != "low" {
		t.Fatalf("reloaded last-good = %+v ok=%v", last, ok)
	}
}

func copilotEffortServer(t *testing.T) *Server {
	t.Helper()
	now := time.Now()
	s := &Server{cliModels: newLastGoodTestCache(t, &now), logger: testLogger()}
	s.cliModels.set("copilot", cliModelResult{
		models: []string{"claude-sonnet-5.5", "gpt-5.6-sol", "mai-code-1-flash-picker"},
		reasoningEfforts: map[string][]string{
			"claude-sonnet-5.5": {"low", "medium", "high"},
			"gpt-5.6-sol":       {"low", "medium", "high", "xhigh"},
		},
	})
	return s
}

// TestValidateAgentReasoningEffort_CopilotUsesModelCapability: a copilot
// effort is accepted exactly when the selected concrete model advertises it;
// Fusion (Auto), no model, and a model without levels are refused with an
// explanation, and clearing (empty) is always allowed.
func TestValidateAgentReasoningEffort_CopilotUsesModelCapability(t *testing.T) {
	s := copilotEffortServer(t)
	cases := []struct {
		model, effort string
		wantErr       string
	}{
		{"claude-sonnet-5.5", "high", ""},
		{"claude-sonnet-5-5", "low", ""}, // separator drift tolerated
		{"claude-sonnet-5.5", "", ""},
		{"auto", "", ""},
		{"claude-sonnet-5.5", "xhigh", "accepted: low, medium, high"},
		{"claude-sonnet-5.5", "max", "accepted: low, medium, high"},
		{"gpt-5.6-sol", "xhigh", ""},
		{"mai-code-1-flash-picker", "high", "does not advertise"},
		{"auto", "high", "Fusion (Auto)"},
		{"", "high", "concrete Copilot model"},
	}
	for _, c := range cases {
		err := s.validateAgentReasoningEffort("copilot", c.model, c.effort)
		if c.wantErr == "" {
			if err != nil {
				t.Errorf("validate(copilot, %q, %q) = %v, want nil", c.model, c.effort, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("validate(copilot, %q, %q) = %v, want error containing %q", c.model, c.effort, err, c.wantErr)
		}
	}
}

// TestValidateAgentReasoningEffort_CopilotUnknownCatalog: with no CLI catalog
// (discovery not yet run, or only the static fallback) the effort cannot be
// verified and the refusal says why, instead of a generic "no control".
func TestValidateAgentReasoningEffort_CopilotUnknownCatalog(t *testing.T) {
	now := time.Now()
	s := &Server{cliModels: newLastGoodTestCache(t, &now), logger: testLogger()}
	s.cliModels.set("copilot", cliModelResult{models: []string{"claude-sonnet-5.5"}, fallback: true})
	err := s.validateAgentReasoningEffort("copilot", "claude-sonnet-5.5", "high")
	if err == nil || !strings.Contains(err.Error(), "has not been discovered") {
		t.Fatalf("err = %v, want the cannot-verify explanation", err)
	}
}

// TestClearCopilotEffortUnsupportedByModel: switching a copilot agent to a
// model that cannot take its configured effort clears the effort (and says
// so); a model that still offers it keeps it; another agent and another
// backend are untouched.
func TestClearCopilotEffortUnsupportedByModel(t *testing.T) {
	s := copilotEffortServer(t)
	s.deps = &Dependencies{Config: &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{
		"scanner":   {Backend: "copilot", Model: "gpt-5.6-sol", ReasoningEffort: "xhigh"},
		"architect": {Backend: "copilot", Model: "gpt-5.6-sol", ReasoningEffort: "xhigh"},
		"reviewer":  {Backend: "codex", ReasoningEffort: "xhigh"},
	}}}}

	// Still offered by the new model: kept, no warning.
	if w := s.clearCopilotEffortUnsupportedByModel("scanner", "copilot", "gpt-5.6-sol"); w != "" {
		t.Fatalf("supported effort produced warning %q", w)
	}
	if got := s.deps.Config.Agents["scanner"].ReasoningEffort; got != "xhigh" {
		t.Fatalf("supported effort changed to %q", got)
	}

	// Not offered by the new model: cleared, with a warning naming it.
	w := s.clearCopilotEffortUnsupportedByModel("scanner", "copilot", "claude-sonnet-5.5")
	if !strings.Contains(w, `"xhigh" cleared`) || !strings.Contains(w, "claude-sonnet-5.5") {
		t.Fatalf("warning = %q", w)
	}
	if got := s.deps.Config.Agents["scanner"].ReasoningEffort; got != "" {
		t.Fatalf("unsupported effort kept as %q", got)
	}
	// Isolation: only the switched agent changes.
	if got := s.deps.Config.Agents["architect"].ReasoningEffort; got != "xhigh" {
		t.Fatalf("other copilot agent's effort changed to %q", got)
	}

	// Switching to Fusion (Auto) always clears a per-model effort.
	if w := s.clearCopilotEffortUnsupportedByModel("architect", "copilot", "auto"); !strings.Contains(w, "Copilot Fusion (Auto)") {
		t.Fatalf("auto switch warning = %q", w)
	}
	if got := s.deps.Config.Agents["architect"].ReasoningEffort; got != "" {
		t.Fatalf("effort kept on auto: %q", got)
	}

	// Another backend is never touched.
	if w := s.clearCopilotEffortUnsupportedByModel("reviewer", "codex", "gpt-5.6-sol"); w != "" {
		t.Fatalf("codex agent produced warning %q", w)
	}
	if got := s.deps.Config.Agents["reviewer"].ReasoningEffort; got != "xhigh" {
		t.Fatalf("codex effort changed to %q", got)
	}
}

// TestClearCopilotEffortUnsupportedByModel_UnknownCatalogKeeps: without a
// CLI catalog the hive cannot tell whether the new model takes the effort, so
// it keeps the operator's setting rather than guessing.
func TestClearCopilotEffortUnsupportedByModel_UnknownCatalogKeeps(t *testing.T) {
	now := time.Now()
	s := &Server{cliModels: newLastGoodTestCache(t, &now), logger: testLogger()}
	s.deps = &Dependencies{Config: &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{
		"scanner": {Backend: "copilot", Model: "gpt-5.6-sol", ReasoningEffort: "high"},
	}}}}
	if w := s.clearCopilotEffortUnsupportedByModel("scanner", "copilot", "claude-sonnet-5.5"); w != "" {
		t.Fatalf("unknown catalog produced warning %q", w)
	}
	if got := s.deps.Config.Agents["scanner"].ReasoningEffort; got != "high" {
		t.Fatalf("effort changed to %q without a catalog", got)
	}
}
