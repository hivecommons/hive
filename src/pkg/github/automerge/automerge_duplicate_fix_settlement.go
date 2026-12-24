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
func (c *Engine) duplicateFixSupersededOnHead(ctx context.Context, obs prstage.Observation) int {
	if c == nil || obs.Number <= 0 {
		return 0
	}
	head := obs.HeadSHA
	key := stageKey(obs.Owner, obs.Repo, obs.Number)
	c.duplicateFixCheckedMu.Lock()
	if check, ok := c.duplicateFixChecked[key]; ok && check.head == head {
		c.duplicateFixCheckedMu.Unlock()
		return check.keeper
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
