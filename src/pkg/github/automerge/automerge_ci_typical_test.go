package automerge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// The typical CI run times this file once pinned through
// TypicalPullRequestCITime, the figure a refreshed row's hover quoted
// (hivecommons/hive#28018); hivecommons/hive#28109 took both away. The
// times still set the lanes' adaptive soak, and they are still read from
// the cached statistics a lane filled: a workflow that normally runs for
// pull requests counts, an ignored one never does, a workflow nobody
// measured does not either, and the slowest one that counts sets the soak.
func TestTheAdaptiveSoakLeavesIgnoredWorkflowsOutOfTheTypicalCITimes(t *testing.T) {
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	stat := func(id int64, name string, typical time.Duration, pr bool, samples int) ciWorkflowStat {
		return ciWorkflowStat{ID: id, Name: name, Path: ".github/workflows/" + name + ".yml", Typical: typical, Samples: samples, PR: pr, PRSamples: samples}
	}
	stats := map[int64]ciWorkflowStat{
		1: stat(1, "ci", 16*time.Minute, true, 5),
		2: stat(2, "lint", 3*time.Minute, true, 9),
		3: stat(3, "nightly", 3*time.Hour, false, 40),
		4: stat(4, "mutation", 40*time.Minute, true, 5),
		5: stat(5, "unmeasured", time.Hour, true, 0),
	}
	soak := func(seed bool, ignore []string) ciAdaptiveSoak {
		fake := &ciRunsFake{}
		inner := httptest.NewServer(http.NotFoundHandler())
		defer inner.Close()
		api := fake.wrap(t, inner)
		client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL)
		e := New(client, Options{Now: func() time.Time { return at }})
		p := testCIAwarenessPolicy()
		p.IgnoreWorkflows = ignore
		enableCIAwareness(e, p)
		if seed {
			e.ciAwarenessCache.mu.Lock()
			e.ciAwarenessCache.stats = map[string]ciStatsEntry{"repo:acme/widget|50|90": {stats: stats, at: at}}
			e.ciAwarenessCache.mu.Unlock()
		}
		return e.ciAdaptiveSoakFor(context.Background(), "acme", "widget", nil, "sha7")
	}
	if got := soak(true, []string{"mutation"}); got.Workflow != "ci" || got.Typical != 16*time.Minute || got.Soak != 26*time.Minute {
		t.Fatalf("adaptive soak = %+v, want ci typically 16m and a 26m soak with mutation ignored", got)
	}
	if got := soak(true, nil); got.Workflow != "mutation" || got.Typical != 40*time.Minute {
		t.Fatalf("adaptive soak = %+v, want the slowest pull request workflow, mutation at 40m, with nothing ignored", got)
	}
	if got := soak(false, nil); got != (ciAdaptiveSoak{}) {
		t.Fatalf("adaptive soak = %+v, want none for a repository nobody read", got)
	}
}
