package config

// The adjudicator's self-tuning switch, hub.adjudicator_self_tuning
// (hivecommons/hive#28821), owns this file the way max_agent_replicas owns
// agent_replica_cap.go: the field stays on HubConfig beside the shadow switch
// it kneels behind (AdjudicatorShadow, hub_config.go), and the switch's
// accepted values and resolver live here, split out of hub_config.go for the
// .go-file-size ratchet (hivecommons/hive#29460).

// Adjudicator self-tuning modes (hivecommons/hive#28821), the values of
// hub.adjudicator_self_tuning. They mirror adjudication's TuningOff,
// TuningObserve and TuningOn; the dashboard hands the resolved mode to the
// track record, which reads it with its own constants.
const (
	AdjudicatorTuningOff     = "off"
	AdjudicatorTuningObserve = "observe"
	AdjudicatorTuningOn      = "on"
)

// AdjudicatorTuningModes lists the accepted values of
// hub.adjudicator_self_tuning, in order.
var AdjudicatorTuningModes = []string{AdjudicatorTuningOff, AdjudicatorTuningObserve, AdjudicatorTuningOn}
