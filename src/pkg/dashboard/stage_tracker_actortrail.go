package dashboard

import (
	"strconv"

	"github.com/hivecommons/hive/pkg/actortrail"
	"github.com/hivecommons/hive/pkg/github"
)

// stageTrackerPipelineIssue builds the actor trail for an issue row from the
// claim ledger's record, with the body's role credit marker as the fallback
// for an item filed before the trail existed.
func (s *Server) stageTrackerPipelineIssue(repo string, number int, body string) *actortrail.Pipeline {
	in := actortrail.Input{Kind: "issue", Credits: github.ParseCreditMarker(body)}
	if l := s.claimsLedger(); l != nil {
		in.Trail = l.Trail(repo, number)
	}
	return actortrail.Build(in)
}

// stageTrackerPipelinePR builds the actor trail for a PR row. A consolidation
// PR's own ledger record lives on the issues it covers, so the row aggregates
// their trails; the PR body's credit marker names the consolidator and the
// decomposer, and the linked issues are the children it assembled.
func (s *Server) stageTrackerPipelinePR(pr github.PullRequest, linked []StageTrackerLinkedIssue) *actortrail.Pipeline {
	in := actortrail.Input{
		Kind:       "pr",
		Credits:    pr.Credits,
		ChildCount: len(linked),
		PRRef:      pr.Repo + "#" + strconv.Itoa(pr.Number),
	}
	if l := s.claimsLedger(); l != nil {
		for _, li := range linked {
			in.Trail = append(in.Trail, l.Trail(pr.Repo, li.Number)...)
		}
	}
	return actortrail.Build(in)
}
