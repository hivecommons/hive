package github

// Hold sources name why a held issue or pull request is held. A hold can have
// several sources at once; the dashboard's your-turn decision maps the set to
// ownership (hivecommons/hive#11507).
const (
	HoldSourceLevelGate         = "level_gate"
	HoldSourceOutreach          = "outreach"
	HoldSourceSelfAuthorization = "self_authorization"
	HoldSourceReporterTrust     = "reporter_trust"
	HoldSourceSHAHold           = "sha_hold"
	HoldSourceHoldguard         = "holdguard"
	HoldSourceHumanMergePath    = "human_merge_path"
	HoldSourceStandbyDonation   = "standby_donation"
	HoldSourceDashboardPause    = "dashboard_pause"
	// HoldSourceBlockedWait is the hive's own hold for a wait a blocked
	// report named that no open item can settle: an owner's action, an
	// outside event, a date or a missing file (hivecommons/hive#29179). The
	// blocked sweep moves such a block onto the hold label and records this
	// source, so a held row says what it waits for instead of reading as a
	// person's own parking.
	HoldSourceBlockedWait = "blocked_wait"
	HoldSourcePerson      = "person"
	HoldSourceUnknown     = "unknown"
)

// HoldSources lists every valid hold source, in the order the spec names them.
var HoldSources = []string{
	HoldSourceLevelGate,
	HoldSourceOutreach,
	HoldSourceSelfAuthorization,
	HoldSourceReporterTrust,
	HoldSourceSHAHold,
	HoldSourceHoldguard,
	HoldSourceHumanMergePath,
	HoldSourceStandbyDonation,
	HoldSourceDashboardPause,
	HoldSourceBlockedWait,
	HoldSourcePerson,
	HoldSourceUnknown,
}
