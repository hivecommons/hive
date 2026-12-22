package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/autobalance"
	"gopkg.in/yaml.v3"
)

func TestDefaultQueueEffect(t *testing.T) {
	cases := []struct {
		role string
		want string
	}{
		{"strategist", QueueEffectProduces},
		{"outreach", QueueEffectProduces},
		{"architect", QueueEffectProduces},
		{"quality", QueueEffectProduces},
		{"sec-check", QueueEffectProduces},
		{"redteam", QueueEffectProduces},
		{"scanner", QueueEffectResolves}, // drain: verifies and closes completed work
		{"telemetry", QueueEffectProduces},
		{"adjudicator", QueueEffectResolves},
		{"dedupe", QueueEffectResolves},
		{"ci-maintainer", QueueEffectResolves},
		{"operations", QueueEffectProduces},
		{"reviewer", QueueEffectGates},
		{"final-review", QueueEffectGates},
		{"supervisor", QueueEffectGates},
		{" Scanner ", QueueEffectResolves},
		{"guide", QueueEffectProduces},
		{"custom", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := DefaultQueueEffect(tc.role); got != tc.want {
			t.Errorf("DefaultQueueEffect(%q) = %q, want %q", tc.role, got, tc.want)
		}
	}
}

func TestAgentQueueEffect(t *testing.T) {
	cfg := &Config{AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{
		"scanner":     {Role: "scanner"},
		"scanner-2":   {Role: "scanner", ReplicaOf: "scanner"},
		"reviewer":    {}, // role empty: falls back to the name
		"my-checker":  {Role: "reviewer"},
		"adjudicator": {Role: "reviewer"}, // pack adjudicator reuses the reviewer lane
		"scout":       {Role: "scanner", QueueEffect: "gates"},
		"scout-2":     {Role: "scanner", ReplicaOf: "scout"},
		"helper":      {Role: "custom"},
		"helper-pin":  {Role: "custom", QueueEffect: " Gates "},
	}}}
	cases := []struct {
		agent string
		want  string
	}{
		{"scanner", QueueEffectResolves},
		{"scanner-2", QueueEffectResolves},
		{"reviewer", QueueEffectGates},
		{"my-checker", QueueEffectGates},
		{"adjudicator", QueueEffectResolves}, // name default beats the role
		{"scout", QueueEffectGates},          // per-agent override beats the scanner default
		{"scout-2", QueueEffectGates},        // replica inherits the base override
		{"helper", ""},                       // unknown role: uncategorised
		{"helper-pin", QueueEffectGates},     // override on an unknown role
		{"dedupe", QueueEffectResolves},      // not configured: name as role
	}
	for _, tc := range cases {
		if got := cfg.AgentQueueEffect(tc.agent); got != tc.want {
			t.Errorf("AgentQueueEffect(%q) = %q, want %q", tc.agent, got, tc.want)
		}
	}
}

// queueEffectFleet is every role-defaulted agent plus one uncategorised one.
func queueEffectFleet() map[string]AgentConfig {
	agents := map[string]AgentConfig{"custom-bot": {Role: "custom"}}
	for _, role := range autobalance.ClassifiedRoles() {
		agents[role] = AgentConfig{Role: role}
	}
	return agents
}

func busyCadences() map[string]Cadence {
	out := map[string]Cadence{}
	for name := range queueEffectFleet() {
		out[name] = "30m"
	}
	return out
}

func TestCompileModePolicies_MatchesHandEdits(t *testing.T) {
	// The hand-edited config an operator writes today: the nine produce lanes
	// (guide and operations are producers since hivecommons/hive#26131)
	// paused in surge, everything else left out of the mode. The scanner is a
	// drain lane, so a produces:pause policy must not touch it.
	hand := map[string]Cadence{}
	for _, p := range []string{"strategist", "outreach", "architect", "quality", "sec-check", "redteam", "telemetry", "guide", "operations"} {
		hand[p] = "pause"
	}

	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{Agents: queueEffectFleet()},
		Governor: GovernorConfig{Modes: map[string]ModeConfig{
			"surge": {Threshold: 40, Policies: map[string]string{
				QueueEffectProduces: "pause",
				QueueEffectResolves: ModePolicyKeep,
				QueueEffectGates:    ModePolicyKeep,
			}},
			"busy": {Threshold: 10, Cadences: busyCadences()},
		}},
	}
	cfg.CompileModePolicies()

	if got := cfg.Governor.Modes["surge"].Cadences; !reflect.DeepEqual(got, hand) {
		t.Fatalf("surge cadences = %v, want the hand edits %v", got, hand)
	}
	if got := cfg.Governor.Modes["busy"].Cadences; !reflect.DeepEqual(got, busyCadences()) {
		t.Fatalf("a mode without policies changed: %v", got)
	}
	for name := range hand {
		if !cfg.Governor.Modes["surge"].CompiledFromPolicy(name) {
			t.Errorf("%s not marked as compiled from policy", name)
		}
	}
	// Downstream lookups see the compiled cadence like a hand-written one.
	if !cfg.HasAnyCadence("strategist") {
		t.Error("compiled cadence invisible to HasAnyCadence")
	}
}

func TestCompileModePolicies_ExplicitCadenceWins(t *testing.T) {
	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{
			"scanner":   {Role: "scanner"},
			"scanner-2": {Role: "scanner", ReplicaOf: "scanner"},
			"quality":   {Role: "quality"},
			"dedupe":    {Role: "dedupe"},
			"reviewer":  {Role: "reviewer"},
		}},
		Governor: GovernorConfig{Modes: map[string]ModeConfig{
			"surge": {
				Cadences: map[string]Cadence{"scanner": "4h", "reviewer": "continuous"},
				Policies: map[string]string{"produces": "pause", "resolves": "15m", "gates": "pause"},
			},
		}},
	}
	// scanner's cadence is hand-written YAML with no ownership marker and no
	// level pack: it still beats the shorthand (#22460).
	cfg.Governor.ClaimCadenceOwnership("surge", "reviewer")
	cfg.CompileModePolicies()
	want := map[string]Cadence{
		"scanner":  "4h",         // hand-written beats the shorthand
		"quality":  "pause",      // compiled
		"dedupe":   "15m",        // compiled from a non-pause cadence
		"reviewer": "continuous", // operator-owned beats the shorthand
		// scanner-2 inherits its base's explicit cadence: no entry.
	}
	if got := cfg.Governor.Modes["surge"].Cadences; !reflect.DeepEqual(got, want) {
		t.Fatalf("cadences = %v, want %v", got, want)
	}
	if cfg.Governor.Modes["surge"].CompiledFromPolicy("scanner") {
		t.Error("explicit cadence reported as compiled")
	}
}

// Level packs seed a cadence for every pack agent in every mode. Those are
// not operator-owned, so the shorthand must replace them — otherwise it is a
// silent no-op for every pack-covered agent — and a save must write the pack
// value back rather than the expansion.
func TestCompileModePolicies_OverridesPackSeededCadences(t *testing.T) {
	level := 6
	cfg := &Config{
		ACMMLevel: &level,
		AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{
			"scanner":   {Role: "scanner"},
			"scanner-2": {Role: "scanner", ReplicaOf: "scanner"},
			"quality":   {Role: "quality"},
			"architect": {Role: "architect"},
			"dedupe":    {Role: "dedupe"},
		}},
		Governor: GovernorConfig{Modes: map[string]ModeConfig{
			"surge": {
				// Pack-seeded (level-6 surge): no ownership markers.
				Cadences: map[string]Cadence{"scanner": "1h", "quality": "3h", "dedupe": "24h", "architect": "2h"},
				Policies: map[string]string{"produces": "pause", "resolves": "keep"},
			},
		}},
	}
	// An operator tuned architect by hand: that one still wins.
	cfg.Governor.ClaimCadenceOwnership("surge", "architect")
	cfg.CompileModePolicies()

	want := map[string]Cadence{
		"scanner":   "1h", // resolves: keep, never paused by a produces policy
		"quality":   "pause",
		"dedupe":    "24h", // resolves: keep
		"architect": "2h",  // operator-owned
	}
	mode := cfg.Governor.Modes["surge"]
	if !reflect.DeepEqual(mode.Cadences, want) {
		t.Fatalf("cadences = %v, want %v", mode.Cadences, want)
	}
	if !mode.CompiledFromPolicy("quality") || mode.CompiledFromPolicy("architect") || mode.CompiledFromPolicy("scanner") {
		t.Fatal("compiled markers wrong for pack-seeded, operator-owned and drain lanes")
	}

	// A save writes the pack cadences it replaced, not the expansion.
	out, err := yaml.Marshal(mode)
	if err != nil {
		t.Fatal(err)
	}
	var back ModeConfig
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	wantSaved := map[string]Cadence{"scanner": "1h", "quality": "3h", "dedupe": "24h", "architect": "2h"}
	if !reflect.DeepEqual(back.Cadences, wantSaved) {
		t.Fatalf("saved cadences = %v, want the pack values %v\n%s", back.Cadences, wantSaved, out)
	}

	// Recompiling is idempotent, and dropping the policy restores the pack values.
	cfg.CompileModePolicies()
	if got := cfg.Governor.Modes["surge"].Cadences; !reflect.DeepEqual(got, want) {
		t.Fatalf("second compile = %v, want %v", got, want)
	}
	m := cfg.Governor.Modes["surge"]
	m.Policies = nil
	cfg.Governor.Modes["surge"] = m
	cfg.CompileModePolicies()
	if got := cfg.Governor.Modes["surge"].Cadences; !reflect.DeepEqual(got, wantSaved) {
		t.Fatalf("after dropping policies = %v, want the pack values %v", got, wantSaved)
	}
}

// With a level pack active, an unowned cadence that differs from the pack's
// seed was written by hand and wins; one equal to the seed is replaced.
func TestCompileModePolicies_HandWrittenBeatsPackSeed(t *testing.T) {
	level := 6
	cfg := &Config{
		ACMMLevel: &level,
		AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{
			"scanner": {Role: "scanner"},
			"quality": {Role: "quality"},
		}},
		Governor: GovernorConfig{Modes: map[string]ModeConfig{
			"surge": {
				// Level-6 surge seeds scanner 1h and quality 3h; the hand
				// edits below sit at 4h so they differ from the pack seed.
				Cadences: map[string]Cadence{"scanner": "4h", "quality": "4h"},
				Policies: map[string]string{"produces": "pause"},
			},
		}},
	}
	cfg.CompileModePolicies()
	// quality's 4h differs from the pack's 3h seed, so it wins; scanner is a
	// drain lane and a produces policy must not touch it.
	want := map[string]Cadence{"scanner": "4h", "quality": "4h"}
	if got := cfg.Governor.Modes["surge"].Cadences; !reflect.DeepEqual(got, want) {
		t.Fatalf("cadences = %v, want %v", got, want)
	}
}

// An operator edit that sets a compiled cadence to the same value it already
// has must be saved as that value, not as the pack value the shorthand
// replaced, so the next load does not run the agent at the pack cadence.
func TestReleaseCompiledCadence_OperatorEditEqualToCompiled(t *testing.T) {
	level := 6
	cfg := &Config{
		ACMMLevel: &level,
		AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{
			"quality": {Role: "quality"},
		}},
		Governor: GovernorConfig{Modes: map[string]ModeConfig{
			"surge": {
				Cadences: map[string]Cadence{"quality": "3h"},
				Policies: map[string]string{"produces": "pause"},
			},
		}},
	}
	cfg.CompileModePolicies()
	mode := cfg.Governor.Modes["surge"]
	before := mode
	// What the dashboard cadence edit does.
	mode.Cadences["quality"] = "pause"
	mode.ReleaseCompiledCadence("quality")
	cfg.Governor.Modes["surge"] = mode
	cfg.Governor.ClaimCadenceOwnership("surge", "quality")

	if mode.CompiledFromPolicy("quality") {
		t.Fatal("operator-set cadence still reported as compiled")
	}
	if !before.CompiledFromPolicy("quality") {
		t.Fatal("release edited the rollback copy's compiled record")
	}
	out, err := yaml.Marshal(mode)
	if err != nil {
		t.Fatal(err)
	}
	var back ModeConfig
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.Cadences["quality"]; got != "pause" {
		t.Fatalf("saved quality cadence = %q, want pause\n%s", got, out)
	}
	cfg.CompileModePolicies()
	if got := cfg.Governor.Modes["surge"].Cadences["quality"]; got != "pause" {
		t.Fatalf("recompiled quality cadence = %q, want pause", got)
	}
}

// Claiming a cadence equal to the compiled value is enough on its own: neither
// a recompile nor a save may turn it back into the pack value the shorthand
// replaced, even when the caller did not release the compiled record.
func TestCompileModePolicies_ClaimedEqualToCompiledKept(t *testing.T) {
	level := 6
	cfg := &Config{
		ACMMLevel: &level,
		AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{
			"quality": {Role: "quality"},
		}},
		Governor: GovernorConfig{Modes: map[string]ModeConfig{
			"surge": {
				Cadences: map[string]Cadence{"quality": "3h"},
				Policies: map[string]string{"produces": "pause"},
			},
		}},
	}
	cfg.CompileModePolicies()
	if !cfg.Governor.Modes["surge"].CompiledFromPolicy("quality") {
		t.Fatal("precondition: quality not compiled")
	}
	cfg.Governor.ClaimCadenceOwnership("surge", "quality")

	out, err := yaml.Marshal(cfg.Governor.Modes["surge"])
	if err != nil {
		t.Fatal(err)
	}
	var back ModeConfig
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.Cadences["quality"]; got != "pause" {
		t.Fatalf("saved quality cadence = %q, want pause\n%s", got, out)
	}

	// A compiled record that survives the claim (e.g. restored from a copy)
	// must still not revert the operator's value on recompile.
	mode := cfg.Governor.Modes["surge"]
	mode.compiled = map[string]Cadence{"quality": "pause"}
	mode.shadowed = map[string]Cadence{"quality": "3h"}
	cfg.Governor.Modes["surge"] = mode
	cfg.CompileModePolicies()
	if got := cfg.Governor.Modes["surge"].Cadences["quality"]; got != "pause" {
		t.Fatalf("recompiled quality cadence = %q, want pause", got)
	}
	if cfg.Governor.Modes["surge"].CompiledFromPolicy("quality") {
		t.Fatal("claimed cadence still reported as compiled")
	}
}

// An overlay reload compiles the seed, adopts the operator-owned cadences
// from the dashboard overlay, then compiles again. An operator cadence equal
// to the compiled value must survive the second pass rather than revert to
// the pack value the first pass replaced.
func TestAdoptOperatorCadenceOverrides_EqualToCompiledSurvivesRecompile(t *testing.T) {
	level := 6
	cfg := &Config{
		ACMMLevel: &level,
		AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{
			"quality": {Role: "quality"},
		}},
		Governor: GovernorConfig{Modes: map[string]ModeConfig{
			"surge": {
				Cadences: map[string]Cadence{"quality": "3h"},
				Policies: map[string]string{"produces": "pause"},
			},
		}},
	}
	cfg.CompileModePolicies()
	overlay := &Config{Governor: GovernorConfig{Modes: map[string]ModeConfig{
		"surge": {Cadences: map[string]Cadence{"quality": "pause"}},
	}}}
	overlay.Governor.ClaimCadenceOwnership("surge", "quality")

	adoptOperatorCadenceOverrides(cfg, overlay)
	cfg.CompileModePolicies()

	mode := cfg.Governor.Modes["surge"]
	if got := mode.Cadences["quality"]; got != "pause" {
		t.Fatalf("quality cadence after reload = %q, want the operator's pause", got)
	}
	if mode.CompiledFromPolicy("quality") {
		t.Fatal("operator-owned cadence reported as compiled")
	}
	if got, ok := mode.persistedCadence("quality"); !ok || got != "pause" {
		t.Fatalf("persisted quality cadence = %q (ok=%v), want pause", got, ok)
	}
}

func TestCompileModePolicies_PerAgentOverride(t *testing.T) {
	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{
			"quality":   {Role: "quality", QueueEffect: "resolves"},
			"architect": {Role: "architect"},
		}},
		Governor: GovernorConfig{Modes: map[string]ModeConfig{
			"surge": {Policies: map[string]string{"produces": "pause", "resolves": "keep"}},
		}},
	}
	cfg.CompileModePolicies()
	want := map[string]Cadence{"architect": "pause"}
	if got := cfg.Governor.Modes["surge"].Cadences; !reflect.DeepEqual(got, want) {
		t.Fatalf("cadences = %v, want %v (quality overridden to resolves must be kept)", got, want)
	}
}

func TestCompileModePolicies_IdempotentAndRecompiles(t *testing.T) {
	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{"quality": {Role: "quality"}, "architect": {Role: "architect"}}},
		Governor: GovernorConfig{Modes: map[string]ModeConfig{
			"surge": {Policies: map[string]string{"produces": "pause"}},
		}},
	}
	cfg.CompileModePolicies()
	cfg.CompileModePolicies()
	if got := len(cfg.Governor.Modes["surge"].Cadences); got != 2 {
		t.Fatalf("second compile changed the expansion: %v", cfg.Governor.Modes["surge"].Cadences)
	}
	// The operator later changes quality's cadence by hand: it is now explicit.
	cfg.Governor.Modes["surge"].Cadences["quality"] = "2h"
	// And the policy is relaxed.
	m := cfg.Governor.Modes["surge"]
	m.Policies = map[string]string{"produces": "keep"}
	cfg.Governor.Modes["surge"] = m
	cfg.CompileModePolicies()
	want := map[string]Cadence{"quality": "2h"}
	if got := cfg.Governor.Modes["surge"].Cadences; !reflect.DeepEqual(got, want) {
		t.Fatalf("recompile = %v, want %v", got, want)
	}
}

func TestModeConfigYAML_PoliciesRoundTrip(t *testing.T) {
	src := `
governor:
  modes:
    surge:
      threshold: 40
      ci-maintainer: 10m
      policies:
        produces: pause
        resolves: keep
        gates: keep
    busy:
      threshold: 10
      scanner: 30m
agents:
  scanner: {role: scanner}
  quality: {role: quality}
  ci-maintainer: {role: ci-maintainer}
`
	var cfg Config
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatal(err)
	}
	surge := cfg.Governor.Modes["surge"]
	if surge.Threshold != 40 {
		t.Fatalf("threshold = %d", surge.Threshold)
	}
	if _, ok := surge.Cadences["policies"]; ok {
		t.Fatal("policies parsed as an agent cadence")
	}
	if surge.Policies["produces"] != "pause" {
		t.Fatalf("policies = %v", surge.Policies)
	}
	cfg.CompileModePolicies()
	if got := cfg.Governor.Modes["surge"].Cadences; !reflect.DeepEqual(got, map[string]Cadence{
		"ci-maintainer": "10m", "quality": "pause",
	}) {
		t.Fatalf("compiled = %v", got)
	}

	out, err := yaml.Marshal(cfg.Governor.Modes["surge"])
	if err != nil {
		t.Fatal(err)
	}
	var back ModeConfig
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Cadences, map[string]Cadence{"ci-maintainer": "10m"}) {
		t.Fatalf("save persisted the expansion: %s", out)
	}
	if !reflect.DeepEqual(back.Policies, surge.Policies) {
		t.Fatalf("save lost the policies: %s", out)
	}
}

func TestModeConfigYAML_WithoutPoliciesUnchanged(t *testing.T) {
	src := "threshold: 5\nscanner: 15m\nci-maintainer: 15m\n"
	var m ModeConfig
	if err := yaml.Unmarshal([]byte(src), &m); err != nil {
		t.Fatal(err)
	}
	if m.Policies != nil {
		t.Fatalf("policies = %v, want nil", m.Policies)
	}
	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{"scanner": {Role: "scanner"}, "quality": {Role: "quality"}}},
		Governor:           GovernorConfig{Modes: map[string]ModeConfig{"idle": m}},
	}
	cfg.CompileModePolicies()
	want := map[string]Cadence{"scanner": "15m", "ci-maintainer": "15m"}
	if got := cfg.Governor.Modes["idle"].Cadences; !reflect.DeepEqual(got, want) {
		t.Fatalf("cadences = %v, want %v", got, want)
	}
	out, err := yaml.Marshal(cfg.Governor.Modes["idle"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "policies") {
		t.Fatalf("marshal added policies: %s", out)
	}
}

func TestValidateModePolicies(t *testing.T) {
	cases := []struct {
		name     string
		policies map[string]string
		wantErr  string
	}{
		{"nil", nil, ""},
		{"keep and pause", map[string]string{"produces": "pause", "resolves": "keep", "gates": "KEEP"}, ""},
		{"cadence", map[string]string{"resolves": "15m"}, ""},
		{"unknown category", map[string]string{"drains": "pause"}, "unknown category"},
		{"empty value", map[string]string{"produces": " "}, "value is required"},
		{"bad cadence", map[string]string{"produces": "sometimes"}, "policies.produces"},
		{"zero interval", map[string]string{"produces": "0s"}, "positive interval"},
		{"continuous", map[string]string{"gates": "continuous"}, ""},
	}
	for _, tc := range cases {
		err := validateModePolicies("surge", tc.policies)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s: unexpected error %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err = %v, want containing %q", tc.name, err, tc.wantErr)
		}
	}
}

func TestValidateQueueEffect(t *testing.T) {
	for _, v := range []string{"", "produces", "RESOLVES", " gates "} {
		if !ValidateQueueEffect(v) {
			t.Errorf("ValidateQueueEffect(%q) = false", v)
		}
	}
	for _, v := range []string{"drains", "produce", "pause"} {
		if ValidateQueueEffect(v) {
			t.Errorf("ValidateQueueEffect(%q) = true", v)
		}
	}
}
