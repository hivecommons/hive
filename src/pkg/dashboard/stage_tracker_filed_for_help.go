package dashboard

import (
	"strconv"
	"strings"
	"time"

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

// stageTrackerFiledForHelpSetting names project.filed_for_help_release_after
// the way Settings → Labels shows it.
const stageTrackerFiledForHelpSetting = "Release filed-for-help issues after (Settings → Labels)"

// stageTrackerFiledForHelpHumanReason is the short chevron ask when a
// filed-for-help issue cannot be claimed by anyone in the hive: hand it back
// to its filer when the filer could take it, else a person picks it up.
func stageTrackerFiledForHelpHumanReason(it StageTrackerItem) string {
	if it.filedForHelpFilerCanClaim {
		return "let " + strings.TrimSpace(it.FiledForHelp) + " work on it?"
	}
	return "no agent here takes it"
}

// stageTrackerFiledForHelpStuckReason returns the reason line when an
// actionable issue is stuck on its filed-for-help marker, or "" otherwise.
func stageTrackerFiledForHelpStuckReason(it StageTrackerItem) string {
	if it.filedForHelpStuckReason == "" || it.Kind != "issue" || it.Stage != stagelabels.Actionable.Number() ||
		it.OpenChildren > 0 || it.Mirrored || it.LinkedPR > 0 || len(it.LinkedPRs) > 0 {
		return ""
	}
	return it.filedForHelpStuckReason
}

// stageTrackerApplyFiledForHelp reads an issue's filed-for-help marker against
// the hive: when project.filed_for_help_release_after hands the issue back on
// its own, the row says when; when no release setting, contributor lane, or
// other eligible hive agent can claim it, the row is marked stuck on a person,
// with whether the filer itself could take it (hivecommons/hive#24141: only
// then does "Let <filer> work on this" help).
func stageTrackerApplyFiledForHelp(it *StageTrackerItem, issue github.Issue, cfg *config.Config, status *StatusPayload, qualifyRepo func(string) string) {
	if it == nil || strings.TrimSpace(it.FiledForHelp) == "" {
		return
	}
	if cfg != nil {
		off, after := cfg.Project.EffectiveFiledForHelpRelease()
		it.filedForHelpReleaseOff = off
		if after > 0 {
			it.filedForHelpReleaseAfter = strings.TrimSpace(cfg.Project.FiledForHelpReleaseAfter)
			if !issue.CreatedAt.IsZero() {
				it.filedForHelpReleaseAt = issue.CreatedAt.Add(after)
			}
		}
	}
	reason, filerCanClaim := stageTrackerFiledForHelpStuck(*it, issue, cfg, status, qualifyRepo)
	if reason == "" {
		return
	}
	filer := strings.TrimSpace(it.FiledForHelp)
	it.filedForHelpStuckReason = reason
	it.filedForHelpFilerCanClaim = filerCanClaim
	if filerCanClaim {
		it.Caption = "Filed by " + filer + " without --claim, so " + filer + " may not work on it, and no other agent in this hive takes issues like this — let " + filer + " work on it from this row, or set " + stageTrackerFiledForHelpSetting + " for every such issue"
	} else {
		it.Caption = "Filed by " + filer + " without --claim, and no agent in this hive takes issues like this, " + filer + " included — a person works on it or closes it"
	}
	it.Actor = "maintainer"
}

// stageTrackerFiledForHelpStuck returns the stuck reason ("" when another
// claimer exists or a release setting applies) and whether the filer's own
// lane could claim the issue once the marker is gone.
func stageTrackerFiledForHelpStuck(it StageTrackerItem, issue github.Issue, cfg *config.Config, status *StatusPayload, qualifyRepo func(string) string) (string, bool) {
	filedBy := strings.TrimSpace(it.FiledForHelp)
	if filedBy == "" || it.Kind != "issue" || it.Stage != stagelabels.Actionable.Number() {
		return "", false
	}
	if it.Mirrored || it.OpenChildren > 0 || it.LinkedPR > 0 || len(it.LinkedPRs) > 0 || stageTrackerOnHold(it) || it.Advisory != nil || it.Decided != nil {
		return "", false
	}
	if it.filedForHelpReleaseOff || it.filedForHelpReleaseAfter != "" || stageTrackerFiledForHelpReleaseSet(cfg) {
		return "", false
	}
	fullRepo := it.Repo
	if qualifyRepo != nil {
		fullRepo = qualifyRepo(it.Repo)
	}
	if stageTrackerHasContributorClaimer(cfg, status, fullRepo) {
		return "", false
	}
	if (cfg == nil || len(cfg.Agents) == 0) && (status == nil || len(status.Agents) == 0) {
		return "", false
	}
	issueLane := stageTrackerEffectiveIssueLane(issue)
	if stageTrackerHasAgentClaimer(cfg, status, fullRepo, issueLane, filedBy, false) {
		return "", false
	}
	if stageTrackerHasAgentClaimer(cfg, status, fullRepo, issueLane, filedBy, true) {
		return "filed by " + filedBy + " without --claim, so " + filedBy + " may not work on it, and no other agent in this hive takes issues like this — let " + filedBy + " work on it, or set " + stageTrackerFiledForHelpSetting, true
	}
	return "filed by " + filedBy + " without --claim, and no agent in this hive takes issues like this, " + filedBy + " included — a person works on it or closes it", false
}

// stageTrackerFiledForHelpReleaseSet reports whether any release setting
// applies: "off", or a positive wait.
func stageTrackerFiledForHelpReleaseSet(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	off, after := cfg.Project.EffectiveFiledForHelpRelease()
	return off || after > 0
}

// stageTrackerFiledForHelpWaitWhy is the Actionable tooltip of an issue whose
// marker binds only its filer: other agents may claim it, and when a release
// setting applies, when the filer may too. It used to say the filer "will not
// be handed it back", which a release wait makes false once it ends
// (hivecommons/hive#24141).
func stageTrackerFiledForHelpWaitWhy(it StageTrackerItem, now time.Time) string {
	filer := strings.TrimSpace(it.FiledForHelp)
	switch {
	case it.filedForHelpReleaseOff:
		return "filed by " + filer + "; the release setting is off, so " + filer + " may claim it as well as other agents"
	case !it.filedForHelpReleaseAt.IsZero() && !now.Before(it.filedForHelpReleaseAt):
		return "filed by " + filer + "; its release wait (" + it.filedForHelpReleaseAfter + ") has passed, so " + filer + " may claim it as well as other agents"
	case !it.filedForHelpReleaseAt.IsZero():
		return "filed by " + filer + "; other agents may claim it, and " + filer + " may too from " + it.filedForHelpReleaseAt.UTC().Format("2006-01-02 15:04 UTC") + " (" + stageTrackerFiledForHelpSetting + ": " + it.filedForHelpReleaseAfter + ")"
	case it.filedForHelpReleaseAfter != "":
		return "filed by " + filer + "; other agents may claim it, and " + filer + " may too once it is " + it.filedForHelpReleaseAfter + " old (" + stageTrackerFiledForHelpSetting + ")"
	}
	return "filed by " + filer + ", which will not be handed it back; other agents may claim it"
}

// stageTrackerApplyFiledForHelpPR reads a PR parked at 085 because its agent
// filed the issue it works on for outside help (filed-for-help:<repo>#<n>:<filer>,
// automerge_linked_issue.go): FiledForHelp and FiledForHelpIssue name the
// filer and the issue, so the row can release the issue in place. An issue
// in another repository is left to that issue's own row. released reports a
// release a maintainer made from the dashboard since the PR's park was read.
func stageTrackerApplyFiledForHelpPR(it *StageTrackerItem, fullRepo string, released func(repo string, issue int) bool) {
	if it == nil || it.Kind != "pr" {
		return
	}
	repo, issue, filer, ok := stageTrackerFiledForHelpPRPark(it.Reason)
	if !ok || !strings.EqualFold(repo, fullRepo) {
		return
	}
	it.FiledForHelp, it.FiledForHelpIssue = filer, issue
	it.filedForHelpReleased = released != nil && released(fullRepo, issue)
}

// stageTrackerFiledForHelpPRPark parses a filed-for-help park reason.
func stageTrackerFiledForHelpPRPark(reason string) (repo string, issue int, filer string, ok bool) {
	base, _ := stagelabels.HumanApprovedReason(reason)
	rest, found := strings.CutPrefix(strings.TrimSpace(base), stagelabels.LaneReasonFiledForHelpPrefix)
	if !found {
		return "", 0, "", false
	}
	target, filer, found := strings.Cut(rest, ":")
	if !found || strings.TrimSpace(filer) == "" {
		return "", 0, "", false
	}
	repo, num, found := strings.Cut(target, "#")
	n, err := strconv.Atoi(num)
	if !found || err != nil || n <= 0 || !strings.Contains(repo, "/") {
		return "", 0, "", false
	}
	return repo, n, strings.TrimSpace(filer), true
}

func stageTrackerHasContributorClaimer(cfg *config.Config, status *StatusPayload, fullRepo string) bool {
	if cfg != nil {
		if cfg.HubView().ContributeSuspended {
			return false
		}
		for _, disabled := range cfg.HubView().DisabledRepos {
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

// stageTrackerHasAgentClaimer reports whether an enabled hive agent that can
// push claims issues in issueLane on fullRepo: only the filer's replicas when
// filer is true, every other agent when it is false.
func stageTrackerHasAgentClaimer(cfg *config.Config, status *StatusPayload, fullRepo, issueLane, filedBy string, filer bool) bool {
	filerBase := claims.ReplicaBase(filedBy)
	skip := func(name string) bool { return strings.EqualFold(claims.ReplicaBase(name), filerBase) != filer }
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
			if skip(name) {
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
		if skip(name) {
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
