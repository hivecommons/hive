package dashboard

import (
	"log/slog"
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
	s.RegisterAPI(&Dependencies{Config: &config.Config{}})
	// Nothing here may synchronize with the hub while it ticks, or the
	// detector would no longer see an unordered read.
	time.Sleep(500 * time.Millisecond)
	s.contributeHub.Close()

	if s.clankerLaneStore == nil || s.clankerLaneStore.holderLive == nil {
		t.Fatal("no cleanup tick built the lane claim store with a presence check")
	}
}
