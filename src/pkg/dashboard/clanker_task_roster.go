package dashboard

// Clankers with tasks (hivecommons/hive#27652).
//
// A contributor relay that connects WITHOUT declaring a role is task-driven:
// it takes whatever task the hive offers it. RoleBreakdown counts such
// connections under "task-driven", but "All agents" listed only connections
// that hold a role (clankerAgentRuns skips an empty role), so a session that
// held a task and did real work had no row anywhere in the left menu.
//
// ClankerTaskAgents is the list of those sessions, shaped like the role rows
// so the menu draws both with the same row: who, which instance, what it
// holds now and since when, its state word and when it was last heard from.
// It reads the hub's connections and nothing else: no status lock, no forge
// call, no ledger. A role-less connection holds no lane claim (a lane claim
// names a role), so the hub's own dispatch record is the whole truth about
// what it holds.

import (
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/collect"
)

// ClankerTaskDrivenRole is the name RoleBreakdown counts role-less
// connections under. A row of ClankerTaskAgents carries an EMPTY role, which
// is what the connection declared; this word is for counts and labels only.
const ClankerTaskDrivenRole = "task-driven"

// ClankerTaskAgents reports the live task-driven Clanker sessions: every
// connection that declared no role, is signed in with a GitHub login and
// whose heartbeat is fresh (the same wsHeartbeatTimeout rule the role rows
// use, so the two lists share one definition of "live"). One row per
// connection, ordered by login and then by connection time, with a one-based
// instance ordinal per login.
func (h *ContributeWSHub) ClankerTaskAgents(now time.Time) []FrontendClankerAgent {
	if h == nil {
		return nil
	}
	var runs []clankerTaskRun
	h.mu.RLock()
	for id, c := range h.connections {
		if c == nil {
			continue
		}
		c.mu.Lock()
		row, listed := clankerTaskRowLocked(c, now)
		c.mu.Unlock()
		if listed {
			runs = append(runs, clankerTaskRun{connID: id, row: row})
		}
	}
	h.mu.RUnlock()
	return clankerTaskRowsOrdered(runs)
}

// clankerTaskRun is one task-driven connection on its way into the list.
type clankerTaskRun struct {
	connID string
	row    FrontendClankerAgent
}

// clankerTaskRowLocked builds the task-driven row of one connection and
// reports whether the connection belongs in the list: it declared no role,
// is signed in and its heartbeat is fresh. The caller holds c.mu. It is the
// one definition of a task-driven row, shared by ClankerTaskAgents and by
// the single pass that reads both lists (clankerRosterRuns).
func clankerTaskRowLocked(c *ContributorConnection, now time.Time) (FrontendClankerAgent, bool) {
	role := normalizeAgentRole(c.role)
	fresh := now.Sub(c.lastPong) <= wsHeartbeatTimeout
	login := ""
	contributorID := ""
	if c.profile != nil {
		login = strings.TrimSpace(c.profile.GitHubUsername)
		contributorID = strings.TrimSpace(c.profile.ContributorID)
	}
	if role != "" || !fresh || login == "" {
		return FrontendClankerAgent{}, false
	}
	items := relayClankerItemsLocked(c)
	return FrontendClankerAgent{
		Login:         login,
		Since:         clankerRosterTime(c.connectedAt),
		ContributorID: contributorID,
		Transport:     ClankerTransportRelay,
		Items:         items,
		LastSeen:      clankerRosterTime(c.lastPong),
		State:         clankerRelayRowState(items, !c.modelPendingSince.IsZero()),
		CLIBackend:    strings.TrimSpace(c.cliBackend),
		RelayVersion:  strings.TrimSpace(c.relayVersion),
	}, true
}

// clankerTaskRowsOrdered puts the collected task-driven rows in their served
// order and numbers each person's sessions.
func clankerTaskRowsOrdered(runs []clankerTaskRun) []FrontendClankerAgent {
	// Deterministic order, including between two sessions of one person: the
	// ordinal below must not shuffle between polls.
	sort.Slice(runs, func(i, j int) bool {
		a, b := runs[i].row, runs[j].row
		if !strings.EqualFold(a.Login, b.Login) {
			return strings.ToLower(a.Login) < strings.ToLower(b.Login)
		}
		if a.Since != b.Since {
			return a.Since < b.Since
		}
		if a.ContributorID != b.ContributorID {
			return a.ContributorID < b.ContributorID
		}
		return runs[i].connID < runs[j].connID
	})
	out := make([]FrontendClankerAgent, 0, len(runs))
	ordinals := make(map[string]int, len(runs))
	for _, r := range runs {
		// Like a role row's id, the ordinal is recomputed on every read and
		// renumbers when an earlier sibling leaves: a display label.
		group := strings.ToLower(r.row.Login)
		ordinals[group]++
		r.row.InstanceID = clankerInstanceID(r.row.ContributorID, r.row.Login, ordinals[group])
		out = append(out, r.row)
	}
	return out
}

// clankerTaskRosterAgents is the live task-driven list by itself. The
// surfaces that serve it beside the role rows (the roster endpoint, the
// status payload, the fast agent-status frame) read both from
// clankerRosterBoth, one pass over the connections, so a connection that
// declares or drops a role between two reads can not be in both lists or in
// neither.
func (s *Server) clankerTaskRosterAgents(now time.Time) []FrontendClankerAgent {
	if s == nil {
		return nil
	}
	return s.contributeHub.ClankerTaskAgents(now)
}

// clankerRosterBoth is the live roster in one read of the hub: the role rows
// exactly as clankerRosterAgents serves them, and the task-driven rows
// exactly as clankerTaskRosterAgents serves them, both taken from the same
// pass over the connections under one acquisition of the hub lock. Every read
// offers the rows to the scale history, which keeps about one a minute; the
// agent-status tick reads them with nobody watching.
func (s *Server) clankerRosterBoth(now time.Time) (agents, taskAgents []FrontendClankerAgent) {
	if s == nil {
		return nil, nil
	}
	agents, taskAgents = s.contributeHub.ClankerAgentsAndTasks(now)
	agents = s.clankerReconciledRows(agents, now)
	s.flow.agentScale.Observe(now, agentScaleRows(agents, taskAgents))
	return agents, taskAgents
}

// agentScaleRows is the live roster as the scale history samples it. A worker
// is busy unless it is idle or still connecting.
func agentScaleRows(lists ...[]FrontendClankerAgent) []collect.AgentScaleRow {
	var rows []collect.AgentScaleRow
	for _, list := range lists {
		for _, a := range list {
			busy := a.State != "" && a.State != clankerStateIdle && a.State != clankerStateConnecting
			rows = append(rows, collect.AgentScaleRow{Role: a.Role, Login: a.Login, Busy: busy})
		}
	}
	return rows
}
