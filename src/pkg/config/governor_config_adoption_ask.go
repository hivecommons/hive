package config

import (
	"strings"
	"time"
)

// AdoptionAskWaitForever is EffectiveAskWait's value for ask_wait "0".
const AdoptionAskWaitForever time.Duration = -1

// EffectiveAskWait parses AskWait: 0 means the author's own waits,
// AdoptionAskWaitForever means no deadline while the relay is connected.
func (c StageAdoptionConfig) EffectiveAskWait() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(c.AskWait))
	switch {
	case err != nil || d < 0:
		return 0
	case d == 0:
		return AdoptionAskWaitForever
	}
	return d
}

// AdoptionAskIdleOff is EffectiveAskIdle's value for ask_idle "0".
const AdoptionAskIdleOff time.Duration = -1

// EffectiveAskIdle parses AskIdle: 0 means contributor_grace_online,
// AdoptionAskIdleOff means no bound while the relay is connected.
func (c StageAdoptionConfig) EffectiveAskIdle() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(c.AskIdle))
	switch {
	case err != nil || d < 0:
		return 0
	case d == 0:
		return AdoptionAskIdleOff
	}
	return d
}
