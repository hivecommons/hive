package config

import "testing"

func TestEffectiveQueueAwareBaseSync(t *testing.T) {
	for in, want := range map[string]string{
		"":          QueueAwareBaseSyncShadow,
		"shadow":    QueueAwareBaseSyncShadow,
		" OFF ":     QueueAwareBaseSyncOff,
		"enforce":   QueueAwareBaseSyncEnforce,
		"something": QueueAwareBaseSyncShadow,
	} {
		if got := (AutoMergeConfig{QueueAwareBaseSync: in}).EffectiveQueueAwareBaseSync(); got != want {
			t.Errorf("EffectiveQueueAwareBaseSync(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateQueueAwareBaseSync(t *testing.T) {
	for _, ok := range []string{"", "off", "shadow", "Enforce"} {
		if err := (AutoMergeConfig{QueueAwareBaseSync: ok}).ValidateQueueAwareBaseSync(); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	if err := (AutoMergeConfig{QueueAwareBaseSync: "always"}).ValidateQueueAwareBaseSync(); err == nil {
		t.Error("unknown mode accepted")
	}
}
