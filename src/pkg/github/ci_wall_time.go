package github

import (
	"sort"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// ciWallGap is the longest pause between two check runs of one CI run: jobs
// that wait for others or for a runner. A run that starts later is a re-run,
// for example one a label triggered an hour after the push.
const ciWallGap = 10 * time.Minute

// ciWallTime is how long CI took on a head from the first check run to start to
// the last to finish, re-runs left out; zero when the runs carry no times.
func ciWallTime(runs []*gh.CheckRun) time.Duration {
	type span struct{ start, end time.Time }
	var spans []span
	for _, cr := range runs {
		s := span{cr.GetStartedAt().Time, cr.GetCompletedAt().Time}
		if cr.GetStatus() != "completed" || strings.EqualFold(cr.GetConclusion(), CheckConclusionSkipped) || isMetaCheck(cr.GetName()) || s.start.IsZero() || s.end.Before(s.start) {
			continue
		}
		spans = append(spans, s)
	}
	if len(spans) == 0 {
		return 0
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start.Before(spans[j].start) })
	first, last := spans[0].start, spans[0].end
	for _, s := range spans[1:] {
		if s.start.Sub(last) > ciWallGap {
			break
		}
		if s.end.After(last) {
			last = s.end
		}
	}
	return last.Sub(first)
}
