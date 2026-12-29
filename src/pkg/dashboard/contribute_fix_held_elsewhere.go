package dashboard

import (
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// fixHeldAfterLeaveTTL bounds how long a fix task a relay still holds keeps its
// pull request from other relays, counted from the hand-out, so a relay that
// never reports cannot keep it for good.
const fixHeldAfterLeaveTTL = time.Hour

// withoutFixesHeldElsewhere drops from takeable every queued PR that a live
// relay other than target still holds a fix task for. Resolve takes a task out
// of the scheduler when its PR leaves stage 072, usually because that relay
// pushed, but the relay is not told and goes on working the PR. The item stays
// queued and goes out once that relay reports.
func (h *ContributeWSHub) withoutFixesHeldElsewhere(target *ContributorConnection, takeable map[string]fixTake, queued []fixqueue.Item, now time.Time) map[string]fixTake {
	if h == nil || len(takeable) == 0 || len(queued) == 0 {
		return takeable
	}
	window := h.presenceWindow()
	type heldFix struct {
		pr     WSFixPR
		holder string
	}
	var held []heldFix
	h.mu.RLock()
	for _, c := range h.connections {
		if c == target {
			continue
		}
		c.mu.Lock()
		if !c.lastPong.IsZero() && now.Sub(c.lastPong) <= window {
			var holder string
			if c.profile != nil {
				holder = c.profile.GitHubUsername
			}
			for id, task := range c.fixTasks {
				if task != nil && now.Sub(c.fixTasksAt[id]) < fixHeldAfterLeaveTTL {
					for _, pr := range task.FixPRs {
						held = append(held, heldFix{pr: pr, holder: holder})
					}
				}
			}
		}
		c.mu.Unlock()
	}
	h.mu.RUnlock()
	for _, it := range queued {
		if _, ok := takeable[it.Key()]; !ok {
			continue
		}
		for _, f := range held {
			if f.pr.Number == it.Number && sameLaneRepo(f.pr.Repo, it.Repo) {
				delete(takeable, it.Key())
				// Debug: every dispatch pass repeats this while the task is held.
				if h.logger != nil {
					h.logger.Debug("[contribute-ws] fix queue: skipped a PR another relay still holds a fix task for",
						"pr", it.Key(), "holder", f.holder)
				}
				break
			}
		}
	}
	return takeable
}
