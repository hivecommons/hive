package config

import (
	"reflect"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// ProducerDrainActive is what every producer gate reads
// (hivecommons/hive#26131): engaged, and not past the deadline.
func TestProducerDrainActive(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour)
	past := now.Add(-time.Second)

	cases := []struct {
		name string
		hold ProducerHoldConfig
		want bool
	}{
		{"off", ProducerHoldConfig{}, false},
		{"off with a stale deadline", ProducerHoldConfig{Until: &future}, false},
		{"engaged, no deadline", ProducerHoldConfig{Engaged: true}, true},
		{"engaged, deadline ahead", ProducerHoldConfig{Engaged: true, Until: &future}, true},
		{"engaged, deadline passed", ProducerHoldConfig{Engaged: true, Until: &past}, false},
		{"engaged, deadline is this instant", ProducerHoldConfig{Engaged: true, Until: &now}, false},
	}
	for _, tc := range cases {
		g := GovernorConfig{ProducerHold: tc.hold}
		if got := g.ProducerDrainActive(now); got != tc.want {
			t.Errorf("%s: ProducerDrainActive = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The Drain exempt list (hivecommons/hive#26131): brainstorm by default, and
// a configured list replaces the default rather than adding to it.
func TestDrainExemptRoles(t *testing.T) {
	var g GovernorConfig
	if got := g.EffectiveDrainExemptRoles(); !reflect.DeepEqual(got, []string{"brainstorm"}) {
		t.Fatalf("default exempt list = %v, want [brainstorm]", got)
	}
	// The default is copied, not shared.
	g.EffectiveDrainExemptRoles()[0] = "mutated"
	if DefaultDrainExemptRoles[0] != "brainstorm" {
		t.Fatal("a caller mutated DefaultDrainExemptRoles")
	}
	g.DrainExemptRoles = &[]string{" Guide ", "", "outreach"}
	if got := g.EffectiveDrainExemptRoles(); !reflect.DeepEqual(got, []string{"guide", "outreach"}) {
		t.Fatalf("configured exempt list = %v, want [guide outreach]", got)
	}
	g.DrainExemptRoles = &[]string{}
	if got := g.EffectiveDrainExemptRoles(); len(got) != 0 {
		t.Fatalf("an explicit empty list = %v, want no exemptions", got)
	}
}

func TestDrainExemptAndDrainHoldsAgent(t *testing.T) {
	c := &Config{Agents: map[string]AgentConfig{
		"brainstorm":   {Role: "brainstorm", QueueEffect: QueueEffectProduces},
		"brainstorm-2": {Role: "brainstorm", ReplicaOf: "brainstorm"},
		"ideas":        {Role: "brainstorm", QueueEffect: QueueEffectProduces},
		"guide":        {Role: "guide"},
		"scanner":      {Role: "scanner"},
	}}
	for _, name := range []string{"brainstorm", " Brainstorm ", "brainstorm-2", "ideas"} {
		if !c.DrainExempt(name) {
			t.Errorf("%q must be exempt by default", name)
		}
		if c.DrainHoldsAgent(name) {
			t.Errorf("%q is exempt and must not be held, whatever its queue_effect", name)
		}
	}
	for _, name := range []string{"guide", "operations", "architect", "strategist"} {
		if c.DrainExempt(name) || !c.DrainHoldsAgent(name) {
			t.Errorf("%q must be held: exempt=%v holds=%v", name, c.DrainExempt(name), c.DrainHoldsAgent(name))
		}
	}
	for _, name := range []string{"scanner", "reviewer", "dedupe", ""} {
		if c.DrainExempt(name) || c.DrainHoldsAgent(name) {
			t.Errorf("%q is neither exempt nor a producer: exempt=%v holds=%v", name, c.DrainExempt(name), c.DrainHoldsAgent(name))
		}
	}
	var nilCfg *Config
	if !nilCfg.DrainExempt("brainstorm") || nilCfg.DrainExempt("guide") || !nilCfg.DrainHoldsAgent("guide") {
		t.Error("a nil config must apply the default exempt list and the built-in classes")
	}
	c.Governor.DrainExemptRoles = &[]string{"guide"}
	if c.DrainExempt("brainstorm") || !c.DrainHoldsAgent("brainstorm") {
		t.Error("a configured list must replace the default: brainstorm (configured produces) is held")
	}
	if !c.DrainExempt("guide") || c.DrainHoldsAgent("guide") {
		t.Error("guide on the configured list must be exempt")
	}
}

// An explicit empty list must survive a save and reload as "exempt nothing",
// not fall back to the default.
func TestDrainExemptRolesYAMLRoundTrip(t *testing.T) {
	for name, in := range map[string]*[]string{"unset": nil, "empty": {}, "custom": {"guide"}} {
		data, err := yaml.Marshal(GovernorConfig{DrainExemptRoles: in})
		if err != nil {
			t.Fatalf("%s: marshal: %v", name, err)
		}
		var out GovernorConfig
		if err := yaml.Unmarshal(data, &out); err != nil {
			t.Fatalf("%s: unmarshal: %v", name, err)
		}
		want := GovernorConfig{DrainExemptRoles: in}.EffectiveDrainExemptRoles()
		if got := out.EffectiveDrainExemptRoles(); !reflect.DeepEqual(got, want) && (len(got) != 0 || len(want) != 0) {
			t.Errorf("%s: after a round trip the exempt list is %v, want %v (yaml: %s)", name, got, want, data)
		}
	}
}
