package main

import (
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/beads"
)

// supervisorFaultRefPrefix marks the advisory beads the eval cycle writes for
// supervisor faults (#20441). The external ref, not the title, is the identity:
// Upsert's title key keeps letters only, so "scanner-2 Ready=False" and
// "scanner-3 Ready=False" would land on one bead.
const supervisorFaultRefPrefix = "supervisor-fault:"

// supervisorFaultClearedReason is the close_reason of a fault bead the eval
// cycle closes because its fault cleared.
const supervisorFaultClearedReason = "auto-closed: supervisor fault cleared"

// supervisorFaultRef is the stable identity of one fault bead.
func supervisorFaultRef(f agentStatusFault) string {
	return supervisorFaultRefPrefix + f.Agent + ":" + f.Condition
}

// supervisorFaultSet compares the same fault identities as bead reconciliation,
// not the changing reason or diagnostic text attached to a fault.
func supervisorFaultSet(procs map[string]*crux.Process) map[string]struct{} {
	faults := buildAgentStatus(procs).Faults
	set := make(map[string]struct{}, len(faults))
	for _, fault := range faults {
		set[supervisorFaultRef(fault)] = struct{}{}
	}
	return set
}

// supervisorFaultTitle is the stable title of one fault bead,
// "<agent> <Condition>=False", the same line hive-status faults prints.
func supervisorFaultTitle(f agentStatusFault) string {
	return f.Agent + " " + f.Condition + "=False"
}

// supervisorBeadStoreName picks the agent whose bead store holds the
// supervisor's beads: the agent named supervisor, else the first agent (by
// name) with bead_role supervisor. It returns "" when there is none, or when
// that agent has no bead store.
func supervisorBeadStoreName(procs map[string]*crux.Process, stores map[string]*beads.Store) string {
	if s, ok := stores["supervisor"]; ok && s != nil {
		if _, known := procs["supervisor"]; known {
			return "supervisor"
		}
	}
	names := make([]string, 0, len(procs))
	for n, p := range procs {
		if p != nil && p.Config.GetBeadRole() == "supervisor" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		if s, ok := stores[n]; ok && s != nil {
			return n
		}
	}
	return ""
}

// syncSupervisorFaultBeads writes the supervisor's fault beads in code, so the
// supervisor model no longer has to copy hive-status faults into beads (stage
// 1 of #20438). Each fault buildAgentStatus reports gets one open advisory
// bead in the supervisor bead store, refreshed (LastSeenAt) on every cycle
// while it holds; a fault that clears closes its bead. A recurrence after the
// close opens a fresh bead. With no supervisor or no supervisor store it does
// nothing.
func syncSupervisorFaultBeads(procs map[string]*crux.Process, stores map[string]*beads.Store, now time.Time, logger *slog.Logger) {
	name := supervisorBeadStoreName(procs, stores)
	if name == "" {
		return
	}
	store := stores[name]

	// Copy out the open fault beads under the store's read lock.
	open := map[string]string{} // external ref -> bead ID
	store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
		if b.Type != beads.TypeAdvisory || !strings.HasPrefix(b.ExternalRef, supervisorFaultRefPrefix) {
			return
		}
		if b.Status == beads.StatusClosed || b.Status == beads.StatusDone {
			return
		}
		open[b.ExternalRef] = b.ID
	})

	current := map[string]bool{}
	for _, f := range buildAgentStatus(procs).Faults {
		ref := supervisorFaultRef(f)
		if current[ref] {
			continue
		}
		current[ref] = true
		if id, ok := open[ref]; ok {
			if err := store.SetLastSeenAt(id, now); err != nil && logger != nil {
				logger.Warn("supervisor fault bead: refresh failed", "bead", id, "fault", ref, "error", err)
			}
			continue
		}
		b, err := store.Create(supervisorFaultTitle(f), beads.TypeAdvisory, beads.PriorityHigh, name, ref)
		if err != nil {
			if logger != nil {
				logger.Warn("supervisor fault bead: create failed", "fault", ref, "error", err)
			}
			continue
		}
		if err := store.MarkHiveFiled(b.ID); err != nil && logger != nil {
			logger.Warn("supervisor fault bead: provenance stamp failed", "bead", b.ID, "fault", ref, "error", err)
		}
		if err := store.SetLastSeenAt(b.ID, now); err != nil && logger != nil {
			logger.Warn("supervisor fault bead: refresh failed", "bead", b.ID, "fault", ref, "error", err)
		}
		if logger != nil {
			logger.Info("supervisor fault bead opened", "bead", b.ID, "title", supervisorFaultTitle(f), "reason", f.Reason)
		}
	}

	for ref, id := range open {
		if current[ref] {
			continue
		}
		if err := store.CloseHiveFiled(id, supervisorFaultClearedReason); err != nil {
			if logger != nil {
				logger.Warn("supervisor fault bead: close failed", "bead", id, "fault", ref, "error", err)
			}
			continue
		}
		if logger != nil {
			logger.Info("supervisor fault bead closed: fault cleared", "bead", id, "fault", ref)
		}
	}
}
