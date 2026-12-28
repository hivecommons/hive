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
	type run struct {
		connID string
		row    FrontendClankerAgent
	}
	var runs []run
	h.mu.RLock()
	for id, c := range h.connections {
		if c == nil {
			continue
		}
		c.mu.Lock()
		role := normalizeAgentRole(c.role)
		fresh := now.Sub(c.lastPong) <= wsHeartbeatTimeout
		login := ""
		contributorID := ""
		if c.profile != nil {
			login = strings.TrimSpace(c.profile.GitHubUsername)
			contributorID = strings.TrimSpace(c.profile.ContributorID)
		}
		items := relayClankerItemsLocked(c)
		row := FrontendClankerAgent{
			Login:         login,
			Since:         clankerRosterTime(c.connectedAt),
			ContributorID: contributorID,
			Transport:     ClankerTransportRelay,
			Items:         items,
			LastSeen:      clankerRosterTime(c.lastPong),
			State:         clankerRelayRowState(items, !c.modelPendingSince.IsZero()),
			CLIBackend:    strings.TrimSpace(c.cliBackend),
			RelayVersion:  strings.TrimSpace(c.relayVersion),
		}
		c.mu.Unlock()
		if role != "" || !fresh || login == "" {
			continue
		}
		runs = append(runs, run{connID: id, row: row})
	}
	h.mu.RUnlock()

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

// clankerTaskRosterAgents is the live task-driven list every surface serves
// (the roster endpoint, the status payload, the fast agent-status frame), so
// they can not disagree about a row.
func (s *Server) clankerTaskRosterAgents(now time.Time) []FrontendClankerAgent {
	if s == nil {
		return nil
	}
	return s.contributeHub.ClankerTaskAgents(now)
}
