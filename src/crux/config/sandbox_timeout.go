package config

import "fmt"

const (
	// DefaultSandboxTimeoutS is the agent run timeout when neither the agent
	// nor the hive configures agent_sandbox.timeout_s: 45 minutes. It is the
	// number an operator sees in a "sandbox kick timed out after 45m0s"
	// record, and the reason a long dependency-lock run is cut short.
	DefaultSandboxTimeoutS = 45 * 60
	// MinSandboxTimeoutS is the shortest accepted explicit run timeout. Below
	// a minute almost every kick times out before workspace setup finishes.
	MinSandboxTimeoutS = 60
	// MaxSandboxTimeoutS caps the run timeout at six hours. Beyond that a run
	// outlives the sane duration of a Job and ties up a slot nearly a whole
	// working day; a job that long belongs in smaller kicks.
	MaxSandboxTimeoutS = 6 * 60 * 60
	// AgentSandboxTimeoutEnv overrides the DEFAULT run timeout (seconds) when
	// neither the agent nor hive.yaml sets agent_sandbox.timeout_s. An
	// explicit config value always wins; the env var only moves the default.
	AgentSandboxTimeoutEnv = "HIVE_SANDBOX_TIMEOUT_S"
)

// ValidateSandboxTimeoutS rejects an explicit run timeout outside the
// supported bounds. Zero is valid and means "use the default".
func ValidateSandboxTimeoutS(seconds int) error {
	switch {
	case seconds == 0:
		return nil
	case seconds < MinSandboxTimeoutS:
		return fmt.Errorf("timeout_s must be 0 (default) or at least %d seconds, got %d", MinSandboxTimeoutS, seconds)
	case seconds > MaxSandboxTimeoutS:
		return fmt.Errorf("timeout_s must be at most %d seconds (6 hours), got %d", MaxSandboxTimeoutS, seconds)
	}
	return nil
}
