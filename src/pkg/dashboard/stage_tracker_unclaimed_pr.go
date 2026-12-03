package dashboard

import (
	"context"
	"strconv"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// stageTrackerLinkUnclaimedPRs gives an unclaimed 010 issue the open PR that
// closes it when the snapshot holds no row for that PR (a contributor's PR
// in a repository whose PRs the snapshot does not list), so the row reads
// "Covered by PR #N" instead of "waiting for the scanner". It uses the same
// memoised lookup as the contributor queue, so the queue and the tracker
// agree; at most stageTrackerLinkLookups uncached lookups run per rebuild.
// A draft PR does not cover the issue. The returned set vouches for the
// links it added, keyed "repo#number" as stageTrackerResolveLinkedPRs reads
// them.
func (s *Server) stageTrackerLinkUnclaimedPRs(items []StageTrackerItem, qualify func(string) string) map[string]bool {
	vouched := map[string]bool{}
	if s == nil || s.deps == nil || s.deps.GHClient == nil {
		return vouched
	}
	resolver := s.contributePRLinkResolver()
	ctx, cancel := context.WithTimeout(context.Background(), stageTrackerLinkTimeout)
	defer cancel()
	lookups := 0
	for i := range items {
		it := &items[i]
		if it.Kind != "issue" || it.Stage != stagelabels.Actionable.Number() || it.LinkedPR > 0 || len(it.LinkedPRs) > 0 || it.Hold != nil {
			continue
		}
		repo := qualify(it.Repo)
		st, hit := resolver.cached(repo, it.Number)
		if !hit {
			if lookups >= stageTrackerLinkLookups || ctx.Err() != nil {
				continue
			}
			lookups++
			st = resolver.resolve(ctx, repo, it.Number)
		}
		if st == nil || st.State != prLinkStateOpen || st.draft || st.Number == it.Number {
			continue
		}
		it.LinkedPRs = []StageTrackerLinkedPR{{Number: st.Number, URL: st.URL}}
		vouched[it.Repo+"#"+strconv.Itoa(st.Number)] = true
	}
	return vouched
}
