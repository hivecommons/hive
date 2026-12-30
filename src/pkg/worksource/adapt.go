package worksource

import (
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// Run-stage work items deliberately bypass this GitHub-shaped compatibility
// bridge. They are non-issue-shaped tasks with Number == 0, so ToGitHubIssues
// skips them and ListRunStages exposes them to the contributor selector through
// their own run identity.
func ListRunStages(issues []Issue) []Issue {
	out := make([]Issue, 0)
	for _, ws := range issues {
		if RefFromIssue(ws).IsRunStage() {
			out = append(out, ws)
		}
	}
	return out
}

// ToGitHubIssues converts a worksource Issue slice into the github.Issue shape
// that the scheduler and governor consume. Classification fields not present in
// the worksource type (ComplexityTier, ModelRec, Lane) are left at their zero
// values and will be populated downstream by classify.
//
// SourceType and ExternalID are carried across (kubestellar/hive#4245). They are
// the item's ONLY identity when Number is 0, which is every Linear and Jira
// item: without them the projection is lossy and every downstream site collapses
// distinct work onto "repo#0". GitHub-backed items keep Number, so their keys
// stay byte-identical "repo#number".
func ToGitHubIssues(issues []Issue) []github.Issue {
	return projectIssues(issues, false)
}

// RunStagesToGitHubIssues carries run-stage tasks into the existing dashboard
// status envelope. It projects exactly the items ToGitHubIssues skips, through
// the same field mapping.
func RunStagesToGitHubIssues(issues []Issue) []github.Issue {
	return projectIssues(issues, true)
}

// projectIssues is the single field-by-field projection of worksource items
// into the github.Issue scheduler envelope (hivecommons/hive#28797). Both
// public entry points share it so a field added to the envelope is carried on
// the plain-work path and the run-stage path alike; runStages selects which of
// the two partitions of the input is projected.
func projectIssues(issues []Issue, runStages bool) []github.Issue {
	out := make([]github.Issue, 0, len(issues))
	now := time.Now()
	for _, ws := range issues {
		if RefFromIssue(ws).IsRunStage() != runStages {
			continue
		}
		ageMinutes := 0
		if !ws.CreatedAt.IsZero() {
			ageMinutes = int(now.Sub(ws.CreatedAt).Minutes())
			if ageMinutes < 0 {
				ageMinutes = 0
			}
		}
		dependsOn := make([]github.IssueDependency, 0, len(ws.DependsOn))
		for _, dep := range ws.DependsOn {
			if key := dep.Ref.Key(); key != "" {
				dependsOn = append(dependsOn, github.IssueDependency{Key: key, Resolved: dep.Resolved})
			}
		}
		out = append(out, github.Issue{
			Repo:       ws.Repo,
			Number:     ws.Number,
			SourceType: ws.SourceType,
			ExternalID: ws.ExternalID,
			DependsOn:  dependsOn,
			Title:      ws.Title,
			Body:       ws.Body,
			Author:     ws.Author,
			Labels:     ws.Labels,
			Assignees:  ws.Assignees,
			Priority:   ws.Priority,
			State:      ws.State,
			CreatedAt:  ws.CreatedAt,
			UpdatedAt:  ws.UpdatedAt,
			AgeMinutes: ageMinutes,
			URL:        ws.URL,
			IsTracker:  ws.IsTracker,
			Stage:      ws.Stage,
		})
	}
	return out
}
