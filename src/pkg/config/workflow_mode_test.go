package config

import (
	"testing"
	"time"
)

func TestEffectiveWorkflowMode(t *testing.T) {
	for in, want := range map[string]string{
		"": WorkflowModeDetailed, "detailed": WorkflowModeDetailed, "nonsense": WorkflowModeDetailed,
		"simple": WorkflowModeSimple, " Simple ": WorkflowModeSimple,
	} {
		if got := (HubConfig{WorkflowMode: in}).EffectiveWorkflowMode(); got != want {
			t.Errorf("EffectiveWorkflowMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOfferView(t *testing.T) {
	cfg := &Config{}
	if cfg.OfferView() != cfg {
		t.Fatal("detailed mode must read the config itself")
	}
	cfg.Hub.WorkflowMode = WorkflowModeSimple
	takeover := false
	cfg.Contribute.ReworkTakeover = &takeover
	view := cfg.OfferView()
	if view.Contribute.ContributorRoundRobinEnabled() || view.AutoMerge.PROverlap.OutsideTrainsFirstEnabled() {
		t.Error("simple mode must switch the round-robin and the merge train front wait off")
	}
	if !view.Contribute.ReworkTakeoverEnabled() || !view.Contribute.HiveAuthoredReworkEnabled() {
		t.Error("simple mode must offer every pull request's rework to any worker")
	}
	if cfg.Contribute.ReworkTakeoverEnabled() || !cfg.Contribute.ContributorRoundRobinEnabled() {
		t.Error("the view must not change the stored settings")
	}
	if (*Config)(nil).OfferView() != nil {
		t.Error("a nil config has no view")
	}
}

// hivecommons/hive#27036: the dashboard reads the offer view on the
// stall-fallback goroutine while a repo pause is written on another. Run under
// -race, the copy must not race the pause write.
func TestOfferViewDoesNotRaceARepoPause(t *testing.T) {
	cfg := newPauseTestConfig(t, "console")
	cfg.Hub.WorkflowMode = WorkflowModeSimple
	// A config from Load already carries its disk state; a hand-built one
	// gets it lazily on the first save, when recordLayerSum assigns c.disk
	// under saveMu while OfferView copies the struct under repoPauseMu.
	// Persist once up front so the pause writes under test never touch the
	// field (#27072).
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			_ = cfg.OfferView()
		}
	}()
	for i := 0; i < 10; i++ {
		if _, err := cfg.SetRepoPausedAndSave("console", i%2 == 0, "alice", "freeze"); err != nil {
			t.Fatalf("SetRepoPausedAndSave: %v", err)
		}
	}
	<-done
}

func TestSimpleParkedFixEnabled(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		mode string
		set  *bool
		want bool
	}{
		{WorkflowModeSimple, nil, DefaultSimpleParkedFix},
		{WorkflowModeSimple, &on, true},
		{WorkflowModeSimple, &off, false},
		{WorkflowModeDetailed, nil, false},
		{WorkflowModeDetailed, &on, false},
	} {
		if got := (HubConfig{WorkflowMode: tc.mode, SimpleParkedFix: tc.set}).SimpleParkedFixEnabled(); got != tc.want {
			t.Errorf("mode %q set %v = %v, want %v", tc.mode, tc.set, got, tc.want)
		}
	}
}

// hivecommons/hive#28269: unset is one immediate offer, and a negative value
// switches the retries off.
func TestEffectivePRTakeoverLimit(t *testing.T) {
	limit := func(n int) *int { return &n }
	for _, tc := range []struct {
		in   *int
		want int
		on   bool
	}{{nil, 1, true}, {limit(0), 0, true}, {limit(3), 3, true}, {limit(-1), 0, false}} {
		if got, on := (HubConfig{PRTakeoverLimit: tc.in}).EffectivePRTakeoverLimit(); got != tc.want || on != tc.on {
			t.Errorf("EffectivePRTakeoverLimit(%v) = %d, %v; want %d, %v", tc.in, got, on, tc.want, tc.on)
		}
	}
}

func TestPRRetryPauseGrowsToItsCap(t *testing.T) {
	for round, want := range map[int]time.Duration{1: time.Hour, 2: 2 * time.Hour, 3: 4 * time.Hour, 4: 6 * time.Hour, 50: 6 * time.Hour} {
		if got := (HubConfig{}).PRRetryPause(round); got != want {
			t.Errorf("pause before round %d = %s, want %s", round, got, want)
		}
	}
	if got := (HubConfig{PRRetryPauseMax: "30m"}).PRRetryPause(1); got != 30*time.Minute {
		t.Errorf("pause under a shorter cap = %s, want the cap", got)
	}
}

// hivecommons/hive#28951: both waits are on by default, and one switch turns
// each off.
func TestPRCopyAndStuckWaits(t *testing.T) {
	never := -1
	for _, tc := range []struct {
		name            string
		in              HubConfig
		copyAt, stuckAt time.Duration
		copies, stuck   bool
	}{
		{"unset", HubConfig{}, 30 * time.Minute, time.Hour, true, true},
		{"set", HubConfig{PRCopyAfter: "5m", PRStuckAfter: "2h"}, 5 * time.Minute, 2 * time.Hour, true, true},
		{"copies off", HubConfig{PRCopyAfter: " Off "}, 0, 0, false, false},
		{"no stuck limit", HubConfig{PRStuckAfter: "off"}, 30 * time.Minute, 0, true, false},
		{"every takeover off", HubConfig{PRTakeoverLimit: &never}, 0, 0, false, false},
	} {
		if got, on := tc.in.PRCopyAfterWait(); got != tc.copyAt || on != tc.copies {
			t.Errorf("%s: PRCopyAfterWait = %s, %v", tc.name, got, on)
		}
		if got, on := tc.in.PRStuckAfterWait(); got != tc.stuckAt || on != tc.stuck {
			t.Errorf("%s: PRStuckAfterWait = %s, %v", tc.name, got, on)
		}
	}
}

func TestEffectiveBlockedRecheck(t *testing.T) {
	for in, want := range map[string]time.Duration{"": DefaultBlockedRecheck, "24h": 24 * time.Hour, " Off ": 0, "soon": DefaultBlockedRecheck} {
		if got := (HubConfig{BlockedRecheck: in}).EffectiveBlockedRecheck(); got != want {
			t.Errorf("blocked_recheck %q = %s, want %s", in, got, want)
		}
	}
}
