package config

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// TestPREventsDefaults pins the off-by-default PR notice settings (#25215).
func TestPREventsDefaults(t *testing.T) {
	var c Config
	c.applyDefaults()
	pe := c.Notifications.PREvents

	if pe.Enabled {
		t.Fatal("notifications.pr_events must default to disabled")
	}
	if pe.SettleWindow != DefaultPREventsSettleWindow || pe.EffectiveSettleWindow() != 5*time.Minute {
		t.Errorf("settle window = %s effective %s, want 5m", pe.SettleWindow, pe.EffectiveSettleWindow())
	}
	if pe.BurstThreshold != DefaultPREventsBurstThreshold || pe.EffectiveBurstThreshold() != 5 {
		t.Errorf("burst threshold = %d effective %d, want 5", pe.BurstThreshold, pe.EffectiveBurstThreshold())
	}
	if pe.BurstPeriod != DefaultPREventsBurstPeriod || pe.EffectiveBurstPeriod() != 2*time.Minute {
		t.Errorf("burst period = %s effective %s, want 2m", pe.BurstPeriod, pe.EffectiveBurstPeriod())
	}
	if len(pe.AllowedChannels) != 0 {
		t.Errorf("allowed channels = %v, want empty", pe.AllowedChannels)
	}
}

// TestPREventsEffectiveHonoursExplicitValues proves an operator's settings win
// over the defaults, including the negative values that disable a wait.
func TestPREventsEffectiveHonoursExplicitValues(t *testing.T) {
	pe := PREventsConfig{
		SettleWindow:   -time.Second,
		BurstThreshold: -1,
		BurstPeriod:    10 * time.Minute,
	}
	if got := pe.EffectiveSettleWindow(); got != -time.Second {
		t.Errorf("settle window = %s, want the explicit negative value", got)
	}
	if got := pe.EffectiveBurstThreshold(); got != -1 {
		t.Errorf("burst threshold = %d, want the explicit negative value", got)
	}
	if got := pe.EffectiveBurstPeriod(); got != 10*time.Minute {
		t.Errorf("burst period = %s, want 10m", got)
	}
}

// TestPREventsConfigDecodes checks the YAML shape the docs promise.
func TestPREventsConfigDecodes(t *testing.T) {
	src := `
notifications:
  pr_events:
    enabled: true
    settle_window: 3m
    burst_threshold: 8
    burst_period: 90s
    allowed_channels: [ntfy, slack]
`
	var c Config
	if err := yaml.Unmarshal([]byte(src), &c); err != nil {
		t.Fatalf("decode: %v", err)
	}
	pe := c.Notifications.PREvents
	if !pe.Enabled {
		t.Error("enabled did not decode")
	}
	if pe.EffectiveSettleWindow() != 3*time.Minute {
		t.Errorf("settle window = %s, want 3m", pe.EffectiveSettleWindow())
	}
	if pe.EffectiveBurstThreshold() != 8 {
		t.Errorf("burst threshold = %d, want 8", pe.EffectiveBurstThreshold())
	}
	if pe.EffectiveBurstPeriod() != 90*time.Second {
		t.Errorf("burst period = %s, want 90s", pe.EffectiveBurstPeriod())
	}
	if len(pe.AllowedChannels) != 2 || pe.AllowedChannels[0] != NotifyChannelNtfy || pe.AllowedChannels[1] != NotifyChannelSlack {
		t.Errorf("allowed channels = %v", pe.AllowedChannels)
	}
}
