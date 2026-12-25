package automerge

import (
	"context"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// duplicateFixCheck is one remembered duplicate-fix settlement read: the
// head it was taken on and the keeper the sweep's superseded notice named
// (0 when the sweep has not settled the PR).
type duplicateFixCheck struct {
	head   string
	keeper int
}

// duplicateFixSupersededOnHead reads, once per head, the keeper the
// duplicate-fix sweep's superseded notice on obs's PR named: 0 when the
// sweep has not settled it. The 07x interrupt guard treats a nonzero
// answer exactly like the merge train's own duplicate-of lane reason
// (hivecommons/hive#15469): a superseded PR gets no "fix your CI" nudge —
// which would hand its relay a fix-pr task and keep pushing heads to a PR
// the sweep already returned to its author (hivecommons/hive#26367, pluk
// 714) — and no adoption. The lane reason may still name the PR's older
// state (check-failing) until the next lane pass records the duplicate-of
// hold planClaimConflicts now writes, so the notice is the word that
// settles it. A transport without the hook (a bare Engine in tests)
// answers 0, as does a read that fails.
//
// A cached keeper is only an answer while the keeper is still open. The
// settlement voids when the keeper is no longer open
// (DuplicateFixSupersededBy re-reads it and refuses to settle), and that
// void does not change this PR's head — the suppression itself keeps the
// relay from pushing, so nothing else would ever lift it. The cached
// answer therefore yields to the gate's fresh void: the keeper's open
// state is re-read with the same fresh single-PR read the claim-conflict
// gate uses (claimConflictOtherOpen; a read that fails keeps the cached
// answer, failing safe), and a keeper no longer open settles nothing. The
// cache entry keeps its keeper rather than recording the void, so a
// keeper that reopens re-suppresses without another comment walk.
func (c *Engine) duplicateFixSupersededOnHead(ctx context.Context, obs prstage.Observation) int {
	if c == nil || obs.Number <= 0 {
		return 0
	}
	head := obs.HeadSHA
	key := stageKey(obs.Owner, obs.Repo, obs.Number)
	c.duplicateFixCheckedMu.Lock()
	if check, ok := c.duplicateFixChecked[key]; ok && check.head == head {
		keeper := check.keeper
		c.duplicateFixCheckedMu.Unlock()
		if keeper > 0 && !c.claimConflictOtherOpen(ctx, obs.Owner, obs.Repo, obs.Display, keeper) {
			c.info("stage labels: duplicate-fix settlement voided, its keeper no longer open; the interrupt returns", "repo", obs.Display, "pr", obs.Number, "keeper", keeper)
			return 0
		}
		return keeper
	}
	c.duplicateFixCheckedMu.Unlock()
	keeper := c.duplicateFixSettlement(ctx, obs.Owner, obs.Repo, obs.Display, obs.Number)
	c.duplicateFixCheckedMu.Lock()
	if c.duplicateFixChecked == nil {
		c.duplicateFixChecked = map[string]duplicateFixCheck{}
	}
	c.duplicateFixChecked[key] = duplicateFixCheck{head: head, keeper: keeper}
	c.duplicateFixCheckedMu.Unlock()
	return keeper
}
