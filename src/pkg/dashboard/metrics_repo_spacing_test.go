package dashboard

import (
	"context"
	"testing"
	"time"
)

func TestPauseBetweenRepos_SpacesCallsAndStopsOnCancel(t *testing.T) {
	mc := &MetricsCollector{repoSpacing: 30 * time.Millisecond}
	start := time.Now()
	if !mc.pauseBetweenRepos(context.Background()) {
		t.Fatal("pause reported cancelled on a live context")
	}
	if elapsed := time.Since(start); elapsed < mc.repoSpacing {
		t.Errorf("paused %v, want >= %v", elapsed, mc.repoSpacing)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if mc.pauseBetweenRepos(ctx) {
		t.Error("pause must report false once ctx is cancelled")
	}
}
