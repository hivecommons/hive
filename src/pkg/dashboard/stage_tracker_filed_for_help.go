package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/classify"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// needsHumanSourceFiledForHelp names a filed-for-help issue that no other
// eligible claimer (contributor lane or non-filer issue-claiming agent) can
// pick up while project.filed_for_help_release_after leaves it bound.
const needsHumanSourceFiledForHelp = "filed-for-help"

// stageTrackerFiledForHelpHumanReason is the short chevron ask when a
// filed-for-help issue cannot be claimed by anyone in the hive.
const stageTrackerFiledForHelpHumanReason = "remove filed-for-help marker"

// stageTrackerFiledForHelpStuckReason returns the reason line when an
// actionable issue is stuck on its filed-for-help marker, or "" otherwise.
func stageTrackerFiledForHelpStuckReason(it StageTrackerItem) string {
	if it.filedForHelpStuckReason == "" || it.Kind != "issue" || it.Stage != stagelabels.Actionable.Number() ||
		it.OpenChildren > 0 || it.Mirrored || it.LinkedPR > 0 || len(it.LinkedPRs) > 0 {
		return ""
	}
	return it.filedForHelpStuckReason
}

// stageTrackerApplyFiledForHelpStuck marks an actionable issue whose
// filed-for-help marker refuses its filer when no release setting, contributor
// lane, or other eligible hive agent can claim it.
func stageTrackerApplyFiledForHelpStuck(it *StageTrackerItem, issue github.Issue, cfg *config.Config, status *StatusPayload, qualifyRepo func(string) string) {
	if it == nil {
		return
	}
	reason := stageTrackerFiledForHelpStuck(*it, issue, cfg, status, qualifyRepo)
	if reason == "" {
		return
	}
	it.filedForHelpStuckReason = reason
	it.Caption = "Filed by " + strings.TrimSpace(it.FiledForHelp) + " without --claim (refused to its filer; nobody else in this hive claims it) — remove the filed-for-help marker or set project.filed_for_help_release_after"
	it.Actor = "maintainer"
}

func stageTrackerFiledForHelpStuck(it StageTrackerItem, issue github.Issue, cfg *config.Config, status *StatusPayload, qualifyRepo func(string) string) string {
	filedBy := strings.TrimSpace(it.FiledForHelp)
	if filedBy == "" || it.Kind != "issue" || it.Stage != stagelabels.Actionable.Number() {
		return ""
	}
	if it.Mirrored || it.OpenChildren > 0 || it.LinkedPR > 0 || len(it.LinkedPRs) > 0 || stageTrackerOnHold(it) || it.Advisory != nil || it.Decided != nil {
		return ""
	}
	if cfg != nil {
		off, after := cfg.Project.EffectiveFiledForHelpRelease()
		if off || after > 0 {
			return ""
		}
	}
	fullRepo := it.Repo
	if qualifyRepo != nil {
		fullRepo = qualifyRepo(it.Repo)
	}
	if stageTrackerHasContributorClaimer(cfg, status, fullRepo) {
		return ""
	}
	if (cfg == nil || len(cfg.Agents) == 0) && (status == nil || len(status.Agents) == 0) {
		return ""
	}
	issueLane := stageTrackerEffectiveIssueLane(issue)
	if stageTrackerHasOtherAgentClaimer(cfg, status, fullRepo, issueLane, filedBy) {
		return ""
	}
	return "filed by " + filedBy + " without --claim; refused to its filer and nobody else in this hive claims it — remove the filed-for-help marker or set project.filed_for_help_release_after"
}

func stageTrackerHasContributorClaimer(cfg *config.Config, status *StatusPayload, fullRepo string) bool {
	if cfg != nil {
		if cfg.Hub.ContributeSuspended {
			return false
		}
		for _, disabled := range cfg.Hub.DisabledRepos {
			d := strings.TrimSpace(disabled)
			if strings.EqualFold(d, fullRepo) || strings.EqualFold(config.QualifyRepo(cfg.Project.Org, d), fullRepo) {
				return false
			}
		}
	}
	if status == nil || status.ContributorPool == nil {
		return false
	}
	pool := status.ContributorPool
	return pool.Registered > 0 || pool.Online > 0 || pool.Active > 0
}

func stageTrackerEffectiveIssueLane(issue github.Issue) string {
	if lane := strings.TrimSpace(issue.Lane); lane != "" {
		return lane
	}
	if lane := stageTrackerAgentLane(issue.Labels); lane != "" {
		return lane
	}
	return classify.KeywordLane(issue)
}

func stageTrackerHasOtherAgentClaimer(cfg *config.Config, status *StatusPayload, fullRepo, issueLane, filedBy string) bool {
	filerBase := claims.ReplicaBase(filedBy)
	if cfg != nil && len(cfg.Agents) > 0 {
		statusModes := map[string]string{}
		if status != nil {
			for _, a := range status.Agents {
				if mode := nonEmpty(a.Mode, a.DefaultMode); mode != "" {
					statusModes[strings.ToLower(strings.TrimSpace(a.Name))] = mode
				}
			}
		}
		for name, ac := range cfg.Agents {
			if !ac.Enabled || ac.OnDemand || !agentScheduledInAnyMode(cfg, name) {
				continue
			}
			if strings.EqualFold(claims.ReplicaBase(name), filerBase) {
				continue
			}
			if fullRepo != "" && !cfg.AgentServesRepo(name, fullRepo) {
				continue
			}
			if ac.Mode != "" || cfg.ACMMLevelOrZero() > 0 {
				if !cfg.AgentInteractionMode(name).CanPush() {
					continue
				}
			} else if modeStr := statusModes[strings.ToLower(strings.TrimSpace(name))]; modeStr != "" {
				if parsed, ok := crux.ParseAgentMode(modeStr); ok && !parsed.CanPush() {
					continue
				}
			}
			base := cfg.BaseAgentName(name)
			role := strings.TrimSpace(ac.Role)
			if role == "" {
				role = base
			}
			if agentClaimsIssueInLane(base, role, issueLane) {
				return true
			}
		}
		return false
	}
	if status == nil {
		return false
	}
	for _, a := range status.Agents {
		name := strings.TrimSpace(a.Name)
		if name == "" || a.OnDemand || a.OffByCadence || a.NoCadence {
			continue
		}
		if strings.EqualFold(claims.ReplicaBase(name), filerBase) {
			continue
		}
		if modeStr := nonEmpty(a.Mode, a.DefaultMode); modeStr != "" {
			if parsed, ok := crux.ParseAgentMode(modeStr); ok && !parsed.CanPush() {
				continue
			}
		}
		base := nonEmpty(strings.TrimSpace(a.ReplicaBase), claims.ReplicaBase(name))
		role := nonEmpty(strings.TrimSpace(a.Role), base)
		if agentClaimsIssueInLane(base, role, issueLane) {
			return true
		}
	}
	return false
}

func agentScheduledInAnyMode(cfg *config.Config, name string) bool {
	if cfg == nil || len(cfg.Governor.Modes) == 0 || !cfg.HasAnyCadence(name) {
		return true
	}
	for modeName := range cfg.Governor.Modes {
		if cfg.ModeSchedules(name, modeName) {
			return true
		}
	}
	return false
}

func agentClaimsIssueInLane(base, role, issueLane string) bool {
	if isNonIssueClaimingRole(role) || isNonIssueClaimingRole(base) {
		return false
	}
	if strings.EqualFold(base, classify.DefaultLane) || strings.EqualFold(role, classify.DefaultLane) {
		return true
	}
	if isFindingOnlyLane(role) || isFindingOnlyLane(base) {
		return false
	}
	return strings.EqualFold(base, issueLane) || strings.EqualFold(role, issueLane)
}

func isNonIssueClaimingRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "supervisor", "reviewer", "adjudicator", "fixer", "dedupe", "brainstorm":
		return true
	}
	return false
}

func isFindingOnlyLane(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "ci-maintainer", "sec-check", "guide", "outreach", "strategist", "telemetry", "operations", "redteam":
		return true
	}
	return false
}
