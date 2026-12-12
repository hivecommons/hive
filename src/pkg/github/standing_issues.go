package github

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// botControlPanelAuthors are the bot logins whose standing dashboard issues
// are skipped. Kept aligned with config.Hub.ContributeDenyAuthors defaults.
var botControlPanelAuthors = []string{"renovate[bot]", "dependabot[bot]", "mergeraptor[bot]"}

// botControlPanelTitleFragments mark a standing dashboard title, matched
// case-insensitively as substrings. Kept aligned with the
// config.Hub.ContributeDenyTitles defaults (`*dependency dashboard*`,
// `*renovate dashboard*`).
var botControlPanelTitleFragments = []string{"dependency dashboard", "renovate dashboard"}

// dedupeAdvisoryLabelName marks a dedupe-agent checklist that recommends no
// close, relabel, or PR edit (hivecommons/hive#11864). It is filed without
// needs-decision, so this label is what keeps it out of the work queue and
// out of the held bucket; it is counted as a hive advisory report.
const dedupeAdvisoryLabelName = "triage/advisory"

// DedupeAdvisoryLabelName is dedupeAdvisoryLabelName for the dashboard's
// stage tracker, which classifies issues wearing it as advisories.
const DedupeAdvisoryLabelName = dedupeAdvisoryLabelName

// dedupeAgentLabelName and operationsLaneLabelName are the agent-lane labels
// the two auto-filed noise classes carry. The dedupe agent stamps its rolling
// checklists with agent/dedupe; the operations-family lanes file infrastructure
// alerts (workflow failures, startup-failure patrols) under their own lane.
const (
	dedupeAgentLabelName    = "agent/dedupe"
	operationsLaneLabelName = "agent/operations"
)

// operationalAlertLaneLabels are the filing lanes whose infrastructure alerts
// are operational work rather than a question for a person. An alert from any
// other lane is left to classify as it always has.
var operationalAlertLaneLabels = []string{
	"agent/scanner",
	operationsLaneLabelName,
	"agent/ci-maintainer",
}

// operationalAlertTitle reports whether title is an infrastructure alert's:
// "Workflow failure: …" or "Startup Failure Patrol …". Hive-filed issues put
// the filing lane in a leading "[lane] " tag, so the tagged spelling matches
// too.
func operationalAlertTitle(title string) bool {
	lower := strings.ToLower(strings.TrimSpace(title))
	if strings.HasPrefix(lower, "[") {
		if end := strings.IndexByte(lower, ']'); end > 0 {
			lower = strings.TrimSpace(lower[end+1:])
		}
	}
	return strings.HasPrefix(lower, "workflow failure:") ||
		strings.HasPrefix(lower, "startup failure patrol")
}

// isOperationalAlertIssue reports whether the issue is an infrastructure alert
// filed by an operations-family lane. The verdict is read from the title and
// the lane label the filing left on the issue, so it keeps suppressing the
// 045 park after the sweep (pkg/github resolveIssueLabelFacts).
func isOperationalAlertIssue(title string, labels []string) bool {
	if !operationalAlertTitle(title) {
		return false
	}
	for _, want := range operationalAlertLaneLabels {
		if issueHasLabel(labels, want) {
			return true
		}
	}
	return false
}

// isOperationalAlertFiler reports whether agent (a request's filing lane) or
// the request's own labels name an operations-family lane.
func isOperationalAlertFiler(agent string, labels []string) bool {
	// OriginLaneFromAgent canonicalises a replica name ("operations-2") to
	// its lane and returns "" for a lane slug it does not recognise.
	agent = config.OriginLaneFromAgent(agent)
	for _, want := range operationalAlertLaneLabels {
		if agent != "" && agent == strings.TrimPrefix(want, "agent/") {
			return true
		}
		if issueHasLabel(labels, want) {
			return true
		}
	}
	return false
}

// standingMetaIssueReason preserves the diagnostic predicate introduced by
// #6158 while the typed classifier lets the repository breakdown distinguish
// advisory reports from dependency dashboards without reimplementing policy.
func standingMetaIssueReason(title, author string, labels []string) string {
	switch standingMetaIssueKindFor(title, author, labels) {
	case standingMetaHiveAdvisory:
		return "hive's own advisory report"
	case standingMetaDependencyDashboard:
		return "bot dependency dashboard (control panel, not work)"
	default:
		return ""
	}
}

type standingMetaIssueKind uint8

const (
	standingMetaNone standingMetaIssueKind = iota
	standingMetaHiveAdvisory
	standingMetaDependencyDashboard
)

func standingMetaIssueKindFor(title, author string, labels []string) standingMetaIssueKind {
	if isAdvisoryTitle(title) {
		return standingMetaHiveAdvisory
	}
	for _, label := range labels {
		if strings.EqualFold(label, advisoryLabelName) || strings.EqualFold(label, dedupeAdvisoryLabelName) {
			return standingMetaHiveAdvisory
		}
	}
	for _, bot := range botControlPanelAuthors {
		if !strings.EqualFold(author, bot) {
			continue
		}
		lowerTitle := strings.ToLower(title)
		for _, fragment := range botControlPanelTitleFragments {
			if strings.Contains(lowerTitle, fragment) {
				return standingMetaDependencyDashboard
			}
		}
	}
	return standingMetaNone
}
