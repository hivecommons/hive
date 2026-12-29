package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// A queued fix the dispatch check drops was not on offer to anybody, so the
// preferred model did not leave it untaken: when the pull request comes back
// for rework it is kept for the preferred model again.
func TestModelPreferenceKeptAfterQueuedFixIsDropped(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   fixPRState
		carried bool
	}{
		{"its head moved", fixPRStateHeadMoved, false},
		{"it was closed", fixPRStateGone, false},
		{"a stack carried it", fixPRStateOpen, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, _, unlisted, preferred := modelPreferenceReworkHive(t, rotationTestRole, "", fixAccessAllowed)
			states := map[string]fixPRState{}
			fixPRStates(hub, states)
			carried := false
			hub.fixCarriedHook = func(string, int, string) (int, bool) { return 99, carried }

			hub.selectFixOnlyTask(preferred)
			modelPreferenceQueueFix(t, hub)
			if msg := hub.selectFixOnlyTask(unlisted); msg == nil || msg.Type != "task_unavailable" {
				t.Fatalf("setup, %s: the unlisted model got %+v, want the fix kept for the preferred model", tc.name, msg)
			}

			// The preferred relay asks, and the dispatch check drops the fix.
			states["org/r#5"], carried = tc.state, tc.carried
			if msg := hub.selectFixOnlyTask(preferred); msg == nil || msg.Type != "task_unavailable" {
				t.Fatalf("setup, %s: the preferred model got %+v, want the dropped fix not handed out", tc.name, msg)
			}
			if n := len(hub.fixQueue().Queued("")); n != 0 {
				t.Fatalf("setup, %s: %d fixes still queued, want the fix dropped", tc.name, n)
			}

			// The pull request comes back for rework on a new head.
			states["org/r#5"], carried = fixPRStateOpen, false
			if !hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 5, HeadSHA: "def", Author: "carol", OpenedAt: time.Now().Add(-time.Hour)}) {
				t.Fatalf("setup, %s: the new fix was not queued", tc.name)
			}
			if msg := hub.selectFixOnlyTask(unlisted); msg == nil || msg.Type != "task_unavailable" {
				t.Errorf("%s: the unlisted model was handed the new fix, want it kept for the preferred model", tc.name)
			}
		})
	}
}
