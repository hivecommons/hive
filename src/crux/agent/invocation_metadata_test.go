package agent

import (
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// TestInvocationMetadata pins the contract the invocation-attribution trail
// depends on: the EFFECTIVE backend/model/effort (runtime overrides win over config),
// and ok=false for an agent the manager does not know.
func TestInvocationMetadata(t *testing.T) {
	tests := []struct {
		name        string
		agent       *AgentProcess
		wantBackend string
		wantModel   string
		wantEffort  string
	}{
		{
			name:        "config values with no overrides",
			agent:       &AgentProcess{Name: "a", Config: config.AgentConfig{Backend: "claude", Model: "claude-opus-4-6"}},
			wantBackend: "claude",
			wantModel:   "claude-opus-4-6",
			wantEffort:  "",
		},
		{
			name: "backend override wins over config",
			agent: &AgentProcess{Name: "a", Config: config.AgentConfig{Backend: "claude", Model: "claude-opus-4-6"},
				BackendOverride: "copilot"},
			wantBackend: "copilot",
			wantModel:   "claude-opus-4-6",
			wantEffort:  "",
		},
		{
			name: "model override wins over config",
			agent: &AgentProcess{Name: "a", Config: config.AgentConfig{Backend: "claude", Model: "claude-opus-4-6"},
				ModelOverride: "claude-haiku-4-5"},
			wantBackend: "claude",
			wantModel:   "claude-haiku-4-5",
			wantEffort:  "",
		},
		{
			name:        "claude with a configured effort reports it (#8377)",
			agent:       &AgentProcess{Name: "a", Config: config.AgentConfig{Backend: "claude", Model: "claude-opus-4-6", ReasoningEffort: "xhigh"}},
			wantBackend: "claude",
			wantModel:   "claude-opus-4-6",
			wantEffort:  "xhigh",
		},
		{
			name: "backend override off claude drops the claude effort",
			agent: &AgentProcess{Name: "a", Config: config.AgentConfig{Backend: "claude", Model: "claude-opus-4-6", ReasoningEffort: "xhigh"},
				BackendOverride: "copilot"},
			wantBackend: "copilot",
			wantModel:   "claude-opus-4-6",
			wantEffort:  "",
		},
		{
			name:        "copilot agent reports its own per-model effort (#23087)",
			agent:       &AgentProcess{Name: "a", Config: config.AgentConfig{Backend: "copilot", Model: "gpt-5.6-sol", ReasoningEffort: "xhigh"}},
			wantBackend: "copilot",
			wantModel:   "gpt-5.6-sol",
			wantEffort:  "xhigh",
		},
		{
			name:        "agy with model resolves default effort",
			agent:       &AgentProcess{Name: "a", Config: config.AgentConfig{Backend: "agy", Model: "gemini-3.7-flash"}},
			wantBackend: "agy",
			wantModel:   "gemini-3.7-flash",
			wantEffort:  "low",
		},
		{
			name:        "agy without model has no effort",
			agent:       &AgentProcess{Name: "a", Config: config.AgentConfig{Backend: "agy"}},
			wantBackend: "agy",
			wantModel:   "",
			wantEffort:  "",
		},
		{
			name:        "empty config stays empty (omitted, never guessed)",
			agent:       &AgentProcess{Name: "a"},
			wantBackend: "",
			wantModel:   "",
			wantEffort:  "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := testManager(acmmLevelPushCapable)
			m.agents["a"] = tc.agent

			backend, model, effort, ok := m.InvocationMetadata("a")
			if !ok {
				t.Fatal("InvocationMetadata: ok=false for a known agent")
			}
			if backend != tc.wantBackend || model != tc.wantModel || effort != tc.wantEffort {
				t.Errorf("InvocationMetadata = (%q, %q, %q), want (%q, %q, %q)",
					backend, model, effort, tc.wantBackend, tc.wantModel, tc.wantEffort)
			}
		})
	}
}

// TestInvocationMetadataUnknownAgent: the caller falls back to static config
// on ok=false, so an unknown name must report exactly that — not guesses.
func TestInvocationMetadataUnknownAgent(t *testing.T) {
	m := testManager(acmmLevelPushCapable)
	if backend, model, effort, ok := m.InvocationMetadata("nobody"); ok || backend != "" || model != "" || effort != "" {
		t.Errorf("unknown agent must be (\"\", \"\", \"\", false); got (%q, %q, %q, %v)", backend, model, effort, ok)
	}
}

// TestResolveReasoningEffort pins the single rule both attribution resolvers use.
// It exists because cmd/hive's config fallback previously carried its own
// hardcoded "low": the two paths could disagree, and the one that stamps PR
// bodies would have kept reporting an effort agy was no longer launched with.
func TestResolveReasoningEffort(t *testing.T) {
	cases := []struct {
		backend, model, configured, want string
	}{
		// An unsuffixed model is sent --effort <configured> when agy accepts
		// it, else agyDefaultEffort.
		{"agy", "gemini-3.7-flash", "", agyDefaultEffort},
		// A suffixed id is not sent --effort; the suffix is the effort recorded.
		{"agy", "gemini-3.8-flash-high", "", "high"},
		{"agy", "gemini-3.8-flash-medium", "", "medium"},
		// A configured effort agy accepts is the one agy is launched with.
		{"agy", "gemini-3.7-flash", "high", "high"},
		{"agy", "gemini-3.7-flash", "xhigh", "xhigh"},
		// The model suffix wins over the configured effort (never sent to agy).
		{"agy", "gemini-3.8-flash-high", "xhigh", "high"},
		// An Orchestrator id is never sent --effort, so nothing is recorded.
		{"agy", "gemini-pro-orchestrator-neon", "high", ""},
		// No model means agy is given no --effort at all, so claiming one
		// would advertise an effort agy never applied.
		{"agy", "", "", ""},
		{"agy", "", "high", ""},
		// codex is launched with -c model_reasoning_effort only when an effort
		// is configured; the configured value is the launch-time truth.
		{"codex", "gpt-5.6-terra", "", ""},
		{"codex", "gpt-5.6-terra", "xhigh", "xhigh"},
		{"codex", "", "high", "high"},
		// claude is launched with --effort only for a value Claude Code accepts
		// (#8377): the configured value is the launch-time truth when valid,
		// with or without a model; unset or dropped values report "".
		{"claude", "claude-sonnet-5", "", ""},
		{"claude", "claude-sonnet-5", "high", "high"},
		{"claude", "", "max", "max"},
		{"claude", "claude-sonnet-5", "minimal", ""}, // codex vocabulary, dropped at launch
		// omp is launched with --thinking only when an effort is configured;
		// the configured value is the launch-time truth.
		{"omp", "anthropic/claude-fable-5", "max", "max"},
		{"omp", "anthropic/claude-fable-5", "", ""},
		// litellm sends a configured effort as reasoning_effort on every
		// gateway request (hivecommons/hive#21416).
		{"litellm", "gpt-6.2-sol", "high", "high"},
		{"litellm", "gpt-6.2-sol", "", ""},
		// Every other backend takes effort from its own config, which the hive
		// does not resolve — "" is the honest answer, and an omitted field.
		{"bob", "", "", ""},
		{"", "", "", ""},
	}
	for _, c := range cases {
		if got := ResolveReasoningEffort(c.backend, c.model, c.configured); got != c.want {
			t.Errorf("ResolveReasoningEffort(%q, %q, %q) = %q, want %q", c.backend, c.model, c.configured, got, c.want)
		}
	}

	// The exported constant must not silently diverge from what agy is told.
	if agyDefaultEffort == "" {
		t.Error("agyDefaultEffort must name a real effort agy accepts (low/medium/high)")
	}
}
