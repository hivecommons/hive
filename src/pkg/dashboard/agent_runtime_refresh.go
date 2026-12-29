package dashboard

import "time"

// BroadcastAgentRuntime publishes payload's runtime states only: what each
// agent the served status lists is doing now. Which agents are listed and how
// they are configured stay as last published, because payload was built from a
// copy of the config that a save made since may have outdated
// (hivecommons/hive#27873). immediate sends the frame even right after a full
// status frame.
func (s *Server) BroadcastAgentRuntime(payload *AgentStatusPayload, immediate bool) {
	if payload == nil || !s.mergeAgentRuntime(payload) {
		return
	}
	now := time.Now()
	payload.ClankerAgents, payload.ClankerTaskAgents = s.clankerRosterBoth(now)
	payload.UnregisteredClankerRoles = s.unregisteredClankerRoles(now)
	payload.ClankerRoleCadences = s.clankerRoleCadences(payload.ClankerAgents, now)
	payload.Doctors = s.contributeHub.ClankerDoctors(now)
	if immediate {
		s.sendAgentStatusNow(payload)
		return
	}
	s.sendAgentStatus(payload)
}

// mergeAgentRuntime copies payload's runtime fields onto the agents the served
// status lists, publishes the result (copy-on-write, as RefreshAgentSnapshot)
// and leaves payload carrying the merged rows. It reports false when no status
// is served yet.
func (s *Server) mergeAgentRuntime(payload *AgentStatusPayload) bool {
	fresh := make(map[string]*FrontendAgent, len(payload.Agents))
	for i := range payload.Agents {
		fresh[payload.Agents[i].Name] = &payload.Agents[i]
	}
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if s.status == nil {
		return false
	}
	merged := append([]FrontendAgent(nil), s.status.Agents...)
	for i := range merged {
		if from := fresh[merged[i].Name]; from != nil {
			copyAgentRuntime(&merged[i], from)
		}
	}
	patched := *s.status
	patched.Agents = merged
	s.status = &patched
	payload.Agents = merged
	payload.HiddenAgents = patched.HiddenAgents
	payload.ConfiguredAgents = patched.ConfiguredAgents
	return true
}

// copyAgentRuntime copies the fields the agent manager reports, not the ones
// read from the config.
func copyAgentRuntime(to, from *FrontendAgent) {
	to.State, to.Starting = from.State, from.Starting
	to.Busy, to.BusySince, to.AwaitingCI, to.CodeWork = from.Busy, from.BusySince, from.AwaitingCI, from.CodeWork
	to.Paused, to.PausedAt, to.PausedReason = from.Paused, from.PausedAt, from.PausedReason
	to.PausedTrigger, to.PausedBy = from.PausedTrigger, from.PausedBy
	to.OperatorStopped, to.NeedsLogin, to.LoginURL = from.OperatorStopped, from.NeedsLogin, from.LoginURL
	to.LastKick, to.LastKickAt = from.LastKick, from.LastKickAt
	to.LastTranscriptActivity = from.LastTranscriptActivity
	to.Condition, to.ConditionMessage = from.Condition, from.ConditionMessage
	to.LiveSummary, to.DetailSummary = from.LiveSummary, from.DetailSummary
	to.Restarts, to.LastError = from.Restarts, from.LastError
	to.SessionAge, to.SessionRssMb = from.SessionAge, from.SessionRssMb
}
