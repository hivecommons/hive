package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestRunsConfigDefaults(t *testing.T) {
	var r RunsConfig
	if r.Spektacular.Enabled {
		t.Fatal("spektacular runner must be off by default")
	}
	if got := r.MaxStageRetriesOrDefault(); got != DefaultMaxStageRetries {
		t.Fatalf("MaxStageRetriesOrDefault() = %d, want %d", got, DefaultMaxStageRetries)
	}
	if got := r.Spektacular.BinaryOrDefault(); got != DefaultSpektacularBinary {
		t.Fatalf("BinaryOrDefault() = %q, want %q", got, DefaultSpektacularBinary)
	}
	if got := r.Spektacular.PollInterval(); got != time.Duration(DefaultSpektacularPollS)*time.Second {
		t.Fatalf("PollInterval() = %s, want %ds", got, DefaultSpektacularPollS)
	}
	if r.Spektacular.HubExecutorEnabled() {
		t.Fatal("hub executor must be off when Spektacular is off")
	}
}

func TestRunsConfigOverrides(t *testing.T) {
	r := RunsConfig{MaxStageRetries: 5, Spektacular: SpektacularConfig{Enabled: true, Binary: "  /opt/bin/spektacular ", PollIntervalS: 7}}
	if got := r.MaxStageRetriesOrDefault(); got != 5 {
		t.Fatalf("MaxStageRetriesOrDefault() = %d, want 5", got)
	}
	if got := r.Spektacular.BinaryOrDefault(); got != "/opt/bin/spektacular" {
		t.Fatalf("BinaryOrDefault() = %q", got)
	}
	if got := r.Spektacular.PollInterval(); got != 7*time.Second {
		t.Fatalf("PollInterval() = %s, want 7s", got)
	}
	if !r.Spektacular.HubExecutorEnabled() {
		t.Fatal("hub executor defaults on when Spektacular is enabled")
	}
	if got := r.Spektacular.HubExecutor.MaxConcurrentOrDefault(); got != DefaultSpektacularHubExecutorMaxConcurrent {
		t.Fatalf("MaxConcurrentOrDefault() = %d", got)
	}
	neg := RunsConfig{MaxStageRetries: -1, Spektacular: SpektacularConfig{PollIntervalS: -3}}
	if neg.MaxStageRetriesOrDefault() != DefaultMaxStageRetries || neg.Spektacular.PollInterval() != time.Duration(DefaultSpektacularPollS)*time.Second {
		t.Fatal("negative values must fall back to defaults")
	}
}

func TestTriageConfigDefaultsAndOverrides(t *testing.T) {
	var cfg TriageConfig
	if cfg.Enabled {
		t.Fatal("triage must be off by default")
	}
	if got := cfg.EffectiveMinBodyChars(); got != DefaultTriageMinBodyChars {
		t.Fatalf("min body = %d, want %d", got, DefaultTriageMinBodyChars)
	}
	if !cfg.ShouldClarifyComment() {
		t.Fatal("clarify comments default on once triage is enabled")
	}
	if got := cfg.EffectiveSpecLabels(); len(got) == 0 || got[0] != "kind/feature" {
		t.Fatalf("default spec labels = %v", got)
	}
	noComment := false
	cfg = TriageConfig{SpecLabels: []string{"design"}, FixLabels: []string{"bug"}, MinBodyChars: 12, ClarifyComment: &noComment}
	if cfg.EffectiveMinBodyChars() != 12 || cfg.ShouldClarifyComment() || cfg.EffectiveSpecLabels()[0] != "design" || cfg.EffectiveFixLabels()[0] != "bug" {
		t.Fatalf("overrides not honored: %+v", cfg)
	}
}

func TestSpektacularHubExecutorDefaults(t *testing.T) {
	var s SpektacularConfig
	if s.HubExecutorEnabled() {
		t.Fatal("hub executor must be off when Spektacular is disabled")
	}
	s.Enabled = true
	if !s.HubExecutorEnabled() {
		t.Fatal("hub executor should default on when Spektacular is enabled")
	}
	off := false
	s.HubExecutor.Enabled = &off
	if s.HubExecutorEnabled() {
		t.Fatal("explicit enabled=false must disable the hub executor")
	}

	var h SpektacularHubExecutorConfig
	if got := h.BackendOrDefault(""); got != DefaultSpektacularHubExecutorBackend {
		t.Errorf("BackendOrDefault(\"\") = %q, want %q", got, DefaultSpektacularHubExecutorBackend)
	}
	if got := h.BackendOrDefault(" claude "); got != "claude" {
		t.Errorf("BackendOrDefault(fallback) = %q, want claude", got)
	}
	if got := h.IdentityOrDefault(); got != DefaultSpektacularHubExecutorIdentity {
		t.Errorf("IdentityOrDefault() = %q, want %q", got, DefaultSpektacularHubExecutorIdentity)
	}
	if got, want := h.Timeout(), time.Duration(DefaultSpektacularHubExecutorTimeoutSeconds)*time.Second; got != want {
		t.Errorf("Timeout() = %v, want %v", got, want)
	}
	if got := h.MaxConcurrentOrDefault(); got != DefaultSpektacularHubExecutorMaxConcurrent {
		t.Errorf("MaxConcurrentOrDefault() = %d, want %d", got, DefaultSpektacularHubExecutorMaxConcurrent)
	}
}

func TestSpektacularHubExecutorOverrides(t *testing.T) {
	h := SpektacularHubExecutorConfig{
		Backend:        " codex ",
		Identity:       " spek-bot ",
		TimeoutSeconds: 90,
		MaxConcurrent:  3,
	}
	if got := h.BackendOrDefault("claude"); got != "codex" {
		t.Errorf("BackendOrDefault = %q, want codex", got)
	}
	if got := h.IdentityOrDefault(); got != "spek-bot" {
		t.Errorf("IdentityOrDefault = %q, want spek-bot", got)
	}
	if got := h.Timeout(); got != 90*time.Second {
		t.Errorf("Timeout = %v, want 90s", got)
	}
	if got := h.MaxConcurrentOrDefault(); got != 3 {
		t.Errorf("MaxConcurrentOrDefault = %d, want 3", got)
	}
}

// The hub executor's reasoning effort round-trips through hive.yaml and is
// validated against the same catalog the agents use (#23861).
func TestSpektacularHubExecutorReasoningEffort(t *testing.T) {
	var r RunsConfig
	raw := []byte("spektacular:\n  hub_executor:\n    backend: codex\n    reasoning_effort: HIGH\n")
	if err := yaml.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	if got := r.Spektacular.HubExecutor.NormalizedReasoningEffort(); got != "high" {
		t.Errorf("NormalizedReasoningEffort = %q, want high", got)
	}
	out, err := yaml.Marshal(r.Spektacular.HubExecutor)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "reasoning_effort: HIGH") {
		t.Errorf("marshalled hub executor missing reasoning_effort:\n%s", out)
	}
	for _, tc := range []struct {
		backend, effort string
		wantErr         bool
	}{
		{"codex", "high", false},
		{"codex", "bogus", true},
		{"claude", "xhigh", false},
		{"claude", "minimal", true},
		{"copilot", "high", false},
		{"copilot", "bogus", true},
		{"omp", "xhigh", false},
		{"bob", "high", true},
		{"", "medium", false},
		{"", "bogus", true},
		{"codex", "", false},
	} {
		s := SpektacularConfig{HubExecutor: SpektacularHubExecutorConfig{Backend: tc.backend, ReasoningEffort: tc.effort}}
		err := s.Validate()
		if tc.wantErr && err == nil {
			t.Errorf("backend %q effort %q: want error, got nil", tc.backend, tc.effort)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("backend %q effort %q: unexpected error %v", tc.backend, tc.effort, err)
		}
	}
}

func TestSpektacularInterviewModeDefaultsToHuman(t *testing.T) {
	if got := (SpektacularConfig{}).InterviewMode(); got != "human" {
		t.Fatalf("empty InterviewMode() = %q, want human", got)
	}
	if got := (SpektacularConfig{Interview: " auto "}).InterviewMode(); got != "auto" {
		t.Fatalf("auto InterviewMode() = %q, want auto", got)
	}
	if got := (SpektacularConfig{Interview: "surprise"}).InterviewMode(); got != "human" {
		t.Fatalf("unknown InterviewMode() = %q, want human", got)
	}
}

func TestSpektacularConfigValidateInterview(t *testing.T) {
	for _, ok := range []string{"", "auto", " Human "} {
		if err := (SpektacularConfig{Interview: ok}).Validate(); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", ok, err)
		}
	}
	if err := (SpektacularConfig{Interview: "atuo"}).Validate(); err == nil {
		t.Error("Validate(\"atuo\") = nil, want error")
	}
}

func TestRunsEngineDefaultsToSpektacular(t *testing.T) {
	if got := (RunsConfig{}).EngineOrDefault(); got != DefaultRunsEngine {
		t.Fatalf("unset EngineOrDefault() = %q, want %q", got, DefaultRunsEngine)
	}
	if err := (RunsConfig{}).ValidateEngine(); err != nil {
		t.Fatalf("unset ValidateEngine() = %v, want nil", err)
	}
}

func TestRunsEngineExplicitSpektacular(t *testing.T) {
	r := RunsConfig{Engine: " Spektacular "}
	if got := r.EngineOrDefault(); got != "spektacular" {
		t.Fatalf("EngineOrDefault() = %q, want spektacular", got)
	}
	if err := r.ValidateEngine(); err != nil {
		t.Fatalf("ValidateEngine() = %v, want nil", err)
	}
}

func TestRunsEngineUnknownFailsClosed(t *testing.T) {
	err := (RunsConfig{Engine: "nonesuch"}).ValidateEngine()
	if err == nil {
		t.Fatal("ValidateEngine(nonesuch) = nil, want error")
	}
	if !strings.Contains(err.Error(), "nonesuch") {
		t.Fatalf("error %q does not name the bad value", err)
	}
}

func TestRunsEngineOptionalEnginesNormalize(t *testing.T) {
	// ValidateEngine's registered-name check for the optional engines is
	// asserted where the engine packages are linked (their register tests
	// and cmd/hive's wire tests): this package's test binary links none of
	// them, so only the normalisation is asserted here.
	for _, name := range []string{RunsEngineOpenSpec, RunsEngineSpecKit} {
		r := RunsConfig{Engine: " " + strings.ToUpper(name) + " "}
		if got := r.EngineOrDefault(); got != name {
			t.Fatalf("EngineOrDefault() = %q, want %q", got, name)
		}
	}
}

func TestPlanningEngineEnabledReadsTheSelectedEnginesBlock(t *testing.T) {
	cases := []struct {
		name string
		runs RunsConfig
		want bool
	}{
		{name: "unset engine reads spektacular", runs: RunsConfig{Spektacular: SpektacularConfig{Enabled: true}}, want: true},
		{name: "unset engine off stays off", runs: RunsConfig{OpenSpec: OpenSpecConfig{Enabled: true}}, want: false},
		{name: "spektacular selected reads its own block", runs: RunsConfig{Engine: RunsEngineSpektacular, OpenSpec: OpenSpecConfig{Enabled: true}}, want: false},
		{name: "openspec selected reads its own block", runs: RunsConfig{Engine: RunsEngineOpenSpec, OpenSpec: OpenSpecConfig{Enabled: true}}, want: true},
		{name: "openspec selected ignores spektacular", runs: RunsConfig{Engine: RunsEngineOpenSpec, Spektacular: SpektacularConfig{Enabled: true}}, want: false},
		{name: "speckit selected reads its own block", runs: RunsConfig{Engine: RunsEngineSpecKit, SpecKit: SpecKitConfig{Enabled: true}}, want: true},
		{name: "speckit selected ignores the others", runs: RunsConfig{Engine: RunsEngineSpecKit, Spektacular: SpektacularConfig{Enabled: true}, OpenSpec: OpenSpecConfig{Enabled: true}}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.runs.PlanningEngineEnabled(); got != tc.want {
				t.Fatalf("PlanningEngineEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPlanningEngineSettingNamesTheSelectedBlock(t *testing.T) {
	if got := (RunsConfig{}).PlanningEngineSetting(); got != "runs.spektacular.enabled" {
		t.Fatalf("default PlanningEngineSetting() = %q", got)
	}
	if got := (RunsConfig{Engine: RunsEngineOpenSpec}).PlanningEngineSetting(); got != "runs.openspec.enabled" {
		t.Fatalf("openspec PlanningEngineSetting() = %q", got)
	}
	if got := (RunsConfig{Engine: RunsEngineSpecKit}).PlanningEngineSetting(); got != "runs.speckit.enabled" {
		t.Fatalf("speckit PlanningEngineSetting() = %q", got)
	}
}

func TestOpenSpecConfigDefaults(t *testing.T) {
	if got := (OpenSpecConfig{}).BinaryOrDefault(); got != DefaultOpenSpecBinary {
		t.Fatalf("BinaryOrDefault() = %q, want %q", got, DefaultOpenSpecBinary)
	}
	if got := (OpenSpecConfig{}).PollInterval(); got != time.Duration(DefaultOpenSpecPollS)*time.Second {
		t.Fatalf("PollInterval() = %v", got)
	}
	if got := (OpenSpecConfig{Binary: " /opt/openspec "}).BinaryOrDefault(); got != "/opt/openspec" {
		t.Fatalf("configured BinaryOrDefault() = %q", got)
	}
	if got := (OpenSpecConfig{PollIntervalS: 7}).PollInterval(); got != 7*time.Second {
		t.Fatalf("configured PollInterval() = %v", got)
	}
}

func TestSpecKitConfigDefaults(t *testing.T) {
	if got := (SpecKitConfig{}).BinaryOrDefault(); got != DefaultSpecKitBinary {
		t.Fatalf("BinaryOrDefault() = %q, want %q", got, DefaultSpecKitBinary)
	}
	if got := (SpecKitConfig{}).PollInterval(); got != time.Duration(DefaultSpecKitPollS)*time.Second {
		t.Fatalf("PollInterval() = %v", got)
	}
	if got := (SpecKitConfig{Binary: " /opt/specify "}).BinaryOrDefault(); got != "/opt/specify" {
		t.Fatalf("configured BinaryOrDefault() = %q", got)
	}
	if got := (SpecKitConfig{PollIntervalS: 7}).PollInterval(); got != 7*time.Second {
		t.Fatalf("configured PollInterval() = %v", got)
	}
}
