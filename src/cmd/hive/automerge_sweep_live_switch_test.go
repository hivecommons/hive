package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// The governor's automerge sweep job runs each pass on the configuration
// snapshot the governor last published (publishSweepConfig). That snapshot
// used to be republished only when a governor cycle started, not when the
// dashboard or the admin MCP saved a change, so for minutes after an owner
// switched a repository's auto-merge off the job still read it as on, and its
// queued, trusted-author and contributor lanes kept merging there. (A save
// now republishes it too, but a governor cycle holding the config lock
// delays that publish to the end of the cycle.) The job reads the switch
// from the hive's config as well, and it is on only while both say on: off
// applies at the job's next pass, and on waits for the next publish, so the
// job never merges under a snapshot taken before the owner finished
// configuring the repository.

// runAutoMergeJobAfterSwitch publishes a snapshot with testorg/widget's
// auto-merge switch at publishedOn, flips the switch on the hive's config
// with no publish after it, and runs the automerge sweep job once on that
// stale snapshot, as a sweep worker would. It returns the job's log and how
// many times the queued sweep listed the repository's queued pull requests
// (open issues carrying the queue label), the first request that sweep makes
// in a repository it does not skip.
func runAutoMergeJobAfterSwitch(t *testing.T, publishedOn bool) (string, int64) {
	t.Helper()
	var queuedLists atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/testorg/widget/issues" && r.URL.Query().Get("labels") == github.AutoMergeQueuedLabel {
			queuedLists.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(srv.Close)

	level := config.SelfMergeMinACMMLevel
	live := &config.Config{ACMMLevel: &level}
	live.Project.Org = "testorg"
	live.Project.Repos = []string{"widget"}
	live.Project.RepoPolicies = []config.RepoPolicy{{Repo: "widget", AutoMerge: &publishedOn}}
	snapshot, err := live.Snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if got := snapshot.RepoAutoMergeEnabled("widget"); got != publishedOn {
		t.Fatalf("the published snapshot reads the switch as %v, want %v", got, publishedOn)
	}
	// The config has no source path here, so the save is refused after the
	// switch is set in memory, which is all the sweep reads.
	switched := !publishedOn
	if changed, _ := live.SetRepoAutoMergeForRepoAndSave("widget", &switched); !changed {
		t.Fatalf("switching auto-merge to %v changed nothing", switched)
	}
	if got := live.RepoAutoMergeEnabled("widget"); got != switched {
		t.Fatalf("the hive's config reads the switch as %v, want %v", got, switched)
	}

	var buf strings.Builder
	b := &boot{cfg: live, logger: sweepTestLogger(&buf)}
	b.lastActionable.Store(&github.ActionableResult{})
	ghClient := github.NewClientForTest(srv.URL, "testorg", []string{"widget"}, sweepTestLogger(nil))
	if got := ghClient.AutoMergeLabel(); got != github.AutoMergeQueuedLabel {
		t.Fatalf("queue label = %q, want %q (the listing this test counts)", got, github.AutoMergeQueuedLabel)
	}
	ran := false
	for _, job := range b.sweepJobs() {
		if job.name != "automerge" {
			continue
		}
		job.run(context.Background(), ghClient, snapshot)
		ran = true
	}
	if !ran {
		t.Fatal("no automerge sweep job")
	}
	return buf.String(), queuedLists.Load()
}

const queuedSweepSkipLine = `msg="automerge sweep skipped repo"`

// Switched off after the snapshot was published: the job must skip the
// repository at once, not at the next governor cycle. This is the direction
// that matters most, since the stale value kept a merge gate open.
func TestAutoMergeSweepJobSkipsRepoSwitchedOffAfterSnapshot(t *testing.T) {
	log, queuedLists := runAutoMergeJobAfterSwitch(t, true)
	if queuedLists != 0 {
		t.Errorf("the queued sweep listed the repository's queued pull requests %d time(s) after its auto-merge was switched off: the job read the switch from its stale snapshot, log:\n%s", queuedLists, log)
	}
	if !strings.Contains(log, queuedSweepSkipLine) || !strings.Contains(log, "reason=repo-auto-merge-disabled") {
		t.Errorf("the job did not log the repository as skipped for repo-auto-merge-disabled, log:\n%s", log)
	}
}

// Switched on after the snapshot was published: the job must not sweep the
// repository until the next publish, since the snapshot may predate the rest
// of the owner's setup (human-merge paths, trusted authors, required checks)
// saved just before the switch. It skips the repository as off, with no
// observe-only pass, so it neither merges nor records a stage there.
func TestAutoMergeSweepJobWaitsForPublishOnRepoSwitchedOnAfterSnapshot(t *testing.T) {
	log, queuedLists := runAutoMergeJobAfterSwitch(t, false)
	if queuedLists != 0 {
		t.Errorf("the queued sweep listed the repository's queued pull requests %d time(s) after its auto-merge was switched on with no publish since: the job swept it under the stale snapshot, log:\n%s", queuedLists, log)
	}
	if !strings.Contains(log, queuedSweepSkipLine) || !strings.Contains(log, "reason=repo-auto-merge-disabled") {
		t.Errorf("the job did not log the repository as skipped for repo-auto-merge-disabled, log:\n%s", log)
	}
	for _, line := range []string{"sweep complete", "merged=", "observe_only=true"} {
		if strings.Contains(log, line) {
			t.Errorf("the job logged %q for a repository it must skip until the next publish, log:\n%s", line, log)
		}
	}
}
