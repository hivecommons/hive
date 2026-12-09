package github

import (
	"context"
	"log/slog"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
)

// CI re-run back-off (hivecommons/hive#22615). A re-run that only joins a
// saturated runner queue delays the PRs that gate something (a stack PR, a
// CI fix) behind work that can wait. Before the hive re-runs failed jobs it
// reads the repository's queued-run count (one call, cached for
// rerunQueueSampleTTL) and skips the re-run for this pass when the count is
// at or above governor.ci.rerun_queue_limit. The skipped re-run stays
// unsettled, so a later pass retries it once the queue drains.

// rerunQueueSampleTTL is how long one queued-run count is reused.
const rerunQueueSampleTTL = time.Minute

// RerunSkippedQueueSaturated is the Skipped reason of a re-run deferred
// because the runner queue is saturated.
const RerunSkippedQueueSaturated = "runner-queue-saturated"

// RerunSkippedCarried is the Skipped reason of a re-run refused because the
// PR is carried by an open stack PR.
const RerunSkippedCarried = "carried"

type rerunQueueSample struct {
	at     time.Time
	queued int
}

type rerunQueueBackoff struct {
	mu      sync.Mutex
	limitFn func() int
	samples map[string]rerunQueueSample
	now     func() time.Time
}

// SetRerunQueueLimit installs governor.ci.rerun_queue_limit. Nil (the
// default) means config.DefaultRerunQueueLimit; a function returning 0 or
// less turns the back-off off.
func (c *Client) SetRerunQueueLimit(fn func() int) {
	if c == nil {
		return
	}
	c.rerunQueue.mu.Lock()
	defer c.rerunQueue.mu.Unlock()
	c.rerunQueue.limitFn = fn
}

func (c *Client) rerunQueueLimit() int {
	c.rerunQueue.mu.Lock()
	fn := c.rerunQueue.limitFn
	c.rerunQueue.mu.Unlock()
	if fn == nil {
		return config.DefaultRerunQueueLimit
	}
	return fn()
}

// rerunQueueSaturated reports whether owner/name has at least the configured
// number of queued workflow runs. A failed read is "not saturated": the
// re-run proceeds exactly as it did before the back-off existed.
func (c *Client) rerunQueueSaturated(ctx context.Context, owner, name string) (bool, int) {
	limit := c.rerunQueueLimit()
	if limit <= 0 || c.client == nil {
		return false, 0
	}
	key := canonicalPRDetailRepo(owner + "/" + name)
	now := time.Now
	c.rerunQueue.mu.Lock()
	if c.rerunQueue.now != nil {
		now = c.rerunQueue.now
	}
	if s, ok := c.rerunQueue.samples[key]; ok && now().Sub(s.at) < rerunQueueSampleTTL {
		c.rerunQueue.mu.Unlock()
		return s.queued >= limit, s.queued
	}
	c.rerunQueue.mu.Unlock()
	runs, _, err := c.client.Actions.ListRepositoryWorkflowRuns(WithRESTCaller(ctx, "hive:rerun_queue"), owner, name, &gh.ListWorkflowRunsOptions{Status: "queued", ListOptions: gh.ListOptions{PerPage: 1}})
	if err != nil || runs == nil {
		if err != nil && c.logger != nil {
			c.logger.Debug("rerun back-off: queued-run count unavailable; re-running", slog.String("repo", owner+"/"+name), slog.String("error", err.Error()))
		}
		return false, 0
	}
	queued := runs.GetTotalCount()
	c.rerunQueue.mu.Lock()
	if c.rerunQueue.samples == nil {
		c.rerunQueue.samples = map[string]rerunQueueSample{}
	}
	c.rerunQueue.samples[key] = rerunQueueSample{at: now(), queued: queued}
	c.rerunQueue.mu.Unlock()
	return queued >= limit, queued
}
