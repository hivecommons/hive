package config

// RotationFallbackTarget is one rung of governor.rotation.fallback_ladder.
type RotationFallbackTarget struct {
	Backend string `yaml:"backend" json:"backend"`
	// Model is the model to run on Backend; empty clears the agent's model
	// override so its configured model applies.
	Model string `yaml:"model,omitempty" json:"model,omitempty"`
}

// AuthFailoverConfig is the operator policy for temporarily running a role on
// an approved alternate backend while its configured provider awaits a human
// login (#21110). Disabled by default; configuring several providers never
// enables it. Only routes listed per agent here are ever eligible.
type AuthFailoverConfig struct {
	// Enabled turns auth-triggered failover on. Default false, opt-in.
	Enabled bool `yaml:"enabled" json:"enabled"`
	// GraceS is how long (seconds) a confirmed login-required state must
	// persist before a role may fail over. Default 600.
	GraceS int `yaml:"grace_s,omitempty" json:"grace_s,omitempty"`
	// RecoveryCooldownS is the minimum time (seconds) between a failover and
	// the return to the configured backend, and between successive switches,
	// to prevent flapping. Default 1800.
	RecoveryCooldownS int `yaml:"recovery_cooldown_s,omitempty" json:"recovery_cooldown_s,omitempty"`
	// Agents maps agent name to its operator-approved fallback routes, in
	// preference order. An agent with no entry never fails over.
	Agents map[string][]AuthFailoverRoute `yaml:"agents,omitempty" json:"agents,omitempty"`
}

// AuthFailoverRoute is one operator-approved fallback backend/model pair.
type AuthFailoverRoute struct {
	Backend string `yaml:"backend" json:"backend"`
	// Model is the model to run on Backend; empty keeps the backend default.
	Model string `yaml:"model,omitempty" json:"model,omitempty"`
}
