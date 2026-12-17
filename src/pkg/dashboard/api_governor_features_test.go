package dashboard

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

// TestCovGov_Features exercises PUT /api/config/governor/features: a bad body is
// rejected, each of the four features' fields is set on Config and persisted,
// the plan_from_label pointer is set to an explicit value, and an invalid
// tracing endpoint is rejected.
func TestCovGov_Features(t *testing.T) {
	s := covApiServer(t)

	// Malformed JSON → 400.
	if rec := doPutRaw(s, "/api/config/governor/features", "bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("features bad body: %d", rec.Code)
	}

	// A bad tracing endpoint (not http(s)) → 400.
	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"tracingEndpoint": "ftp://collector:4318",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad tracing endpoint: expected 400, got %d", rec.Code)
	}

	// A sample ratio out of range → 400.
	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"tracingSampleRatio": 1.5,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad sample ratio: expected 400, got %d", rec.Code)
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"otelEndpoint": "ftp://collector:4318",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad otel endpoint: expected 400, got %d", rec.Code)
	}

	// Set every field in one valid PUT.
	planTrue := true
	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"ioscanEnabled":          true,
		"tracingEnabled":         true,
		"tracingEndpoint":        "https://otel-collector:4318",
		"tracingSampleRatio":     0.5,
		"otelServiceName":        "hive-ui",
		"otelInsecure":           true,
		"otelHeaders":            map[string]string{"authorization": "${OTEL_TOKEN}"},
		"retroEnabled":           true,
		"retroAnalysisModel":     "claude-sonnet",
		"mintEnabled":            true,
		"mintIssuer":             "https://mint.example.com",
		"planFromLabel":          planTrue,
		"formalEnabled":          true,
		"personaLearningEnabled": true,
		"claimsEnabled":          true,
		"claimsTtlS":             7200,
	}); rec.Code != http.StatusOK {
		t.Fatalf("features ok: %d", rec.Code)
	}

	cfg := s.deps.Config
	if !cfg.Persona.Learning.Enabled {
		t.Errorf("persona.learning.enabled not persisted from personaLearningEnabled")
	}
	if !cfg.Governor.Claims.Enabled || cfg.Governor.Claims.TTLS != 7200 {
		t.Errorf("claims = %+v, want enabled with ttl_s 7200", cfg.Governor.Claims)
	}
	if !cfg.Ioscan.IsEnabled() {
		t.Errorf("ioscan not enabled")
	}
	if !cfg.Tracing.Enabled || !cfg.OTel.Enabled {
		t.Errorf("tracing/otel not enabled: tracing=%v otel=%v", cfg.Tracing.Enabled, cfg.OTel.Enabled)
	}
	if cfg.Tracing.Endpoint != "https://otel-collector:4318" || cfg.OTel.Endpoint != "https://otel-collector:4318" {
		t.Errorf("tracing endpoint = %q otel endpoint = %q", cfg.Tracing.Endpoint, cfg.OTel.Endpoint)
	}
	if cfg.Tracing.SampleRatio != 0.5 || cfg.OTel.SampleRatio != 0.5 {
		t.Errorf("tracing sample ratio = %v otel sample ratio = %v", cfg.Tracing.SampleRatio, cfg.OTel.SampleRatio)
	}
	if cfg.OTel.ServiceName != "hive-ui" || !cfg.OTel.Insecure || cfg.OTel.Headers["authorization"] != "${OTEL_TOKEN}" {
		t.Errorf("advanced otel fields not set: %+v", cfg.OTel)
	}
	if !cfg.Retro.Enabled || cfg.Retro.AnalysisModel != "claude-sonnet" {
		t.Errorf("retro fields not set: %+v", cfg.Retro)
	}
	if !cfg.Mint.Enabled {
		t.Errorf("mint not enabled")
	}
	if cfg.Mint.Issuer != "https://mint.example.com" {
		t.Errorf("mint issuer = %q", cfg.Mint.Issuer)
	}
	// KeyPath must never be touched by this handler.
	if cfg.Mint.KeyPath != "" {
		t.Errorf("mint key path unexpectedly set: %q", cfg.Mint.KeyPath)
	}
	if cfg.Planning.PlanFromLabel == nil || *cfg.Planning.PlanFromLabel != true {
		t.Errorf("plan_from_label pointer = %v (want explicit true)", cfg.Planning.PlanFromLabel)
	}
	if !cfg.Quality.Formal {
		t.Errorf("formal verification toggle not enabled")
	}

	// An explicit false must flip the pointer to false, not clear it.
	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"planFromLabel": false,
	}); rec.Code != http.StatusOK {
		t.Fatalf("plan false ok: %d", rec.Code)
	}
	if cfg.Planning.PlanFromLabel == nil || *cfg.Planning.PlanFromLabel != false {
		t.Errorf("plan_from_label pointer after false = %v (want explicit false)", cfg.Planning.PlanFromLabel)
	}

	// The plan-child routing tri-state (#24362) behaves the same way. The PUT
	// response is the features payload, so it doubles as the GET check: it
	// reports the tri-state plus the effective value the Features toggle
	// renders.
	routingRec := doPut(s, "/api/config/governor/features", map[string]any{
		"childRouting": false,
	})
	if routingRec.Code != http.StatusOK {
		t.Fatalf("child routing false ok: %d", routingRec.Code)
	}
	if cfg.Planning.ChildRouting == nil || *cfg.Planning.ChildRouting != false {
		t.Fatalf("planning.child_routing pointer = %v (want explicit false)", cfg.Planning.ChildRouting)
	}
	var routingPayload struct {
		ChildRouting          *bool `json:"childRouting"`
		ChildRoutingEffective bool   `json:"childRoutingEffective"`
	}
	if err := json.NewDecoder(routingRec.Body).Decode(&routingPayload); err != nil {
		t.Fatalf("decode features payload: %v", err)
	}
	if routingPayload.ChildRouting == nil || *routingPayload.ChildRouting != false {
		t.Errorf("features childRouting = %v (want explicit false)", routingPayload.ChildRouting)
	}
	if routingPayload.ChildRoutingEffective {
		t.Errorf("features childRoutingEffective = true (want false while explicitly disabled)")
	}

	// An absent field leaves prior values unchanged (only ioscan sent here).
	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"ioscanEnabled": false,
	}); rec.Code != http.StatusOK {
		t.Fatalf("partial update ok: %d", rec.Code)
	}
	if cfg.Ioscan.IsEnabled() {
		t.Errorf("ioscan should be disabled after partial update")
	}
	// Tracing endpoint set earlier must survive the partial update.
	if cfg.Tracing.Endpoint != "https://otel-collector:4318" {
		t.Errorf("tracing endpoint lost on partial update: %q", cfg.Tracing.Endpoint)
	}
}

func TestCovGov_FeaturesFormalRoundTripAndGate(t *testing.T) {
	s := covApiServer(t)
	level := config.FormalQualityMinACMMLevel
	s.deps.Config.ACMMLevel = &level

	if rec := putFeatures(s, map[string]any{"formalEnabled": true}, func(r *http.Request) {
		r.Header.Set("X-Hive-Role", "read-write")
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner PUT formalEnabled = %d, want 403", rec.Code)
	}

	if rec := doPut(s, "/api/config/governor/features", map[string]any{"formalEnabled": true}); rec.Code != http.StatusOK {
		t.Fatalf("formal toggle PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Quality.Formal {
		t.Fatal("quality.formal was not persisted into config")
	}

	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET governor config: %d — %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Features struct {
			FormalEnabled      bool `json:"formalEnabled"`
			FormalAvailable    bool `json:"formalAvailable"`
			FormalMinACMMLevel int  `json:"formalMinACMMLevel"`
			ACMMLevel          int  `json:"acmmLevel"`
		} `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding governor payload: %v", err)
	}
	if !payload.Features.FormalEnabled || !payload.Features.FormalAvailable {
		t.Fatalf("formal payload = %+v, want enabled and available", payload.Features)
	}
	if payload.Features.FormalMinACMMLevel != config.FormalQualityMinACMMLevel || payload.Features.ACMMLevel != level {
		t.Fatalf("formal gate payload = %+v, want min/acmm %d", payload.Features, level)
	}

	low := config.FormalQualityMinACMMLevel - 1
	s.deps.Config.ACMMLevel = &low
	rec = doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET low-ACMM governor config: %d — %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding low-ACMM governor payload: %v", err)
	}
	if !payload.Features.FormalEnabled || payload.Features.FormalAvailable {
		t.Fatalf("low-ACMM formal payload = %+v, want persisted enabled but unavailable", payload.Features)
	}
}

// review.plan_match.enabled (#8317) follows the formal toggle's contract:
// owner-only, absent key leaves it alone, explicit false turns it off, and
// the GET reports it so the Features tab can prefill the switch.
func TestCovGov_FeaturesPlanMatchToggle(t *testing.T) {
	s := covApiServer(t)
	if s.deps.Config.Review.PlanMatch.Enabled {
		t.Fatal("plan_match must default off")
	}
	if rec := putFeatures(s, map[string]any{"planMatchEnabled": true}, func(r *http.Request) {
		r.Header.Set("X-Hive-Role", "read-write")
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner PUT planMatchEnabled = %d, want 403", rec.Code)
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{"planMatchEnabled": true}); rec.Code != http.StatusOK {
		t.Fatalf("plan_match toggle PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Review.PlanMatch.Enabled {
		t.Fatal("review.plan_match.enabled was not persisted into config")
	}
	// A PUT that does not mention the key leaves it as it was.
	if rec := doPut(s, "/api/config/governor/features", map[string]any{"retroEnabled": true}); rec.Code != http.StatusOK {
		t.Fatalf("unrelated PUT: %d", rec.Code)
	}
	if !s.deps.Config.Review.PlanMatch.Enabled {
		t.Fatal("absent planMatchEnabled key cleared the toggle")
	}

	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET governor config: %d — %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Features struct {
			PlanMatchEnabled bool `json:"planMatchEnabled"`
		} `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding governor payload: %v", err)
	}
	if !payload.Features.PlanMatchEnabled {
		t.Fatalf("features payload does not report plan_match on: %s", rec.Body.String())
	}

	if rec := doPut(s, "/api/config/governor/features", map[string]any{"planMatchEnabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("plan_match off PUT: %d", rec.Code)
	}
	if s.deps.Config.Review.PlanMatch.Enabled {
		t.Fatal("explicit false did not turn plan_match off")
	}
}

func TestCovGov_FeaturesEndpointOnlyPreservesLegacyEnabled(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.Tracing.Enabled = true

	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"tracingEndpoint": "https://otel-new:4318",
	}); rec.Code != http.StatusOK {
		t.Fatalf("endpoint-only update: %d", rec.Code)
	}

	if got := s.deps.Config.EffectiveOTel(); !got.Enabled || got.Endpoint != "https://otel-new:4318" {
		t.Fatalf("effective otel after endpoint-only update = %+v", got)
	}
}

func TestGovernorFeaturesRotationRoundTrip(t *testing.T) {
	s := covApiServer(t)

	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"rotationEnabled":            true,
		"rotationThresholdPct":       72,
		"rotationHighVolumeCadenceS": 900,
		"rotationProviders": map[string]any{
			"github": map[string]any{
				"class":             "subscription",
				"backends":          []string{"copilot"},
				"monthly_allowance": 1000,
			},
			"anthropic": map[string]any{
				"class":    "metered",
				"backends": []string{"claude"},
			},
		},
		"rotationAgents": map[string]string{"worker": "T1", "planner": "T2"},
	}); rec.Code != http.StatusOK {
		t.Fatalf("rotation features update status = %d; body=%q", rec.Code, rec.Body.String())
	}

	rot := s.deps.Config.Governor.Rotation
	if !rot.Enabled || rot.ThresholdPct != 72 || rot.HighVolumeCadenceS != 900 {
		t.Fatalf("rotation scalars = %+v", rot)
	}
	if got := rot.Providers["github"].Backends; len(got) != 1 || got[0] != "copilot" {
		t.Fatalf("github backends = %v", got)
	}
	if rot.Providers["github"].MonthlyAllowance != 1000 || rot.Providers["github"].Class != "subscription" {
		t.Fatalf("github provider config = %+v", rot.Providers["github"])
	}
	if rot.AgentTiers["worker"] != "T1" || rot.AgentTiers["planner"] != "T2" {
		t.Fatalf("agent tiers = %+v", rot.AgentTiers)
	}

	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("governor config status = %d; body=%q", rec.Code, rec.Body.String())
	}
	var payload struct {
		Features struct {
			RotationEnabled            bool                      `json:"rotationEnabled"`
			RotationThresholdPct       int                       `json:"rotationThresholdPct"`
			RotationHighVolumeCadenceS int                       `json:"rotationHighVolumeCadenceS"`
			RotationProviders          map[string]map[string]any `json:"rotationProviders"`
			RotationAgents             map[string]string         `json:"rotationAgents"`
		} `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid governor JSON: %v", err)
	}
	if !payload.Features.RotationEnabled || payload.Features.RotationThresholdPct != 72 || payload.Features.RotationHighVolumeCadenceS != 900 {
		t.Fatalf("rotation features response = %+v", payload.Features)
	}
	if payload.Features.RotationAgents["worker"] != "T1" {
		t.Fatalf("rotation agents response = %+v", payload.Features.RotationAgents)
	}
	if payload.Features.RotationProviders["github"]["class"] != "subscription" {
		t.Fatalf("rotation providers response = %+v", payload.Features.RotationProviders)
	}
}

func TestGovernorFeaturesRotationDefaults(t *testing.T) {
	s := covApiServer(t)

	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("governor config status = %d; body=%q", rec.Code, rec.Body.String())
	}
	var payload struct {
		Features struct {
			RotationThresholdPct       int `json:"rotationThresholdPct"`
			RotationHighVolumeCadenceS int `json:"rotationHighVolumeCadenceS"`
		} `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid governor JSON: %v", err)
	}
	if payload.Features.RotationThresholdPct != 85 || payload.Features.RotationHighVolumeCadenceS != 1800 {
		t.Fatalf("rotation defaults = %+v", payload.Features)
	}
}

func TestGovernorFeaturesRotationValidation(t *testing.T) {
	s := covApiServer(t)
	cases := []struct {
		name string
		body map[string]any
	}{
		{name: "threshold zero", body: map[string]any{"rotationThresholdPct": 0}},
		{name: "threshold too high", body: map[string]any{"rotationThresholdPct": 101}},
		{name: "unknown spektacular interview", body: map[string]any{"spektacularInterview": "atuo"}},
		{name: "bad tier", body: map[string]any{"rotationAgents": map[string]string{"worker": "T4"}}},
		{name: "unknown backend", body: map[string]any{
			"rotationProviders": map[string]any{
				"github": map[string]any{"class": "subscription", "backends": []string{"unknown-cli"}},
			},
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rec := doPut(s, "/api/config/governor/features", tc.body); rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body=%q", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestGovernorFeaturesRunCheckpointPolicyRoundTripAndValidation(t *testing.T) {
	s := covApiServer(t)
	level := config.RunImplementCheckpointMinACMM
	s.deps.Config.ACMMLevel = &level

	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"checkpointSpecEnabled":      true,
		"checkpointPlanEnabled":      false,
		"checkpointImplementEnabled": true,
		"runWaitTimeoutSeconds":      120,
		"runWaitSeverity":            "page",
	}); rec.Code != http.StatusOK {
		t.Fatalf("run checkpoint policy update status = %d; body=%q", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Runs.CheckpointBlocks("spec") || s.deps.Config.Runs.CheckpointBlocks("plan") || !s.deps.Config.Runs.CheckpointBlocks("implement") {
		t.Fatalf("checkpoint policy = %+v", s.deps.Config.Runs.Checkpoints)
	}
	if s.deps.Config.Runs.EffectiveWaitTimeoutSeconds() != 120 || s.deps.Config.Runs.EffectiveWaitSeverity() != "page" {
		t.Fatalf("wait policy = %+v", s.deps.Config.Runs)
	}

	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("governor config status = %d; body=%q", rec.Code, rec.Body.String())
	}
	var payload struct {
		Features struct {
			CheckpointSpecEnabled           bool   `json:"checkpointSpecEnabled"`
			CheckpointPlanEnabled           bool   `json:"checkpointPlanEnabled"`
			CheckpointImplementEnabled      bool   `json:"checkpointImplementEnabled"`
			CheckpointImplementAvailable    bool   `json:"checkpointImplementAvailable"`
			CheckpointImplementMinACMMLevel int    `json:"checkpointImplementMinACMMLevel"`
			RunWaitTimeoutSeconds           int    `json:"runWaitTimeoutSeconds"`
			RunWaitSeverity                 string `json:"runWaitSeverity"`
		} `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid governor JSON: %v", err)
	}
	if !payload.Features.CheckpointSpecEnabled || payload.Features.CheckpointPlanEnabled || !payload.Features.CheckpointImplementEnabled ||
		!payload.Features.CheckpointImplementAvailable || payload.Features.CheckpointImplementMinACMMLevel != config.RunImplementCheckpointMinACMM ||
		payload.Features.RunWaitTimeoutSeconds != 120 || payload.Features.RunWaitSeverity != "page" {
		t.Fatalf("run checkpoint payload = %+v", payload.Features)
	}

	low := config.RunImplementCheckpointMinACMM - 3
	s.deps.Config.ACMMLevel = &low
	rec = doOwnerGet(s, "/api/config/governor")
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid low-ACMM governor JSON: %v", err)
	}
	if payload.Features.CheckpointImplementAvailable {
		t.Fatalf("implement checkpoint should be unavailable at L%d: %+v", low, payload.Features)
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"checkpointImplementEnabled": false,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("low-ACMM implement checkpoint disable status = %d, want 400", rec.Code)
	}

	for _, body := range []map[string]any{
		{"runWaitTimeoutSeconds": 0},
		{"runWaitSeverity": "loud"},
	} {
		if rec := doPut(s, "/api/config/governor/features", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid run wait body %v status = %d, want 400", body, rec.Code)
		}
	}
}

// TestCovGov_PersonaLearningToggleDefaultOffAndRoundTrips pins the #8363
// operator toggle: off unless set, owner-gated like every features write,
// and reported back on GET so the Features panel renders its state.
func TestCovGov_PersonaLearningToggleDefaultOffAndRoundTrips(t *testing.T) {
	s := covApiServer(t)
	if s.deps.Config.Persona.Learning.Enabled {
		t.Fatal("persona learning must default off")
	}
	if rec := putFeatures(s, map[string]any{"personaLearningEnabled": true}, func(r *http.Request) {
		r.Header.Set("X-Hive-Role", "read-write")
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner PUT personaLearningEnabled = %d, want 403", rec.Code)
	}
	if s.deps.Config.Persona.Learning.Enabled {
		t.Fatal("forbidden PUT mutated persona.learning.enabled")
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{"personaLearningEnabled": true}); rec.Code != http.StatusOK {
		t.Fatalf("persona learning toggle PUT: %d - %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Persona.Learning.Enabled {
		t.Fatal("persona.learning.enabled was not persisted into config")
	}
	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET governor config: %d - %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Features struct {
			PersonaLearningEnabled bool `json:"personaLearningEnabled"`
		} `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding governor payload: %v", err)
	}
	if !payload.Features.PersonaLearningEnabled {
		t.Fatalf("features payload = %+v, want personaLearningEnabled", payload.Features)
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{"personaLearningEnabled": false}); rec.Code != http.StatusOK || s.deps.Config.Persona.Learning.Enabled {
		t.Fatalf("persona learning toggle off: %d, enabled=%v", rec.Code, s.deps.Config.Persona.Learning.Enabled)
	}
}

// #8380: the issue-claims toggle follows the formalEnabled pattern — off by
// default, owner-writable, reported on the governor GET with the effective
// TTL, and a negative TTL is refused.
func TestGovernorFeatures_IssueClaimsToggle(t *testing.T) {
	s := covApiServer(t)

	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET governor config: %d — %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Features struct {
			ClaimsEnabled bool `json:"claimsEnabled"`
			ClaimsTTLS    int  `json:"claimsTtlS"`
		} `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding governor payload: %v", err)
	}
	if payload.Features.ClaimsEnabled {
		t.Fatal("claims must report off by default")
	}
	if payload.Features.ClaimsTTLS != int(issueclaim.DefaultTTL.Seconds()) {
		t.Fatalf("claimsTtlS = %d, want the default %d", payload.Features.ClaimsTTLS, int(issueclaim.DefaultTTL.Seconds()))
	}

	if rec := doPut(s, "/api/config/governor/features", map[string]any{"claimsTtlS": -1}); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative ttl accepted: %d", rec.Code)
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{"claimsEnabled": true, "claimsTtlS": 600}); rec.Code != http.StatusOK {
		t.Fatalf("PUT claims: %d — %s", rec.Code, rec.Body.String())
	}
	rec = doOwnerGet(s, "/api/config/governor")
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding governor payload: %v", err)
	}
	if !payload.Features.ClaimsEnabled || payload.Features.ClaimsTTLS != 600 {
		t.Fatalf("claims payload = %+v, want enabled with 600s", payload.Features)
	}
}

// #10981: the ranked-claim lifetimes are owner-writable through the features
// PUT, reported with defaults applied, validated against the effective max,
// and applied to the live ledger without a restart.
func TestGovernorFeatures_ClaimsTTLs(t *testing.T) {
	s := covApiServer(t)
	ledger, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), s.deps.Config.Governor.Claims.Policy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	ledger.SetNow(func() time.Time { return now })
	s.deps.IssueClaims = ledger

	type ttlPayload struct {
		Features struct {
			Human       int             `json:"claimsHumanTtlS"`
			Agent       int             `json:"claimsAgentTtlS"`
			Contributor int             `json:"claimsContributorTtlS"`
			Max         int             `json:"claimsMaxTtlS"`
			Defaults    map[string]int  `json:"claimsTtlDefaults"`
			Set         map[string]bool `json:"claimsTtlSet"`
		} `json:"features"`
	}
	get := func() ttlPayload {
		t.Helper()
		rec := doOwnerGet(s, "/api/config/governor")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET governor config: %d — %s", rec.Code, rec.Body.String())
		}
		var p ttlPayload
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("decoding governor payload: %v", err)
		}
		return p
	}

	p := get()
	if p.Features.Human != int(claims.DefaultHumanTTL.Seconds()) || p.Features.Agent != int(claims.DefaultAgentTTL.Seconds()) ||
		p.Features.Contributor != int(claims.DefaultContributorTTL.Seconds()) || p.Features.Max != int(claims.DefaultMaxTTL.Seconds()) {
		t.Fatalf("default effective TTLs = %+v", p.Features)
	}
	if p.Features.Defaults["claimsAgentTtlS"] != int(claims.DefaultAgentTTL.Seconds()) || p.Features.Set["claimsAgentTtlS"] {
		t.Fatalf("defaults/set = %v %v", p.Features.Defaults, p.Features.Set)
	}

	for name, body := range map[string]map[string]any{
		"negative human":     {"claimsHumanTtlS": -1},
		"negative max":       {"claimsMaxTtlS": -60},
		"agent above max":    {"claimsMaxTtlS": 3600, "claimsAgentTtlS": 7200},
		"max below defaults": {"claimsMaxTtlS": 600},
	} {
		if rec := doPut(s, "/api/config/governor/features", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", name, rec.Code)
		}
	}
	if c := s.deps.Config.Governor.Claims; c.HumanTTLS != 0 || c.AgentTTLS != 0 || c.MaxTTLS != 0 {
		t.Fatalf("rejected PUT mutated config: %+v", c)
	}

	held, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 1, Holder: "alice", Kind: claims.KindHuman})
	if err != nil {
		t.Fatal(err)
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"claimsHumanTtlS": 3600, "claimsAgentTtlS": 600, "claimsContributorTtlS": 300, "claimsMaxTtlS": 7200,
	}); rec.Code != http.StatusOK {
		t.Fatalf("PUT claims TTLs: %d — %s", rec.Code, rec.Body.String())
	}
	p = get()
	if p.Features.Human != 3600 || p.Features.Agent != 600 || p.Features.Contributor != 300 || p.Features.Max != 7200 {
		t.Fatalf("effective TTLs after PUT = %+v", p.Features)
	}
	if !p.Features.Set["claimsHumanTtlS"] || p.Features.Defaults["claimsHumanTtlS"] != int(issueclaim.DefaultTTL.Seconds()) {
		t.Fatalf("defaults/set after PUT = %v %v", p.Features.Defaults, p.Features.Set)
	}

	if c, ok := ledger.Lookup("o/r", 1); !ok || c.ExpiresAt != held.Claim.ExpiresAt {
		t.Fatalf("live claim expiry changed: %+v", c)
	}
	res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 2, Holder: "bot", Kind: claims.KindAgent})
	if err != nil || res.Claim.ExpiresAt != now.Add(10*time.Minute) {
		t.Fatalf("agent claim after PUT expires=%v err=%v, want +10m", res.Claim.ExpiresAt, err)
	}

	if rec := doPut(s, "/api/config/governor/features", map[string]any{"claimsAgentTtlS": 0}); rec.Code != http.StatusOK {
		t.Fatalf("reset agent TTL: %d — %s", rec.Code, rec.Body.String())
	}
	if p = get(); p.Features.Agent != int(claims.DefaultAgentTTL.Seconds()) || p.Features.Set["claimsAgentTtlS"] {
		t.Fatalf("agent TTL after reset = %d set=%v", p.Features.Agent, p.Features.Set)
	}
}

// TestCovGov_FeaturesPublicationRoundTripAndGate covers the audit issue
// publisher toggle (#8353): owner-only, persisted into config, an unroutable
// private channel rejected before anything is mutated, and the GET payload
// reporting the ACMM L3 availability gate.
func TestCovGov_FeaturesPublicationRoundTripAndGate(t *testing.T) {
	s := covApiServer(t)
	level := config.PublicationMinACMMLevel
	s.deps.Config.ACMMLevel = &level

	if rec := putFeatures(s, map[string]any{"publicationEnabled": true}, func(r *http.Request) {
		r.Header.Set("X-Hive-Role", "read-write")
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner PUT publicationEnabled = %d, want 403", rec.Code)
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"publicationEnabled": true, "publicationPrivateChannel": "mailto:security@example.com",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("unroutable private channel = %d, want 400", rec.Code)
	}
	if s.deps.Config.Publication.Enabled {
		t.Fatal("a rejected body must not mutate publication.enabled")
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{
		"publicationEnabled": true, "publicationPrivateChannel": " repo:acme/security ", "publicationOwner": " maintainer ",
	}); rec.Code != http.StatusOK {
		t.Fatalf("publication toggle PUT: %d — %s", rec.Code, rec.Body.String())
	}
	got := s.deps.Config.Publication
	if !got.Enabled || got.PrivateChannel != "repo:acme/security" || got.Owner != "maintainer" {
		t.Fatalf("publication config = %+v", got)
	}

	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET governor config: %d — %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Features struct {
			PublicationEnabled        bool   `json:"publicationEnabled"`
			PublicationPrivateChannel string `json:"publicationPrivateChannel"`
			PublicationOwner          string `json:"publicationOwner"`
			PublicationAvailable      bool   `json:"publicationAvailable"`
			PublicationMinACMMLevel   int    `json:"publicationMinACMMLevel"`
		} `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding governor payload: %v", err)
	}
	f := payload.Features
	if !f.PublicationEnabled || !f.PublicationAvailable || f.PublicationPrivateChannel != "repo:acme/security" || f.PublicationOwner != "maintainer" {
		t.Fatalf("publication payload = %+v", f)
	}
	if f.PublicationMinACMMLevel != config.PublicationMinACMMLevel {
		t.Fatalf("publication min level = %d, want %d", f.PublicationMinACMMLevel, config.PublicationMinACMMLevel)
	}

	low := config.PublicationMinACMMLevel - 1
	s.deps.Config.ACMMLevel = &low
	rec = doOwnerGet(s, "/api/config/governor")
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding low-ACMM governor payload: %v", err)
	}
	if !payload.Features.PublicationEnabled || payload.Features.PublicationAvailable {
		t.Fatalf("low-ACMM publication payload = %+v, want persisted enabled but unavailable", payload.Features)
	}
}

// TestCovGov_FeaturesExtFlueToggle covers the #8361 external-execution toggle:
// it is off by default, an unknown mode is rejected, the toggle and mode round
// trip through Config, and the GET payload reports the effective mode and
// whether the adapter is linked into this build.
func TestCovGov_FeaturesExtFlueToggle(t *testing.T) {
	s := covApiServer(t)
	if s.deps.Config.FlueBindingEnabled() {
		t.Fatal("binding must be off by default")
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{"extFlueMode": "publish"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad mode: expected 400, got %d", rec.Code)
	}
	if s.deps.Config.Runs.External.Flue.Mode != "" {
		t.Fatal("a rejected mode must not be applied")
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{"extFlueEnabled": true, "extFlueMode": config.FlueBindingModeReportOnly}); rec.Code != http.StatusOK {
		t.Fatalf("toggle PUT: %d %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Runs.External.Flue.Enabled || s.deps.Config.FlueBindingMode() != config.FlueBindingModeReportOnly {
		t.Fatalf("config after PUT = %+v", s.deps.Config.Runs.External.Flue)
	}
	got := s.featuresSectionWithLinked(s.deps.Config)
	if got["extFlueEnabled"] != true || got["extFlueMode"] != config.FlueBindingModeReportOnly || got["extFlueLinked"] != false || got["extFlueEndpointSet"] != false {
		t.Fatalf("features response = %v", got)
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{"extFlueEnabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("toggle off PUT: %d", rec.Code)
	}
	if s.deps.Config.FlueBindingEnabled() || featuresSectionResponse(s.deps.Config)["extFlueMode"] != config.FlueBindingModeOff {
		t.Fatal("toggle off did not disable the binding")
	}
}

// TestCovGov_FeaturesExtOMPToggle covers the #8361 step 9 OMP host toggle: off
// by default, independent of the Flue toggle, an unknown mode is rejected,
// the toggle and mode round trip through Config, and the GET payload reports
// the effective mode, whether the adapter is linked, and whether a workflow
// version is pinned.
func TestCovGov_FeaturesExtOMPToggle(t *testing.T) {
	s := covApiServer(t)
	if s.deps.Config.OMPBindingEnabled() {
		t.Fatal("host must be off by default")
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{"extOmpMode": "enforce"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad mode: expected 400, got %d", rec.Code)
	}
	if s.deps.Config.Runs.External.OMP.Mode != "" {
		t.Fatal("a rejected mode must not be applied")
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{"extOmpEnabled": true, "extOmpMode": config.FlueBindingModeReportOnly}); rec.Code != http.StatusOK {
		t.Fatalf("toggle PUT: %d %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Runs.External.OMP.Enabled || s.deps.Config.OMPBindingMode() != config.FlueBindingModeReportOnly {
		t.Fatalf("config after PUT = %+v", s.deps.Config.Runs.External.OMP)
	}
	if s.deps.Config.FlueBindingEnabled() {
		t.Fatal("the OMP toggle must not enable the Flue binding")
	}
	got := s.featuresSectionWithLinked(s.deps.Config)
	if got["extOmpEnabled"] != true || got["extOmpMode"] != config.FlueBindingModeReportOnly || got["extOmpLinked"] != false || got["extOmpVersionSet"] != false {
		t.Fatalf("features response = %v", got)
	}
	if got["extFlueEnabled"] != false {
		t.Fatalf("flue view changed by the omp toggle: %v", got["extFlueEnabled"])
	}
	if rec := doPut(s, "/api/config/governor/features", map[string]any{"extOmpEnabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("toggle off PUT: %d", rec.Code)
	}
	if s.deps.Config.OMPBindingEnabled() || featuresSectionResponse(s.deps.Config)["extOmpMode"] != config.FlueBindingModeOff {
		t.Fatal("toggle off did not disable the host")
	}
}

func TestCovGov_FeaturesExtensionsRoundTrip(t *testing.T) {
	s := covApiServer(t)
	body := map[string]any{
		"spektacularEnabled":     true,
		"spektacularPollS":       15,
		"maxStageRetries":        4,
		"triageEnabled":          true,
		"triageSpecLabels":       []string{"design", "run/spec"},
		"triageFixLabels":        []string{"bug"},
		"triageMinBodyChars":     120,
		"triageClarifyComment":   false,
		"extFlueEnabled":         true,
		"extFlueMode":            config.FlueBindingModeReportOnly,
		"extFlueEndpoint":        " https://flue.example ",
		"extFlueWorkflowVersion": " wf-v1 ",
		"wavefrontEnabled":       true,
		"wavefrontUrl":           "https://wavefront.example/graph.json",
		"wavefrontRepo":          "acme/widgets",
		"wavefrontReceiptsDir":   " /data/wavefront/receipts ",
	}
	if rec := doPut(s, "/api/config/governor/features", body); rec.Code != http.StatusOK {
		t.Fatalf("extensions PUT: %d %s", rec.Code, rec.Body.String())
	}
	cfg := s.deps.Config
	if !cfg.Runs.Spektacular.Enabled || cfg.Runs.Spektacular.PollIntervalS != 15 || cfg.Runs.MaxStageRetries != 4 || !cfg.Governor.WorkSource.RunStages {
		t.Fatalf("spektacular config = %+v work_source=%+v", cfg.Runs, cfg.Governor.WorkSource)
	}
	if !cfg.Runs.Triage.Enabled || cfg.Runs.Triage.MinBodyChars != 120 || cfg.Runs.Triage.ShouldClarifyComment() {
		t.Fatalf("triage config = %+v", cfg.Runs.Triage)
	}
	if cfg.Runs.External.Flue.Endpoint != "https://flue.example" || cfg.Runs.External.Flue.WorkflowVersion != "wf-v1" {
		t.Fatalf("flue config = %+v", cfg.Runs.External.Flue)
	}
	if !cfg.Governor.WorkSource.Wavefront.Enabled || cfg.Governor.WorkSource.Wavefront.URL == "" || cfg.Governor.WorkSource.Wavefront.Repo != "acme/widgets" {
		t.Fatalf("wavefront config = %+v", cfg.Governor.WorkSource.Wavefront)
	}
	got := featuresSectionResponse(cfg)
	if got["runStages"] != true || got["extFlueEndpoint"] != "https://flue.example" || got["wavefrontRepo"] != "acme/widgets" {
		t.Fatalf("features response = %v", got)
	}
}

func TestCovGov_FeaturesExtensionsValidation(t *testing.T) {
	s := covApiServer(t)
	bad := []map[string]any{
		{"spektacularPollS": 0},
		{"maxStageRetries": -1},
		{"triageMinBodyChars": -1},
		{"wavefrontEnabled": true, "wavefrontPath": "graph.json", "wavefrontUrl": "https://wavefront.example/graph.json", "wavefrontRepo": "acme/widgets"},
		{"wavefrontEnabled": true, "wavefrontUrl": "ftp://wavefront.example/graph.json", "wavefrontRepo": "acme/widgets"},
	}
	for _, body := range bad {
		if rec := doPut(s, "/api/config/governor/features", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("body %#v: got %d want 400 (%s)", body, rec.Code, rec.Body.String())
		}
	}
}
