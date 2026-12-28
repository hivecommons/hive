package dashboard

import (
	"context"
	"net/http"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// TestHubSettingsSaveDoesNotRaceWithHubReaders: the hub settings handler
// writes the hub block while the contributor hub's background loops read it.
// The handler changes a private copy inside one held update
// (Config.BeginHubUpdate) and the loops read a locked copy (Config.HubView). Run under the race detector
// this fails if either side goes back to touching Config.Hub directly.
func TestHubSettingsSaveDoesNotRaceWithHubReaders(t *testing.T) {
	s := newFullServer(t)
	s.deps.Ctx = context.Background()
	s.deps.Config.UpdateHub(func(h *config.HubConfig) { h.URL = "https://hub.example.test" })
	if s.contributeHub == nil {
		t.Skip("this server has no contributor hub")
	}
	const saves = 40
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			default:
			}
			_ = s.contributeHub.cooldownEnabled()
			_ = s.contributeHub.configuredNeedsDecisionLabel()
			_ = s.deps.Config.HubView().ContributeCooldownHoursOrDefault()
		}
	}()
	for i := 0; i < saves; i++ {
		on := i%2 == 0
		rec := doPut(s, "/api/config/governor/hub", map[string]any{"contribute_cooldown_enabled": on})
		if rec.Code != http.StatusOK {
			close(done)
			<-stopped
			t.Fatalf("save %d: %d %s", i, rec.Code, rec.Body.String())
		}
		if got := s.deps.Config.HubView().IsContributeCooldownEnabled(); got != on {
			close(done)
			<-stopped
			t.Fatalf("save %d: contribute_cooldown_enabled is %v after saving %v", i, got, on)
		}
	}
	close(done)
	<-stopped
}

// TestHubSaveFailureRestoresThePreviousBlock: a hub save that cannot be
// written leaves nothing in memory that is not in the file.
func TestHubSaveFailureRestoresThePreviousBlock(t *testing.T) {
	s := newFullServer(t)
	before := s.deps.Config.HubView().IsContributeCooldownEnabled()
	s.deps.Config.SourcePath = t.TempDir() // a directory: every write fails
	rec := doPut(s, "/api/config/governor/hub", map[string]any{"contribute_cooldown_enabled": !before})
	if rec.Code < http.StatusBadRequest {
		t.Fatalf("a hub save that cannot be written answered %d %s", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.HubView().IsContributeCooldownEnabled(); got != before {
		t.Errorf("the unsaved value %v was left in memory", got)
	}
}
