package dashboard

import (
	"strings"
	"time"
)

// reworkMissWindow is how soon the next rework run of a PR must have pushed a
// fix for the run before it to count as a miss. A later push is usually for
// something new, such as a fresh review or conflict.
const reworkMissWindow = 24 * time.Hour

// excuseReworkWithNothingToFix marks the rework runs that pushed nothing and
// are not shown to have missed a fix, so the rankings do not charge them
// (reworkPushKnown). Pushing nothing is often right: the checks already pass,
// the failure is on the base branch, or a person has to act. A run is a miss
// only when the next rework run of the same PR, by anyone, pushed a fix within
// reworkMissWindow. runs is the rankings' own copy; the log is not touched.
func excuseReworkWithNothingToFix(runs []TaskRunRecord) {
	type settled struct {
		at     time.Time
		pushed bool
	}
	byPR := map[string][]settled{}
	at := make([]time.Time, len(runs))
	for i, rec := range runs {
		if !isFixTaskRun(rec) || !reworkPushKnown(rec) {
			continue
		}
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(rec.TS))
		if err != nil {
			continue
		}
		at[i] = ts
		for _, pr := range rec.FixPRs {
			key := strings.ToLower(strings.TrimSpace(pr))
			byPR[key] = append(byPR[key], settled{at: ts, pushed: rec.FixPush == fixPushPushed})
		}
	}
	missed := func(i int) bool {
		for _, pr := range runs[i].FixPRs {
			var next settled
			for _, other := range byPR[strings.ToLower(strings.TrimSpace(pr))] {
				if other.at.After(at[i]) && (next.at.IsZero() || other.at.Before(next.at)) {
					next = other
				}
			}
			if next.pushed && next.at.Sub(at[i]) <= reworkMissWindow {
				return true
			}
		}
		return false
	}
	for i, rec := range runs {
		if isFixTaskRun(rec) && reworkPushKnown(rec) && rec.FixPush == fixPushNone && !missed(i) {
			runs[i].reworkExcused = true
		}
	}
}
