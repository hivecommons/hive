package config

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
