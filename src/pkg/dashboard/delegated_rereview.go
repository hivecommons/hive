package dashboard

import (
	"slices"
	"strings"

	gh "github.com/google/go-github/v72/github"

	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// delegatedReReviewFrom returns by when every reviewer in it has the next
// move, nil otherwise. A reviewer has it when their review is requested
// again (GitHub drops a reviewer from the requested list when they submit a
// review, so being on it means somebody asked after the change request), or
// when their change request is on an older commit (onOlder) and the stage
// engine parked this head as re-review-requested for them.
func (s *Server) delegatedReReviewFrom(repoFull string, number int, pr *gh.PullRequest, by, onOlder []string) []string {
	if len(by) == 0 {
		return nil
	}
	waiting := map[string]bool{}
	for _, u := range pr.RequestedReviewers {
		waiting[strings.ToLower(strings.TrimSpace(u.GetLogin()))] = true
	}
	head := strings.TrimSpace(pr.GetHead().GetSHA())
	if rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(repoFull, number)); ok && head != "" && strings.EqualFold(rec.ActivityHead, head) {
		named, _ := stageengineprstage.ParseReReviewRequested(rec.Reason)
		for _, login := range named {
			if slices.ContainsFunc(onOlder, func(o string) bool { return strings.EqualFold(o, login) }) {
				waiting[strings.ToLower(login)] = true
			}
		}
	}
	for _, login := range by {
		if !waiting[strings.ToLower(login)] {
			return nil
		}
	}
	return slices.Clone(by)
}
