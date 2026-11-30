package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/kickoutcome"
)

func supervisorFaultTestStores(t *testing.T) map[string]*beads.Store {
	t.Helper()
	sup, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	scanner, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return map[string]*beads.Store{"supervisor": sup, "scanner": scanner}
}

// faultBead is a copy of the fields the tests check.
type faultBead struct {
	ID, Title, Actor string
	LastSeen         time.Time
}

// supervisorFaultBeads returns the fault beads in the store, open and closed.
func supervisorFaultBeads(store *beads.Store) (open, closed []faultBead) {
	store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
		if b.ExternalRef == "" || b.Type != beads.TypeAdvisory {
			return
		}
		seen, _ := b.LastSeen()
		fb := faultBead{ID: b.ID, Title: b.Title, Actor: b.Actor, LastSeen: seen}
		if b.Status == beads.StatusClosed {
			closed = append(closed, fb)
			return
		}
		open = append(open, fb)
	})
	return open, closed
}

func TestSyncSupervisorFaultBeadsOpensRepeatsAndClears(t *testing.T) {
	procs := statusTestProcs()
	stores := supervisorFaultTestStores(t)
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	// Open: scanner Authenticated=False is the only fault (the paused and
	// disabled agents' False conditions are not faults).
	syncSupervisorFaultBeads(procs, stores, now, nil)
	open, closed := supervisorFaultBeads(stores["supervisor"])
	if len(open) != 1 || len(closed) != 0 {
		t.Fatalf("after first cycle: open=%v closed=%v, want one open bead", open, closed)
	}
	if open[0].Title != "scanner Authenticated=False" {
		t.Fatalf("title = %q, want %q", open[0].Title, "scanner Authenticated=False")
	}
	if open[0].Actor != "supervisor" {
		t.Fatalf("actor = %q, want supervisor", open[0].Actor)
	}
	if o, c := supervisorFaultBeads(stores["scanner"]); len(o)+len(c) != 0 {
		t.Fatalf("fault bead written outside the supervisor store: %v %v", o, c)
	}
	firstID := open[0].ID

	// Repeat: the same fault on later cycles refreshes the bead, no duplicate.
	later := now.Add(5 * time.Minute)
	syncSupervisorFaultBeads(procs, stores, later, nil)
	syncSupervisorFaultBeads(procs, stores, later, nil)
	open, closed = supervisorFaultBeads(stores["supervisor"])
	if len(open) != 1 || len(closed) != 0 || open[0].ID != firstID {
		t.Fatalf("after repeat: open=%v closed=%v, want the same single bead %s", open, closed, firstID)
	}
	if !open[0].LastSeen.Equal(later) {
		t.Fatalf("LastSeen = %v, want %v", open[0].LastSeen, later)
	}

	// Clear: the condition turns True, so the bead closes.
	procs["scanner"].WatchdogConditions[1].Status = crux.ConditionTrue
	syncSupervisorFaultBeads(procs, stores, later.Add(5*time.Minute), nil)
	open, closed = supervisorFaultBeads(stores["supervisor"])
	if len(open) != 0 || len(closed) != 1 || closed[0].ID != firstID {
		t.Fatalf("after clear: open=%v closed=%v, want bead %s closed", open, closed, firstID)
	}

	// A recurrence opens a fresh bead rather than reopening the closed one.
	procs["scanner"].WatchdogConditions[1].Status = crux.ConditionFalse
	syncSupervisorFaultBeads(procs, stores, later.Add(10*time.Minute), nil)
	open, closed = supervisorFaultBeads(stores["supervisor"])
	if len(open) != 1 || len(closed) != 1 || open[0].ID == firstID {
		t.Fatalf("after recurrence: open=%v closed=%v, want one fresh open bead", open, closed)
	}
}

// Agent names that differ only in digits must not share a bead: the identity
// is the external ref, not Upsert's letters-only title key.
func TestSyncSupervisorFaultBeadsKeepsDigitNamedAgentsApart(t *testing.T) {
	procs := map[string]*crux.Process{}
	for _, n := range []string{"supervisor", "scanner-2", "scanner-3"} {
		p := &crux.Process{Name: n}
		p.Config.Enabled = true
		if n != "supervisor" {
			p.WatchdogConditions = []crux.Condition{{Type: crux.ConditionReady, Status: crux.ConditionFalse, Reason: "PaneDead"}}
		}
		procs[n] = p
	}
	stores := supervisorFaultTestStores(t)
	syncSupervisorFaultBeads(procs, stores, time.Now(), nil)
	open, _ := supervisorFaultBeads(stores["supervisor"])
	if len(open) != 2 {
		t.Fatalf("open = %v, want one bead per agent", open)
	}
}

func TestSyncSupervisorFaultBeadsBeadRoleAndNoSupervisor(t *testing.T) {
	// A supervisor-role agent under another name gets the beads.
	procs := statusTestProcs()
	overseer := procs["supervisor"]
	delete(procs, "supervisor")
	overseer.Name = "overseer"
	overseer.Config.BeadRole = "supervisor"
	procs["overseer"] = overseer
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	syncSupervisorFaultBeads(procs, map[string]*beads.Store{"overseer": store}, time.Now(), nil)
	if open, _ := supervisorFaultBeads(store); len(open) != 1 {
		t.Fatalf("overseer store open = %v, want one fault bead", open)
	}

	// No supervisor agent at all: nothing is written anywhere.
	procs = statusTestProcs()
	delete(procs, "supervisor")
	stores := supervisorFaultTestStores(t)
	syncSupervisorFaultBeads(procs, stores, time.Now(), nil)
	for name, s := range stores {
		if o, c := supervisorFaultBeads(s); len(o)+len(c) != 0 {
			t.Fatalf("store %s got fault beads with no supervisor: %v %v", name, o, c)
		}
	}
	// No stores: no panic.
	syncSupervisorFaultBeads(statusTestProcs(), nil, time.Now(), nil)
}

// A fault bead the eval cycle opens and closes during a supervisor kick is the
// hive's write, not the supervisor's, so the kick's Beads leaves it out
// (hivecommons/hive#20486). A bead the supervisor files itself still counts.
func TestSupervisorFaultBeadsDoNotCountTowardSupervisorKick(t *testing.T) {
	procs := statusTestProcs()
	stores := supervisorFaultTestStores(t)
	store := stores["supervisor"]
	start := time.Now().UTC().Add(-time.Minute)

	syncSupervisorFaultBeads(procs, stores, time.Now(), nil)
	procs["scanner"].WatchdogConditions[1].Status = crux.ConditionTrue
	syncSupervisorFaultBeads(procs, stores, time.Now(), nil)
	if open, closed := supervisorFaultBeads(store); len(open) != 0 || len(closed) != 1 {
		t.Fatalf("fault bead not opened and closed: open=%v closed=%v", open, closed)
	}
	if _, err := store.Create("supervisor's own finding", beads.TypeTask, beads.PriorityMedium, "supervisor", ""); err != nil {
		t.Fatal(err)
	}

	rs := []kickoutcome.Record{{StartedAt: start}}
	kickOutcomeBeads(rs, store, "supervisor", time.Now().UTC().Add(time.Minute))
	if b := rs[0].Beads; b == nil || b.Created != 1 || b.Closed != 0 {
		t.Fatalf("kick beads = %+v, want only the supervisor's own create", b)
	}
}
