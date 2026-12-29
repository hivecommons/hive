package automerge

import (
	"errors"
	"testing"
	"time"
)

func TestTypicalPullRequestCITimeReadsTheNewestCachedRunTimes(t *testing.T) {
	now := time.Now()
	stat := func(name string, d time.Duration, pr bool) ciWorkflowStat {
		return ciWorkflowStat{Name: name, Typical: d, Samples: 5, PR: pr}
	}
	cache := &CIAwarenessCache{stats: map[string]ciStatsEntry{
		"repo:acme/widget|100|50": {at: now.Add(-time.Hour), stats: map[int64]ciWorkflowStat{1: stat("ci", 90*time.Minute, true)}},
		"repo:acme/widget|100|90": {at: now, stats: map[int64]ciWorkflowStat{
			1: stat("ci", 16*time.Minute, true), 2: stat("lint", 3*time.Minute, true),
			3: stat("nightly", 3*time.Hour, false), 4: stat("mutation", 40*time.Minute, true),
			5: {Name: "unmeasured", Typical: time.Hour, PR: true},
		}},
		"repo:acme/other|100|90":  {at: now, stats: map[int64]ciWorkflowStat{1: stat("ci", 70*time.Minute, true)}},
		"repo:acme/widget|200|90": {at: now.Add(time.Minute), err: errors.New("unread")},
		"repo:acme/widget-2|1|90": {at: now.Add(time.Minute), stats: map[int64]ciWorkflowStat{1: stat("ci", 80*time.Minute, true)}},
	}}
	if got := cache.typicalPullRequest("Acme/Widget", []string{"mutation"}); got != 16*time.Minute {
		t.Errorf("typical = %v, want the slowest pull request workflow that counts, 16m", got)
	}
	if got := cache.typicalPullRequest("acme/widget", nil); got != 40*time.Minute {
		t.Errorf("typical = %v, want 40m with nothing ignored", got)
	}
	if got := cache.typicalPullRequest("acme/none", nil); got != 0 {
		t.Errorf("typical = %v for a repository nobody read, want 0", got)
	}
}
