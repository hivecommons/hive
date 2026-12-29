package config

import (
	"testing"
	"time"
)

// hivecommons/hive#26249: the rework hand-out settings and their defaults.
func TestContributeReworkSettingsDefaults(t *testing.T) {
	var c ContributeConfig
	if !c.RelayLaneReworkEnabled() || !c.ReworkTakeoverEnabled() {
		t.Fatal("relay_lane_rework and rework_takeover default to on")
	}
	if got := c.EffectiveReworkRequeueMax(); got != DefaultReworkRequeueMax {
		t.Fatalf("rework_requeue_max default = %d, want %d", got, DefaultReworkRequeueMax)
	}
	if got := c.EffectiveReworkRequeueInterval(); got != DefaultReworkRequeueInterval {
		t.Fatalf("rework_requeue_interval default = %s, want %s", got, DefaultReworkRequeueInterval)
	}
	if got := c.EffectiveRelayReworkMaxHandouts(); got != DefaultRelayReworkMaxHandouts {
		t.Fatalf("relay_rework_max_handouts default = %d, want %d", got, DefaultRelayReworkMaxHandouts)
	}
	if got := c.EffectiveReworkAuthorFirstWindow(); got != DefaultReworkAuthorFirstWindow {
		t.Fatalf("rework_author_first_window default = %s, want %s", got, DefaultReworkAuthorFirstWindow)
	}
}

func TestContributeReworkSettingsOverrides(t *testing.T) {
	off, on := false, true
	c := ContributeConfig{
		RelayLaneRework: &off, ReworkTakeover: &off,
		ReworkAuthorFirstWindow: "90s", ReworkRequeueMax: 5, ReworkRequeueInterval: "5m", RelayReworkMaxHandouts: 9,
	}
	if c.RelayLaneReworkEnabled() || c.ReworkTakeoverEnabled() {
		t.Fatal("an explicit false must switch the setting off")
	}
	c.RelayLaneRework, c.ReworkTakeover = &on, &on
	if !c.RelayLaneReworkEnabled() || !c.ReworkTakeoverEnabled() {
		t.Fatal("an explicit true must switch the setting on")
	}
	if c.EffectiveReworkAuthorFirstWindow() != 90*time.Second || c.EffectiveReworkRequeueInterval() != 5*time.Minute {
		t.Fatalf("durations not read: %s / %s", c.EffectiveReworkAuthorFirstWindow(), c.EffectiveReworkRequeueInterval())
	}
	if c.EffectiveReworkRequeueMax() != 5 || c.EffectiveRelayReworkMaxHandouts() != 9 {
		t.Fatalf("counts not read: %d / %d", c.EffectiveReworkRequeueMax(), c.EffectiveRelayReworkMaxHandouts())
	}
	// Bad or non-positive values fall back to the defaults.
	bad := ContributeConfig{ReworkAuthorFirstWindow: "soon", ReworkRequeueInterval: "-1m", ReworkRequeueMax: -2, RelayReworkMaxHandouts: -1}
	if bad.EffectiveReworkAuthorFirstWindow() != DefaultReworkAuthorFirstWindow || bad.EffectiveReworkRequeueInterval() != DefaultReworkRequeueInterval ||
		bad.EffectiveReworkRequeueMax() != DefaultReworkRequeueMax || bad.EffectiveRelayReworkMaxHandouts() != DefaultRelayReworkMaxHandouts {
		t.Fatalf("bad values did not fall back to the defaults: %+v", bad)
	}
	// The lane cap is never below the lost-delivery budget.
	low := ContributeConfig{ReworkRequeueMax: 10, RelayReworkMaxHandouts: 4}
	if got := low.EffectiveRelayReworkMaxHandouts(); got != 10 {
		t.Fatalf("relay_rework_max_handouts = %d, want it raised to rework_requeue_max (10)", got)
	}
}

// hivecommons/hive#26253: hive-authored rework for scanner workers and the
// base-only ordering both default to on, and an explicit false switches
// each off.
func TestContributeHiveAuthoredReworkSettings(t *testing.T) {
	var c ContributeConfig
	if !c.HiveAuthoredReworkEnabled() || !c.ReworkBaseOnlyLastEnabled() {
		t.Fatal("hive_authored_rework and rework_base_only_last default to on")
	}
	off, on := false, true
	c = ContributeConfig{HiveAuthoredRework: &off, ReworkBaseOnlyLast: &off}
	if c.HiveAuthoredReworkEnabled() || c.ReworkBaseOnlyLastEnabled() {
		t.Fatal("an explicit false must switch the setting off")
	}
	c = ContributeConfig{HiveAuthoredRework: &on, ReworkBaseOnlyLast: &on}
	if !c.HiveAuthoredReworkEnabled() || !c.ReworkBaseOnlyLastEnabled() {
		t.Fatal("an explicit true must switch the setting on")
	}
}

// hivecommons/hive#28004: nobody may rewrite a hive pull request until named.
func TestContributeMayRewriteHivePR(t *testing.T) {
	if (ContributeConfig{}).MayRewriteHivePR("alice") {
		t.Fatal("an unset hive_pr_rewrite_logins must name nobody")
	}
	c := ContributeConfig{HivePRRewriteLogins: []string{" @Alice ", "*", ""}}
	for login, want := range map[string]bool{"alice": true, "bob": false, "*bob": false, "": false} {
		if got := c.MayRewriteHivePR(login); got != want {
			t.Errorf("MayRewriteHivePR(%q) = %v, want %v", login, got, want)
		}
	}
}
