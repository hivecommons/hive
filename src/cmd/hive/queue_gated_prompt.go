package main

import (
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// The fix-pr prompt and the FIX-BEFORE-NEW kick block tell an agent not to
// sync a PR with its base when that base is queue-gated
// (hivecommons/hive#22647). Until the proactive probe of
// hivecommons/hive#22645 lands, a base is queue-gated when the sweeps found
// it merge-queue-only (hiveMergeQueueBases): the same answer the merge
// classifier reads.
func init() {
	github.SetQueueGatedBaseCheck(func(repo, base string) bool {
		return hiveMergeQueueBases.Required(repo, base, time.Now())
	})
}
