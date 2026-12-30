package github

import (
	"context"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/cipressure"
)

// CIPressureProbe is one repo's workflow-run queue as read from GitHub
// (hivecommons/hive#22649).
type CIPressureProbe struct {
	Queued     int
	InProgress int
	// OldestQueued is the age of the oldest queued run seen on the first page
	// (0 when none is queued). Runs list newest-first, so with more than one
	// page queued it is a lower bound; the count alone already marks that
	// repo saturated. Runs older than ciPressureStaleQueuedAfter are left out
	// of it and of Queued.
	OldestQueued time.Duration
	// QueuedJobs / RunningJobs are the org-wide job counts
	// (ProbeCIPressureOrgJobs, hivecommons/hive#22936); zero when that probe
	// is off.
	QueuedJobs  int
	RunningJobs int
}

// CIPressureProbeCalls is the list-call budget per repo per probe.
const CIPressureProbeCalls = 2

// ciPressureStaleQueuedAfter is the age past which a queued run is not CI
// demand. GitHub fails a run that waits more than 24h for a runner, so a run
// still reported queued after that is a ghost (zero jobs, cannot be
// cancelled or deleted) that would hold the level at saturated for good
// (hivecommons/hive#22974).
const ciPressureStaleQueuedAfter = 24 * time.Hour

// ProbeCIPressure reads queued and in-progress run counts for repo with
// exactly CIPressureProbeCalls list calls: one queued page (per_page=100, for
// the total and the oldest age) and one in_progress page (per_page=1, total
// only). First-page queued runs whose current attempt (run_started_at, else
// created_at) is older than ciPressureStaleQueuedAfter are dropped from both
// the total and the oldest age.
func (c *Client) ProbeCIPressure(ctx context.Context, repo string, now time.Time) (CIPressureProbe, error) {
	var out CIPressureProbe
	queued, _, err := c.client.Actions.ListRepositoryWorkflowRuns(ctx, c.org, repo, &gh.ListWorkflowRunsOptions{
		Status: "queued", ListOptions: gh.ListOptions{PerPage: 100},
	})
	if err != nil {
		return out, err
	}
	out.Queued = queued.GetTotalCount()
	for _, run := range queued.WorkflowRuns {
		// A re-run keeps its original created_at; only run_started_at moves
		// to the new attempt, so age from that (as merge_ci_gate.go does).
		t := run.GetRunStartedAt().Time
		if t.IsZero() {
			t = run.GetCreatedAt().Time
		}
		if !t.IsZero() {
			age := now.Sub(t)
			if age > ciPressureStaleQueuedAfter {
				out.Queued--
				continue
			}
			if age > out.OldestQueued {
				out.OldestQueued = age
			}
		}
	}
	running, _, err := c.client.Actions.ListRepositoryWorkflowRuns(ctx, c.org, repo, &gh.ListWorkflowRunsOptions{
		Status: "in_progress", ListOptions: gh.ListOptions{PerPage: 1},
	})
	if err != nil {
		return out, err
	}
	out.InProgress = running.GetTotalCount()
	return out, nil
}

// The level values CIPressureStatus.Level carries. pkg/cipressure owns the
// strings so the admission gate's saturated match cannot drift from the
// level this package publishes.
const (
	CIPressureLevelNormal    = cipressure.LevelNormal
	CIPressureLevelBusy      = cipressure.LevelBusy
	CIPressureLevelSaturated = cipressure.LevelSaturated
)

// CIPressureStatus is the per-repo signal /api/status and the repo card show.
type CIPressureStatus struct {
	Level            string `json:"level"`
	Queued           int    `json:"queued"`
	InProgress       int    `json:"inProgress"`
	OldestQueuedAgeS int64  `json:"oldestQueuedAgeS"`
	ObservedAt       string `json:"observedAt,omitempty"`
	// QueuedJobs / RunningJobs are the org-wide job counts, present only
	// under scope org with a jobs threshold set (hivecommons/hive#22936).
	QueuedJobs  int `json:"queuedJobs,omitempty"`
	RunningJobs int `json:"runningJobs,omitempty"`
}

// CIPressureBusyRepos returns the published signal of every repo whose
// level is busy or saturated, keyed as published (hivecommons/hive#22936).
func CIPressureBusyRepos() map[string]CIPressureStatus {
	ciPressureStore.RLock()
	defer ciPressureStore.RUnlock()
	var out map[string]CIPressureStatus
	for repo, s := range ciPressureStore.byRepo {
		if s.Level == CIPressureLevelBusy || s.Level == CIPressureLevelSaturated {
			if out == nil {
				out = map[string]CIPressureStatus{}
			}
			out[repo] = s
		}
	}
	return out
}

// CIPressureSnapshot returns every published per-repo signal, keyed as
// published, whatever its level: the Flow panel's worker health line
// (hivecommons/hive#28746) sums the whole queue, not only the busy half.
func CIPressureSnapshot() map[string]CIPressureStatus {
	ciPressureStore.RLock()
	defer ciPressureStore.RUnlock()
	out := make(map[string]CIPressureStatus, len(ciPressureStore.byRepo))
	for repo, s := range ciPressureStore.byRepo {
		out[repo] = s
	}
	return out
}

// CIPressureBusyOrWorseStatus is CIPressureBusyOrWorseFor that also returns
// the published signal, for the log lines that name the queue numbers.
func CIPressureBusyOrWorseStatus(repo string) (CIPressureStatus, bool) {
	s, ok := ciPressureLookup(repo)
	return s, ok && (s.Level == CIPressureLevelBusy || s.Level == CIPressureLevelSaturated)
}

var ciPressureStore = struct {
	sync.RWMutex
	byRepo map[string]CIPressureStatus
}{byRepo: map[string]CIPressureStatus{}}

// SetCIPressure replaces the published per-repo signal (nil clears it).
func SetCIPressure(byRepo map[string]CIPressureStatus) {
	ciPressureStore.Lock()
	defer ciPressureStore.Unlock()
	ciPressureStore.byRepo = byRepo
}

// CIPressureFor returns the last published signal for repo, if any.
func CIPressureFor(repo string) (CIPressureStatus, bool) {
	ciPressureStore.RLock()
	defer ciPressureStore.RUnlock()
	s, ok := ciPressureStore.byRepo[repo]
	return s, ok
}

// CIPressureBusyOrWorseFor reports whether repo's last published level is
// busy or saturated (hivecommons/hive#22650). The speculative CI producers
// gate each repo on its own level: enforce parks them there for the cycle,
// observe logs only. Under scope: org every repo carries the org-wide level,
// so shared runners park every repo together. repo may be bare or
// owner/name; the store is keyed on the bare names cfg.ActiveRepos gives.
// Reading the published signal keeps the sweep-worker producers on the
// decision the eval cycle that published it would make.
func CIPressureBusyOrWorseFor(repo string) bool {
	s, ok := ciPressureLookup(repo)
	return ok && (s.Level == CIPressureLevelBusy || s.Level == CIPressureLevelSaturated)
}

// CIPressureSaturatedFor reports whether repo's last published level is
// saturated. The runner-shutdown CI re-run (hivecommons/hive#22622) gates
// on it: a re-run on a saturated queue only lengthens the queue. repo may
// be bare or owner/name, as for CIPressureBusyOrWorseFor; with no
// published signal it reports false.
func CIPressureSaturatedFor(repo string) bool {
	s, ok := ciPressureLookup(repo)
	return ok && s.Level == CIPressureLevelSaturated
}

// ciPressureLookup reads repo's published signal by its exact key, then by
// its bare name (the store is keyed on the names cfg.ActiveRepos gives).
func ciPressureLookup(repo string) (CIPressureStatus, bool) {
	ciPressureStore.RLock()
	defer ciPressureStore.RUnlock()
	s, ok := ciPressureStore.byRepo[repo]
	if !ok {
		if i := strings.LastIndex(repo, "/"); i >= 0 {
			s, ok = ciPressureStore.byRepo[repo[i+1:]]
		}
	}
	return s, ok
}
