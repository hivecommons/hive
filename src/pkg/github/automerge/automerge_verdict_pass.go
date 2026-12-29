package automerge

import (
	"context"
	"sync"
	"time"
)

// A pull request whose review just finished is evaluated at once. The lanes
// otherwise learn of the last verdict only when a pass over every open pull
// request reaches it, and one such pass takes minutes on a busy hive
// (hivecommons/hive#28109). The regular loop runs one pass at a time, so a
// target handed to it would still wait for the pass in flight. Verdict passes
// therefore run on an engine of their own beside that loop, as the governor's
// one-shot lane passes already do: every gate, the destination guard, the soak
// and the refresh slots are the shared ones, so nothing merges here that a
// regular pass would not merge.
const (
	// verdictPassSettle is how long a pass waits after the first notice, so
	// the verdict's evidence is written and close finishes share one pass.
	verdictPassSettle = 2 * time.Second
	// verdictPassGuardWait is the longest a verdict pass waits for the
	// destination guard on one evaluation. It is longer than a regular pass
	// waits: this pass has one or two pull requests, not all of them.
	verdictPassGuardWait = 30 * time.Second
	// verdictPassGuardTotal bounds that waiting for one lane of a pass.
	verdictPassGuardTotal = time.Minute
)

// startVerdictPasses runs verdict passes until ctx ends. The returned group is
// done once the last one has finished; it is empty without a trigger.
func (c *Engine) startVerdictPasses(ctx context.Context, maxMerges int, acmmAllowed bool) *sync.WaitGroup {
	var running sync.WaitGroup
	trigger := c.integrationOptions.VerdictTrigger
	if trigger == nil {
		return &running
	}
	lanes := New(c.transport, c.integrationOptions)
	lanes.lanesOnly = true
	// The dashboard reads the regular loop's passes from the shared clock.
	lanes.sweepClock = &SweepClock{}
	settle := c.verdictPassSettle
	if settle <= 0 {
		settle = verdictPassSettle
	}
	lanes.laneGuardWait, lanes.laneGuardPassWait = verdictPassGuardWait, verdictPassGuardTotal
	running.Add(1)
	go func() {
		defer running.Done()
		lanes.runVerdictPasses(ctx, trigger, settle, maxMerges, acmmAllowed)
	}()
	return &running
}

func (c *Engine) runVerdictPasses(ctx context.Context, trigger *SweepTrigger, settle time.Duration, maxMerges int, acmmAllowed bool) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-trigger.C():
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(settle):
		}
		targets := trigger.take()
		if len(targets) == 0 {
			continue
		}
		started := c.now()
		result := c.sweepPass(ctx, maxMerges, acmmAllowed, targets, "verdict")
		merged := 0
		if result != nil {
			merged = len(result.Merged)
		}
		c.info("automerge verdict pass complete", "targets", targets, "merged", merged, "wall_s", c.now().Sub(started).Seconds())
	}
}
