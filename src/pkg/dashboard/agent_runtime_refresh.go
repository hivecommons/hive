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

// copyAgentRuntime copies the fields the agent manager and the governor report
// onto the served row, leaving the fields read from the config as last served:
// the runtime payload is built from the config copy published for the sweeps,
// which a save made since can have outdated (hivecommons/hive#27873).
//
// The fresh row is taken WHOLE and the config fields are put back, so the list
// below only has to name the config side of the boundary: a runtime field
// added to FrontendAgent is merged without this function learning it, and only
// a config field can silently freeze the other way. TestCopyAgentRuntimeBoundary
// walks every field of the struct and fails while one is unclassified, so
// neither side drifts.
func copyAgentRuntime(to, from *FrontendAgent) {
	kept := *to
	*to = *from
	// Identity of the served row: the rows were paired by name.
	to.Name, to.ID, to.Session = kept.Name, kept.ID, kept.Session
	// How the agent is configured. status_builder reads these from the config
	// (the agent entry, the cadence maps, the mode, the sandbox and pack
	// settings), so the served value — built from the live config — wins over
	// the payload's sweep copy.
	to.DisplayName, to.Description, to.Role = kept.DisplayName, kept.Description, kept.Role
	to.SortOrder, to.Emoji, to.Color, to.BeadRole = kept.SortOrder, kept.Emoji, kept.Color, kept.BeadRole
	to.Effect, to.Managed = kept.Effect, kept.Managed
	to.ReplicaBase, to.ReplicaIndex, to.ReplicaCount = kept.ReplicaBase, kept.ReplicaIndex, kept.ReplicaCount
	to.Enabled, to.OnDemand = kept.Enabled, kept.OnDemand
	to.OffByCadence, to.NoCadence = kept.OffByCadence, kept.NoCadence
	to.UnscheduledInMode, to.CadenceModes = kept.UnscheduledInMode, kept.CadenceModes
	to.CLI, to.Model = kept.CLI, kept.Model
	to.ModelOwner, to.BackendOwner, to.ReasoningEffort = kept.ModelOwner, kept.BackendOwner, kept.ReasoningEffort
	to.Cadence = kept.Cadence
	to.PinnedCli, to.PinnedModel, to.PinnedBoth, to.Pinned = kept.PinnedCli, kept.PinnedModel, kept.PinnedBoth, kept.Pinned
	to.Mode, to.ModeEmoji, to.DefaultMode, to.IsCustomMode = kept.Mode, kept.ModeEmoji, kept.DefaultMode, kept.IsCustomMode
	to.NeedsRestart = kept.NeedsRestart
	to.StatsConfig = kept.StatsConfig
	to.Sandboxed, to.SandboxRuntime, to.SandboxWarnings = kept.Sandboxed, kept.SandboxRuntime, kept.SandboxWarnings
	// The drain stamping reads the hold the config carries, like the cadence
	// above it (hivecommons/hive#26131).
	to.PauseSource, to.PauseUntil = kept.PauseSource, kept.PauseUntil
	// The governor's echo of the configured backend and model, kept in step
	// with CLI and Model above.
	to.GovBackend, to.GovModel, to.GovCostWeight = kept.GovBackend, kept.GovModel, kept.GovCostWeight
}
