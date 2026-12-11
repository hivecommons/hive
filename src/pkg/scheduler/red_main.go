package scheduler

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// addRedMainNotice tells the agent which of its repos have a red default
// branch past the red-main threshold (hivecommons/hive#13630): new PRs there
// are refused by hive-open-pr until main is green, unless they fix main. It
// names the red check and the fix PR so the agent helps the fix land
// instead of opening PRs that would be red too. Nothing is added when every
// default branch is green.
func (s *Scheduler) addRedMainNotice(agentName string, actionable *github.ActionableResult, message string) string {
	if actionable == nil || len(actionable.RedMain) == 0 {
		return message
	}
	active, _ := s.activeReposForAgent(agentName)
	var lines []string
	for _, repo := range active {
		fact := github.RedMainFactFor(actionable.RedMain, config.QualifyRepo(s.cfg.Project.Org, repo))
		if fact == nil {
			continue
		}
		line := "  " + fact.Repo + ": " + fact.CardLine() + "\n    " + fact.PauseReason() + "\n    " + fact.FixMainTask()
		line += s.redMainStackException(fact, actionable)
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return message
	}
	section := "🚨 RED MAIN — NEW PRs PAUSED (existing PRs and issue filing are not affected):\n" + strings.Join(lines, "\n")
	return appendKickSection(message, section)
}

// redMainStackException names the one way a new PR still opens in a red
// repository under active stacking (#22889): as a native-stack layer on the
// fix-main PR's branch. Empty when stacking would not apply there, so mode
// off leaves the notice byte-identical.
func (s *Scheduler) redMainStackException(fact *github.RedMainFact, actionable *github.ActionableResult) string {
	if s == nil || s.cfg == nil || fact == nil {
		return ""
	}
	pol := s.cfg.Governor.StackedPRsPolicyFor(fact.Repo)
	if !stackActive(pol.Mode) {
		return ""
	}
	prs := make([]github.PullRequest, 0, len(actionable.PRs.Items)+len(actionable.PRs.Attributed))
	prs = append(prs, actionable.PRs.Items...)
	prs = append(prs, actionable.PRs.Attributed...)
	plan, reason := planRedMainLayerOwned(github.Issue{Repo: fact.Repo}, fact, pol, prs, s.nativeStacksAvailable(), s.stackPrereqOwned())
	if reason != "" {
		return ""
	}
	return fmt.Sprintf("\n    Active stacking: a new PR here opens only as a native-stack layer on fix #%d, with base `%s` (issues marked `stacked dispatch`); hive-open-pr accepts that base while main is red.", plan.Prereq, plan.BaseRef)
}
