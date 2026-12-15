package dashboard

import (
	"maps"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// restageableParkOwnership covers only the 085 decisions a webhook patch
// can make from the current head's park reason and the PR alone. Review
// refusals and generic gate labels wait for the full ownership pass.
func restageableParkOwnership(pr github.PullRequest, env ownershipEnv) (Ownership, bool) {
	if red, ok := botPROptionalRedOwnership(pr, env); ok {
		return red, true
	}
	return prWorkflowRunsHeldOwnership(pr, env)
}

func canRestageParkedPR(pr github.PullRequest) bool {
	labels := labelSet(pr.Labels)
	return !pr.Draft && labels[config.PRNeedsDecisionStageLabel] && !labels[ownershipLabelNeedsHuman] &&
		!github.HasHoldLabel(pr.Labels) && !holdSourcesHide(pr.HoldSources)
}

// restageParkedPROwnership updates the two specific park reasons whose
// labels can arrive after ownership was decided. Other decisions wait for
// the full refresh, which has the complete ownership environment.
func restageParkedPROwnership(repo *FrontendRepo, parkReason func(github.PullRequest) string) int {
	if repo == nil {
		return 0
	}
	repoName := overviewRepoName(*repo)
	env := ownershipEnv{prParkReason: parkReason}
	var next map[string]Ownership
	changed := 0
	for _, entry := range frontendRepoPRs(*repo, false) {
		pr := entry.pr
		if !canRestageParkedPR(pr) {
			continue
		}
		key := ownershipKey(ownershipKindPR, pr.Number)
		cur, ok := repo.Ownership[key]
		if !ok || !ownershipGateMayDecide(cur) {
			continue
		}
		pr.Repo = nonEmpty(pr.Repo, repoName)
		decision, ok := restageableParkOwnership(pr, env)
		if !ok {
			continue
		}
		if next == nil {
			next = maps.Clone(repo.Ownership)
		}
		next[key] = withSuppressedStageNote(decision, entry.wire.SuppressedStage)
		changed++
	}
	if next != nil {
		repo.Ownership = next
	}
	return changed
}

// prParkReasonLive is prParkReasonFor over the server's configured org.
func (s *Server) prParkReasonLive() func(github.PullRequest) string {
	org := ""
	if s != nil && s.deps != nil && s.deps.Config != nil {
		org = s.deps.Config.Project.Org
	}
	return prParkReasonFor(org)
}
