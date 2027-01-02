package config

import (
	"strings"
	"time"
)

// The maintainer_policy: ask question's waits, governor.labels.stage.adoption
// (StageAdoptionConfig in governor_config.go): how long the hive waits for the
// owner's answer before it takes a maintainer's pull request over. ask_wait is
// the whole wait; ask_idle bounds the ask_wait "0" case whose author's relay is
// connected but idle.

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

// AdoptionAskIdleOff is EffectiveAskIdle's value for ask_idle "0": an
// ask_wait "0" question waits while the relay is connected however long it
// pushes and says nothing (the pre-hivecommons/hive#29407 behaviour).
const AdoptionAskIdleOff time.Duration = -1

// EffectiveAskIdle parses AskIdle: 0 means the online grace
// (contributor_grace_online) the author's own wait gives,
// AdoptionAskIdleOff means an ask_wait "0" question waits while the relay
// is connected however long it pushes and says nothing.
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
