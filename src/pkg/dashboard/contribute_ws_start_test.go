package dashboard

import (
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The hub's cleanup tick reads Server.contributeHub, so it must not run before
// RegisterAPI has assigned it (hivecommons/hive#27598). The race detector fails
// this test when it does; the check at the end proves a tick ran.
func TestContributeHubLoopsStartAfterServerHoldsHub(t *testing.T) {
	setupContributeEnv(t)
	cleanupTickOverride.Store(int64(time.Millisecond))
	t.Cleanup(func() { cleanupTickOverride.Store(0) })

	s := NewServer(0, slog.Default())
	ticked := make(chan struct{})
	var once sync.Once
	hook := func(h *ContributeWSHub) {
		// A hub another test left running may tick too; wait for this one's.
		if h.server == s {
			once.Do(func() { close(ticked) })
		}
	}
	cleanupAfterLeaseTick.Store(&hook)
	t.Cleanup(func() { cleanupAfterLeaseTick.Store(nil) })

	s.RegisterAPI(&Dependencies{Config: &config.Config{}})
	defer s.contributeHub.Close()
	// The signal runs only from the hub to the test. Polling hub state here
	// could order the assignment before the tick's read and hide the race
	// from the detector.
	select {
	case <-ticked:
	case <-time.After(30 * time.Second):
		t.Fatal("the hub's cleanup loop never ticked")
	}

	if s.clankerLaneStore == nil || s.clankerLaneStore.holderLive == nil {
		t.Fatal("the cleanup tick did not build the lane claim store with a presence check")
	}
}
