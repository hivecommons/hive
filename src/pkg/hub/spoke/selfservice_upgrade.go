package spoke

// SelfServiceUpgradeReport is owner-only build telemetry, not an upgrade
// instruction. An external schedule is controlled by the deployment host;
// the spoke cannot see its window or timezone.
type SelfServiceUpgradeReport struct {
	Runtime     string          `json:"runtime,omitempty"`
	Schedule    string          `json:"schedule,omitempty"`
	LastOutcome *UpgradeAttempt `json:"last_outcome,omitempty"`
}
