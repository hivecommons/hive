package config

import (
	"strings"
	"testing"
)

// The governor's cadence for a role (hivecommons/hive#26195). The invariant:
// a role resolves to the cadence the governor's own timer would use for the
// in-pod agent of that role, and a role with no agents entry still follows
// the mode's policies line for its class.

func roleCadenceConfig() *Config {
	return &Config{
		Agents: map[string]AgentConfig{
			"quality":   {Role: "quality", Enabled: true},
			"quality-2": {Role: "quality", Enabled: true, ReplicaOf: "quality"},
		},
		Governor: GovernorConfig{Modes: map[string]ModeConfig{
			"idle":  {Cadences: map[string]Cadence{"quality": "2h", "telemetry": "6h"}},
			"quiet": {Cadences: map[string]Cadence{}},
			"busy":  {Cadences: map[string]Cadence{"quality": "30m"}, Policies: map[string]string{"produces": "1h"}},
			"surge": {Cadences: map[string]Cadence{}, Policies: map[string]string{"produces": "pause", "resolves": "keep"}},
		}},
	}
}

func TestResolveModeCadenceIsTheGovernorChain(t *testing.T) {
	modes := roleCadenceConfig().Governor.Modes
	cases := []struct {
		mode, agent, base string
		want              Cadence
		ok                bool
	}{
		{"busy", "quality", "quality", "30m", true},
		{"busy", "quality-2", "quality", "30m", true}, // a replica reads its base
		{"quiet", "quality", "quality", "2h", true},   // no entry: the idle mode's
		{"quiet", "quality-2", "quality", "2h", true}, // the fallback reads the base too
		{"idle", "strategist", "strategist", "", false},
		{"busy", "strategist", "strategist", "", false},
		{"nonesuch", "quality", "quality", "2h", true}, // an unknown mode still falls back
		{"busy", "quality-2", "", "", false},           // no base given: only the exact name
	}
	for _, tc := range cases {
		got, ok := ResolveModeCadence(modes, tc.mode, tc.agent, tc.base)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ResolveModeCadence(%s, %s, %s) = %q, %v; want %q, %v", tc.mode, tc.agent, tc.base, got, ok, tc.want, tc.ok)
		}
	}
	if _, ok := ResolveModeCadence(nil, "busy", "quality", "quality"); ok {
		t.Error("no modes resolved a cadence")
	}
}

func TestRoleCadenceForModeFollowsEntriesPoliciesAndIdleFallback(t *testing.T) {
	cfg := roleCadenceConfig()
	cfg.CompileModePolicies()
	cases := []struct {
		role, mode string
		want       Cadence
		source     string
		paused     bool
	}{
		// A configured agent: its own entry wins over the mode's policy.
		{"quality", "busy", "30m", RoleCadenceSourceMode, false},
		// A configured agent with no entry in surge got the policy compiled in.
		{"quality", "surge", "pause", RoleCadenceSourcePolicy, true},
		{"quality", "quiet", "2h", RoleCadenceSourceIdle, false},
		{" Quality ", "BUSY", "30m", RoleCadenceSourceMode, false},
		// A role only Clankers run (no agents entry): the policy for its
		// class applies, though config load compiled nothing for it.
		{"strategist", "busy", "1h", RoleCadenceSourcePolicy, false},
		{"strategist", "surge", "pause", RoleCadenceSourcePolicy, true},
		{"strategist", "quiet", "", RoleCadenceSourceUnset, false},
		// Its own entry in a mode wins over that mode's policy.
		{"telemetry", "idle", "6h", RoleCadenceSourceMode, false},
		{"telemetry", "quiet", "6h", RoleCadenceSourceIdle, false},
		{"telemetry", "busy", "1h", RoleCadenceSourcePolicy, false},
		// "keep" changes nothing, and a class with no policy is untouched.
		{"scanner", "surge", "", RoleCadenceSourceUnset, false},
		// An unclassified role has no policy to follow.
		{"nonesuch", "surge", "", RoleCadenceSourceUnset, false},
		// No mode named: the governor's fallback mode.
		{"quality", "", "2h", RoleCadenceSourceMode, false},
	}
	for _, tc := range cases {
		got := cfg.RoleCadenceForMode(tc.role, tc.mode)
		if got.Cadence != tc.want || got.Source != tc.source || got.Paused() != tc.paused {
			t.Errorf("RoleCadenceForMode(%q, %q) = %q from %s paused=%v; want %q from %s paused=%v",
				tc.role, tc.mode, got.Cadence, got.Source, got.Paused(), tc.want, tc.source, tc.paused)
		}
		if got.Set() != (tc.source != RoleCadenceSourceUnset) {
			t.Errorf("RoleCadenceForMode(%q, %q).Set() = %v", tc.role, tc.mode, got.Set())
		}
	}
	var nilCfg *Config
	if got := nilCfg.RoleCadenceForMode("quality", "busy"); got.Set() || got.Source != RoleCadenceSourceUnset {
		t.Errorf("nil config resolved %+v", got)
	}
	if got := cfg.RoleCadenceForMode("", "busy"); got.Set() {
		t.Errorf("empty role resolved %+v", got)
	}
}

// The role answer and the governor's own chain cannot disagree for a
// configured agent, in any mode.
func TestRoleCadenceForModeAgreesWithTheGovernorChainForConfiguredAgents(t *testing.T) {
	cfg := roleCadenceConfig()
	cfg.CompileModePolicies()
	for _, mode := range []string{"idle", "quiet", "busy", "surge"} {
		for _, agent := range []string{"quality", "quality-2"} {
			want, ok := ResolveModeCadence(cfg.Governor.Modes, mode, agent, cfg.BaseAgentName(agent))
			got := cfg.RoleCadenceForMode(agent, mode)
			if got.Set() != ok || got.Cadence != want {
				t.Errorf("%s in %s: role cadence %q (set %v), governor chain %q (ok %v)", agent, mode, got.Cadence, got.Set(), want, ok)
			}
		}
	}
}

func TestRoleCadencePausedCoversOffAndPauseOnly(t *testing.T) {
	for value, want := range map[string]bool{"pause": true, "paused": true, "off": true, "OFF": true, "30m": false, "continuous": false} {
		rc := RoleCadence{Cadence: Cadence(value), Source: RoleCadenceSourceMode}
		if rc.Paused() != want {
			t.Errorf("cadence %q paused = %v, want %v", value, rc.Paused(), want)
		}
	}
	if (RoleCadence{Cadence: "pause", Source: RoleCadenceSourceUnset}).Paused() {
		t.Error("an unset cadence reads paused")
	}
	if (RoleCadence{Cadence: "pause"}).Set() {
		t.Error("a cadence with no source reads set")
	}
}

func TestClankerCadenceClassesDefaultToProducersAndAreReplaceable(t *testing.T) {
	cfg := roleCadenceConfig()
	if got := cfg.Governor.EffectiveClankerCadenceClasses(); len(got) != 1 || got[0] != QueueEffectProduces {
		t.Fatalf("default classes = %v, want [produces]", got)
	}
	// The default list is a copy: a caller cannot edit the default.
	cfg.Governor.EffectiveClankerCadenceClasses()[0] = "gates"
	if DefaultClankerCadenceClasses[0] != QueueEffectProduces {
		t.Fatal("the default class list was edited through its copy")
	}
	for role, want := range map[string]bool{
		"strategist": true, "quality": true, "operations": true, " Guide ": true,
		"scanner": false, "dedupe": false, "adjudicator": false, "reviewer": false, "ci-maintainer": false,
		"nonesuch": false, "": false,
	} {
		if got := cfg.ClankerCadenceApplies(role); got != want {
			t.Errorf("default: ClankerCadenceApplies(%q) = %v, want %v", role, got, want)
		}
	}

	// Turning it on for drainers is this one line.
	both := []string{" Produces ", "resolves", ""}
	cfg.Governor.ClankerCadenceClasses = &both
	for role, want := range map[string]bool{"strategist": true, "scanner": true, "dedupe": true, "reviewer": false} {
		if got := cfg.ClankerCadenceApplies(role); got != want {
			t.Errorf("produces+resolves: ClankerCadenceApplies(%q) = %v, want %v", role, got, want)
		}
	}

	// An explicit empty list turns the gate off for everyone.
	none := []string{}
	cfg.Governor.ClankerCadenceClasses = &none
	if cfg.ClankerCadenceApplies("strategist") {
		t.Error("an empty class list still holds producers")
	}

	// A queue_effect override moves an agent between classes.
	cfg.Governor.ClankerCadenceClasses = nil
	cfg.Agents["quality"] = AgentConfig{Role: "quality", Enabled: true, QueueEffect: "resolves"}
	if cfg.ClankerCadenceApplies("quality") {
		t.Error("quality overridden to resolves is still held as a producer")
	}

	var nilCfg *Config
	if !nilCfg.ClankerCadenceApplies("strategist") || nilCfg.ClankerCadenceApplies("scanner") {
		t.Error("a nil config must apply the built-in classes and the default list")
	}
}

func TestValidateClankerCadenceClasses(t *testing.T) {
	if err := validateClankerCadenceClasses(nil); err != nil {
		t.Fatalf("nil list: %v", err)
	}
	ok := []string{"produces", "Resolves", "gates"}
	if err := validateClankerCadenceClasses(&ok); err != nil {
		t.Fatalf("valid list: %v", err)
	}
	for _, bad := range [][]string{{"producers"}, {"produces", ""}, {" "}} {
		err := validateClankerCadenceClasses(&bad)
		if err == nil || !strings.Contains(err.Error(), "governor.clanker_cadence_classes") {
			t.Errorf("list %q: err = %v, want a governor.clanker_cadence_classes error", bad, err)
		}
	}
}
