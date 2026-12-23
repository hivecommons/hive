package governor

// AgentPausedByMode is replaced by the real read in the fix commit.
func (g *Governor) AgentPausedByMode(agentName string) bool {
	return false
}
