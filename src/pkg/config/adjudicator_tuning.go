package config

import (
	"fmt"
	"slices"
	"strings"
)

// The adjudicator's self-tuning switch, hub.adjudicator_self_tuning, owns this
// file the way max_agent_replicas owns agent_replica_cap.go: the field stays
// on HubConfig beside the shadow switch it kneels behind (AdjudicatorShadow,
// hub_config.go), and the switch's accepted values live here, split out of
// hub_config.go for the .go-file-size ratchet (hivecommons/hive#29460). The
// resolver is AdjudicatorSelfTuningMode in adjudicator_self_tuning.go, which
// landed first for the standing-rules layer (hivecommons/hive#28824); the
// threshold-tuning layer (hivecommons/hive#28821) reads the same switch.

// AdjudicatorTuningModes lists the accepted values of
// hub.adjudicator_self_tuning, in order, built straight from the
// AdjudicatorSelfTuning* constants the resolver reads
// (adjudicator_self_tuning.go) so the list and the resolver cannot drift
// apart: a mode one names the other names too. hub.adjudicator_self_tuning
// with a value outside this list fails the load
// (HubConfig.ValidateAdjudicatorSelfTuning below); an unset value resolves to
// observe.
var AdjudicatorTuningModes = []string{AdjudicatorSelfTuningOff, AdjudicatorSelfTuningObserve, AdjudicatorSelfTuningOn}

// ValidateAdjudicatorSelfTuning is the switch's strict check: a written value
// outside AdjudicatorTuningModes is a config error, not a silent fall-back to
// observe. Config.ValidateWithOptions calls it at load, so a misspelled
// hub.adjudicator_self_tuning in hive.yaml fails the load, and
// ValidateHubSettings calls the same method for the dashboard's save; the
// resolver's observe default then covers only a value nothing ever validated.
func (h HubConfig) ValidateAdjudicatorSelfTuning() error {
	if v := strings.ToLower(strings.TrimSpace(h.AdjudicatorSelfTuning)); v != "" && !slices.Contains(AdjudicatorTuningModes, v) {
		return fmt.Errorf("hub.adjudicator_self_tuning must be one of %s", strings.Join(AdjudicatorTuningModes, ", "))
	}
	return nil
}
