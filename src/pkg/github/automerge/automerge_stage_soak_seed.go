package automerge

import (
	"context"
	"strings"
	"time"
)

// soakSeed is when the soak started of a head this process has not seen
// green yet. The stage record keeps the start across restarts, so a record
// for this same head wins. Without one it is headGreenSince, the newest check
// run on the head, which any later run moves forward: the hive's own label
// writes start runs in a repository whose workflows listen for label events,
// and every restart then began a finished soak again (hivecommons/hive#26777).
func (c *Engine) soakSeed(ctx context.Context, owner, repo string, number int, headSHA string) time.Time {
	if rec, ok := c.stageStoreOrShared().Get(stageKey(owner, repo, number)); ok {
		if head, startedAt, _, recorded := rec.Soak(); recorded && head == strings.TrimSpace(headSHA) {
			return startedAt
		}
	}
	return c.headGreenSince(ctx, owner, repo, headSHA)
}
