package config

import (
	"testing"
	"time"
)

// hivecommons/hive#26265: the contributor round-robin settings and defaults.
func TestContributeRoundRobinSettingsDefaults(t *testing.T) {
	var c ContributeConfig
	if !c.ContributorRoundRobinEnabled() {
		t.Fatal("contributor_round_robin defaults to on")
	}
	if got := c.EffectiveRoundRobinTurnPassAfter(); got != DefaultRoundRobinTurnPassAfter {
		t.Fatalf("round_robin_turn_pass_after default = %s, want %s", got, DefaultRoundRobinTurnPassAfter)
	}
	if got := c.EffectiveRoundRobinContinuityWindow(); got != DefaultReworkAuthorFirstWindow {
		t.Fatalf("round_robin_continuity_window default = %s, want rework_author_first_window's %s", got, DefaultReworkAuthorFirstWindow)
	}
}

func TestContributeRoundRobinSettingsOverrides(t *testing.T) {
	off := false
	c := ContributeConfig{
		ContributorRoundRobin: &off, RoundRobinTurnPassAfter: "45s",
		RoundRobinContinuityWindow: "3m", ReworkAuthorFirstWindow: "20m",
	}
	if c.ContributorRoundRobinEnabled() {
		t.Fatal("an explicit false must switch the rotation off")
	}
	if got := c.EffectiveRoundRobinTurnPassAfter(); got != 45*time.Second {
		t.Fatalf("round_robin_turn_pass_after = %s, want 45s", got)
	}
	if got := c.EffectiveRoundRobinContinuityWindow(); got != 3*time.Minute {
		t.Fatalf("round_robin_continuity_window = %s, want its own 3m, not rework_author_first_window", got)
	}
	// Unset, the continuity window follows rework_author_first_window.
	c.RoundRobinContinuityWindow = ""
	if got := c.EffectiveRoundRobinContinuityWindow(); got != 20*time.Minute {
		t.Fatalf("round_robin_continuity_window = %s, want rework_author_first_window's 20m", got)
	}
	// A bound below the floor is raised to it; an unreadable one is the default.
	low := ContributeConfig{RoundRobinTurnPassAfter: "1s"}
	if got := low.EffectiveRoundRobinTurnPassAfter(); got != MinRoundRobinTurnPassAfter {
		t.Fatalf("round_robin_turn_pass_after = %s, want the floor %s", got, MinRoundRobinTurnPassAfter)
	}
	bad := ContributeConfig{RoundRobinTurnPassAfter: "soon", RoundRobinContinuityWindow: "-1m"}
	if bad.EffectiveRoundRobinTurnPassAfter() != DefaultRoundRobinTurnPassAfter || bad.EffectiveRoundRobinContinuityWindow() != DefaultReworkAuthorFirstWindow {
		t.Fatalf("bad values did not fall back to the defaults: %+v", bad)
	}
}
