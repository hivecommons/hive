package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/agentaudit"
)

func pickedUpRows(hub *ContributeWSHub) []ActivityEntry {
	hub.activityMu.RLock()
	defer hub.activityMu.RUnlock()
	var rows []ActivityEntry
	for _, e := range hub.activity {
		if e.Action == "picked up" {
			rows = append(rows, e)
		}
	}
	return rows
}

// A fix pushed to a relay (no `ready` involved) is a hand-out like any other.
// Observed 2026-12-29 on hivecommons/hive#27847 (hive v6): two pushed fix tasks
// left no relay_task_assigned row and no "picked up" activity.
func TestFixTaskPushedOutsideAReadyIsRecordedAsAssigned(t *testing.T) {
	hub, _ := covK2Hub(t)
	got := captureFixDispatch(hub)
	fixPRStates(hub, nil)
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	hub.Nudge(context.Background(), bareNudge(20))
	if len(*got) != 1 {
		t.Fatalf("pushed dispatches = %d, want 1", len(*got))
	}
	taskID := (*got)[0].TaskID

	audit := relayAuditEntries(t, hub, agentaudit.AuditRelayTaskAssigned)
	if len(audit) != 1 {
		t.Fatalf("relay_task_assigned rows for a pushed fix = %d, want 1", len(audit))
	}
	if a := audit[0]; a.User != "alice" || a.Repo != "hivecommons/hive" || a.Target != 20 {
		t.Errorf("audit row = %+v", a)
	}
	for _, want := range []string{"task=" + taskID, "kind=fix-pr", "generation=", "mcp=false"} {
		if !strings.Contains(audit[0].Detail, want) {
			t.Errorf("audit detail %q missing %q", audit[0].Detail, want)
		}
	}
	rows := pickedUpRows(hub)
	if len(rows) != 1 {
		t.Fatalf("picked up activity rows = %d, want 1", len(rows))
	}
	if e := rows[0]; e.Username != "alice" || !strings.Contains(e.Task, "hivecommons/hive#20") {
		t.Errorf("activity row = %+v", e)
	}
	c.mu.Lock()
	tasks := c.auditTasks
	c.mu.Unlock()
	if tasks != 1 {
		t.Errorf("connection task count = %d, want 1", tasks)
	}
}

// The `ready` answer records its own hand-out after the frame is sent, so the
// dispatch itself must record nothing there. This test passes before and after
// the fix.
func TestFixTaskFromAReadyIsNotRecordedByTheDispatch(t *testing.T) {
	hub, _ := covK2Hub(t)
	captureFixDispatch(hub)
	fixPRStates(hub, nil)
	// alice is a known contributor with no live connection, so the nudge queues
	// the fix instead of pushing it.
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "alice", TrustTier: "contributor"}); err != nil {
		t.Fatal(err)
	}
	hub.Nudge(context.Background(), bareNudge(20))
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(c); msg == nil || msg.Kind != taskKindFixPR {
		t.Fatalf("selectFixTask = %+v, want a fix-pr task", msg)
	}
	if n := len(relayAuditEntries(t, hub, agentaudit.AuditRelayTaskAssigned)); n != 0 {
		t.Errorf("relay_task_assigned rows from the dispatch = %d, want 0", n)
	}
	if n := len(pickedUpRows(hub)); n != 0 {
		t.Errorf("picked up rows from the dispatch = %d, want 0", n)
	}
}
