package config

import "strings"

// The values of hub.adjudicator_self_tuning.
const (
	// AdjudicatorSelfTuningOff: no self-tuning runs at all. Nothing is
	// scanned, logged or proposed.
	AdjudicatorSelfTuningOff = "off"
	// AdjudicatorSelfTuningObserve: the bounds are scanned and what would
	// be proposed is logged and listed, but nothing is proposed and no
	// rule changes state. The default.
	AdjudicatorSelfTuningObserve = "observe"
	// AdjudicatorSelfTuningOn: a proposal that meets the bounds is created
	// for the owner to accept or decline. The hive still never adopts a
	// rule by itself.
	AdjudicatorSelfTuningOn = "on"
)

// AdjudicatorSelfTuningMode is the effective hub.adjudicator_self_tuning
// (hivecommons/hive#28824). Unset, it observes: for the first deploy an
// operator reads what the bounds would propose (the standing-rules page lists
// the candidates) before turning it on. A misspelled value fails the load
// (ValidateAdjudicatorSelfTuning), so the fall-back here covers only a value
// nothing ever validated.
func (c HubConfig) AdjudicatorSelfTuningMode() string {
	switch mode := strings.ToLower(strings.TrimSpace(c.AdjudicatorSelfTuning)); mode {
	case AdjudicatorSelfTuningOff, AdjudicatorSelfTuningOn:
		return mode
	}
	return AdjudicatorSelfTuningObserve
}

// AdjudicatorShadow reports whether the adjudicator's recommendations are only
// watched. Anything but an explicit false is on.
func (h HubConfig) AdjudicatorShadow() bool {
	return h.AdjudicatorShadowMode == nil || *h.AdjudicatorShadowMode
}
