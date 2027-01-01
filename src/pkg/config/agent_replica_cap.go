package config

import "fmt"

// MaxAgentReplicasCap returns the fleet-wide ceiling on any one agent's
// replicas: the configured max_agent_replicas, or DefaultMaxAgentReplicas
// when it is unset (zero) or non-positive. Nil-safe, so a nil config keeps
// the default. The cluster autoscales nodes; this cap is the operator's
// loop-protection choice for how far one lane may fan out, and every
// replica-count surface (agent validation, review heads, the autoscale
// bands, the dashboard and admin MCP bounds) resolves through here.
func (c *Config) MaxAgentReplicasCap() int {
	if c == nil || c.MaxAgentReplicas <= 0 {
		return DefaultMaxAgentReplicas
	}
	return c.MaxAgentReplicas
}

// StampReplicaCaps writes the resolved fleet replica cap into both autoscale
// bands so their Effective*/Clamp/Validate methods enforce the configured
// max_agent_replicas instead of the default. Load stamps them
// (applyDefaults); validation and ExpandAgentReplicas re-stamp, and the
// dashboard's staged scanner edit stamps before copying the band, so a
// Config built or mutated by hand resolves the same cap a loaded one does.
// Idempotent. The stamped field is unexported and off the wire
// (yaml:"-", json:"-"), so saves stay byte-identical.
func (c *Config) StampReplicaCaps() {
	if c == nil {
		return
	}
	replicaCap := c.MaxAgentReplicasCap()
	c.Review.Reviewers.Autoscale.replicaCap = replicaCap
	c.Scanner.Autoscale.replicaCap = replicaCap
}

// validateMaxAgentReplicas is the load-time guard on the fleet replica cap:
// unset (zero) means the default cap; a negative value is a typo, not a
// choice, and is refused like the autoscale bands' own negative min/max.
// It also stamps the resolved cap into both bands before any band read in
// the validation pass below, so their Validate enforces the configured
// ceiling.
func (c *Config) validateMaxAgentReplicas() error {
	if c.MaxAgentReplicas < 0 {
		return fmt.Errorf("max_agent_replicas must not be negative")
	}
	c.StampReplicaCaps()
	return nil
}
