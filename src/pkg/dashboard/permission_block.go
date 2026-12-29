package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A row that stands still because the hive lacks a permission says so
// (hivecommons/hive#28298).
//
// "Blocked", or "CI needs a re-run the hive is not allowed to start", left its
// reader with no way to know which permission was missing, where, or what to
// do. Every such block is worded here and nowhere else, always the same way:
// what the hive may not do, on which repository, which permission is missing,
// and what unblocks it.

// permissionBlock is one step the hive may not take.
type permissionBlock struct {
	// action completes "the hive is not allowed to ...", without the repository.
	action string
	repo   string
	// cause is the missing permission, as a clause.
	cause string
	// unblock lists what ends the block, each a full instruction. Any one is
	// enough.
	unblock []string
}

// Permission causes, as GitHub names the App's permissions.
const (
	permissionCauseActions   = "its GitHub App has read-only access to Actions there"
	permissionCauseWorkflows = "its GitHub App has no Workflows write access there"
	permissionCauseStatuses  = "its GitHub App has no Commit statuses write access there"
	permissionCauseUnknown   = "its GitHub App lacks the permission for that there"
	permissionCauseFork      = "the branch is on a fork that does not allow edits by maintainers"
	permissionCauseForkWF    = "the update carries workflow files, which GitHub does not let its App push to a fork"
)

// short is the block in one clause: "the hive is not allowed to re-run CI on
// acme/api".
func (p permissionBlock) short() string {
	return "the hive is not allowed to " + p.action + " on " + p.repo
}

// sentence is the block whole, for the hover and the second line of the row.
func (p permissionBlock) sentence() string {
	out := "Blocked: " + p.short() + " (" + p.cause + ")."
	switch n := len(p.unblock); n {
	case 0:
	case 1:
		out += " To unblock it, " + p.unblock[0] + "."
	default:
		out += " To unblock it, " + strings.Join(p.unblock[:n-1], ", ") + ", or " + p.unblock[n-1] + "."
	}
	return out
}

// ciRerunNoWayCause says why the repository's re-run workflow did not help.
func ciRerunNoWayCause(why ghpkg.CIRerunNoWay) string {
	switch why {
	case ghpkg.CIRerunNoWayNoWorkflow:
		return ", and the repository has no re-run workflow"
	case ghpkg.CIRerunNoWayWorkflowDisabled:
		return ", and the repository's re-run workflow is disabled"
	case ghpkg.CIRerunNoWayRequestsOff:
		return ", and this hive is set not to ask the repository's re-run workflow"
	case ghpkg.CIRerunNoWayRequestRefused:
		return ", and GitHub did not let it start the repository's re-run workflow either"
	case ghpkg.CIRerunNoWayUnanswered:
		return ", and the repository's re-run workflow did not answer"
	}
	return ""
}

// ciRerunNoWayFix is what puts the re-run workflow right, "" when nothing is
// known to be wrong with it.
func ciRerunNoWayFix(why ghpkg.CIRerunNoWay) string {
	switch why {
	case ghpkg.CIRerunNoWayNoWorkflow:
		return "add .github/workflows/ci-rerun-request.yml to its default branch"
	case ghpkg.CIRerunNoWayWorkflowDisabled:
		return "enable its ci-rerun-request.yml workflow"
	case ghpkg.CIRerunNoWayRequestsOff:
		return "set request_workflow to true under ci_rerun in hive.yaml"
	case ghpkg.CIRerunNoWayRequestRefused:
		return "grant the App Contents write"
	case ghpkg.CIRerunNoWayUnanswered:
		return "look at the last runs of its ci-rerun-request.yml workflow"
	}
	return ""
}

// permissionBlockForStep words one `unauthorized:<step>` stage reason.
func permissionBlockForStep(step, repo string, why ghpkg.CIRerunNoWay) permissionBlock {
	p := permissionBlock{repo: repo}
	switch step = strings.TrimSpace(step); step {
	case prstage.UnauthorizedStepRerunCI, unauthorizedStepRerunSharedCI:
		p.action, p.cause = "re-run CI", permissionCauseActions+ciRerunNoWayCause(why)
		p.unblock = []string{"press Re-run on GitHub"}
		if fix := ciRerunNoWayFix(why); fix != "" {
			p.unblock = append(p.unblock, fix)
		}
		p.unblock = append(p.unblock, "grant the App Actions write")
	case prstage.UnauthorizedStepApproveWorkflowRuns:
		p.action, p.cause = "start the CI runs GitHub is holding", permissionCauseActions
		p.unblock = []string{"press Approve and run on the pull request", "grant the App Actions write"}
	case prstage.UnauthorizedStepMergeWorkflowPath:
		p.action, p.cause = "merge a change to workflow files", permissionCauseWorkflows
		p.unblock = []string{"merge it on GitHub", "grant the App Workflows write"}
	case prstage.UnauthorizedStepPostPRGateStatus:
		p.action, p.cause = "post the required pull request contents check", permissionCauseStatuses
		p.unblock = []string{"accept the App's permission request in the organization settings"}
	default:
		p.action, p.cause = nonEmpty(unauthorizedStepWords(step), "take the next step"), permissionCauseUnknown
		p.unblock = []string{"take that step on GitHub", "grant the App the permission the hive:unauthorized comment names"}
	}
	return p
}

// unauthorizedStepRerunSharedCI is the step of the shared-CI recovery sweep
// (pkg/github/automerge/shared_ci_recovery.go).
const unauthorizedStepRerunSharedCI = "rerun-shared-ci"

// stageTrackerPermissionBlock is the permission a row stands still on, nil when
// it is not that. It reads the row's own stage reason and the refusal recorded
// for its head, never prose.
func (s *Server) stageTrackerPermissionBlock(it StageTrackerItem) *permissionBlock {
	if it.Kind != "pr" {
		return nil
	}
	repo := it.Repo
	if s != nil && s.deps != nil && s.deps.Config != nil {
		repo = s.canonicalLaneRepo(it.Repo)
	}
	refusal, refused := ghpkg.CIRerunRefusedAt(repo, it.Number, it.Head)
	if it.rerunRefused {
		p := permissionBlockForStep(prstage.UnauthorizedStepRerunCI, repo, refusal.NoWay)
		return &p
	}
	if it.reasonOnOtherHead {
		return nil
	}
	reason, _ := stagelabels.HumanApprovedReason(strings.TrimSpace(it.Reason))
	if step, ok := strings.CutPrefix(reason, prstage.StageReasonUnauthorizedPrefix); ok && strings.TrimSpace(step) != "" {
		if !refused {
			refusal = ghpkg.CIRerunRefusal{}
		}
		p := permissionBlockForStep(step, repo, refusal.NoWay)
		return &p
	}
	switch strings.ToLower(reason) {
	case prstage.AutoMergeReasonForkNotEditable:
		return &permissionBlock{action: "push to this pull request's branch", repo: repo, cause: permissionCauseFork,
			unblock: []string{"ask its author to tick Allow edits by maintainers", "ask its author to push the change"}}
	case prstage.AutoMergeReasonForkWorkflowUpdate:
		return &permissionBlock{action: "update this pull request's branch", repo: repo, cause: permissionCauseForkWF,
			unblock: []string{"ask its author to merge the base branch into it"}}
	}
	return nil
}

// stageTrackerSayPermission makes a row that stands still on a missing
// permission say so on its second line and on its chevron's hover, which both
// read the outcome's line. A row that asks keeps its question's pill and
// buttons; one the hive is moving, or a person holds, is left alone.
func stageTrackerSayPermission(row *StageTrackerSimple, p *permissionBlock) {
	if row == nil || row.Outcome == nil || p == nil {
		return
	}
	switch row.Outcome.State {
	case string(askpolicy.StateAsks):
		row.Outcome.Line, row.WhyFull = p.sentence(), p.sentence()
		if short := delegatedecision.CapitalizeFirst(p.short()) + "."; len(short) <= simpleWhyMax {
			row.Why = short
		}
	case string(askpolicy.StateOwnerWait), string(askpolicy.StateStuck):
		row.Outcome.Line, row.Why, row.WhyFull = p.sentence(), p.sentence(), ""
	}
}
