package agent

import (
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// TestSnapshotReportsStartingForQueuedBootStaggerAgent pins the post-restart
// boot-stagger contract (#24102 follow-up): the host queues every persistent
// agent with MarkStartupLaunchQueued and then launches them one every 15s. An
// agent that is queued but not yet launched is still StateStopped, and the
// snapshot must carry Starting so the dashboard renders "starting" rather than
// down-red "stopped". Only the queued agent is Starting; an agent outside the
// queue is not.
func TestSnapshotReportsStartingForQueuedBootStaggerAgent(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{
		"scanner": {Enabled: true},
		"guide":   {Enabled: true},
	}, discardLogger(), ProjectContext{})
	m.MarkStartupLaunchQueued([]string{"scanner"})

	statuses := m.AllStatuses()
	queued, ok := statuses["scanner"]
	if !ok || queued == nil {
		t.Fatalf("queued agent missing from statuses: %+v", statuses)
	}
	if queued.State != StateStopped {
		t.Fatalf("queued agent state = %q, want %q before its launch", queued.State, StateStopped)
	}
	if !queued.Starting {
		t.Fatal("queued-but-not-yet-launched agent must snapshot Starting=true, or the UI paints it stopped")
	}

	notQueued, ok := statuses["guide"]
	if !ok || notQueued == nil {
		t.Fatalf("un-queued agent missing from statuses: %+v", statuses)
	}
	if notQueued.Starting {
		t.Fatal("an agent outside the boot-stagger queue must not snapshot Starting")
	}
}
