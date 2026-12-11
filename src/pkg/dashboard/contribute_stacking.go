package dashboard

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/convergence"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/worksource"
)

// Active stacking in contributor-relay selection (hivecommons/hive#22903,
// part of #22840).
//
// With the stacked-PRs mode dependent or family for a repository, the
// relay runs the scheduler's stack planners (scheduler.PlanRelayStacks) over
// one selection pass, so contributor sessions get the same stacked offers the
// hive's own agents get from a kick:
//
//   - a candidate refused ONLY for open GitHub "blocked by" edges (no bead
//     ledger edge, nothing unknown) stays a candidate for the pass and is
//     offered when the planner gives it a layer on its blocker's open PR;
//     otherwise it is dropped exactly as before;
//   - family siblings are offered one at a time as consecutive layers; a
//     sibling another session or agent is working (a relay lease or an issue
//     claim) without an open layer PR yet holds the family;
//   - while main is red, new work is offered as a layer on the fix-main PR.
//
// A planned task's prompt bases the work on the prerequisite's head branch
// and carries the plan's instruction (`Stacked on #N`, never push to #N's
// branch). Only GitHub issues on a GitHub forge take part; external
// execution items and bundle roots are offered as before.
//
// Ownership: a prerequisite is the hive's own when it is App-authored or the
// hub's relay stack record names it (ghpkg.RelayStackRecord). The record is
// written here, at task_complete, for a verified PR that is open and from a
// branch in the repository itself (recordRelayBuiltPR).
//
// Mode off for every repository: nothing here runs, the native-stack probe
// is never asked, and the offer is byte-identical.

// filterStackHold counts candidates held by the stack planners this pass.
const filterStackHold = "stack_hold"

// relayStackNativeProbeTimeout bounds the (hourly cached) native-stack probe
// a selection pass may trigger.
const relayStackNativeProbeTimeout = 5 * time.Second

// relayStackPolicy is governor.stacked_prs for repo; the zero policy (mode
// off) without a config.
func (h *ContributeWSHub) relayStackPolicy(repo string) config.StackedPRsPolicy {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.StackedPRsPolicy{}
	}
	return h.server.deps.Config.Governor.StackedPRsPolicyFor(repo)
}

// relayStackingOn reports whether repo builds stacks.
func (h *ContributeWSHub) relayStackingOn(repo string) bool {
	return scheduler.StackActive(h.relayStackPolicy(repo).Mode)
}

// relayStackableRef reports whether a candidate can take part in stacking:
// a GitHub issue on a GitHub forge, no external engine.
func relayStackableRef(ref worksource.Ref, forge, extEngine string) bool {
	return ref.IsGitHubIssue() && (ref.SourceType == "" || ref.SourceType == "github") &&
		(forge == "" || forge == config.ForgeGitHub) && extEngine == ""
}

// onlyNativeBlockers reports whether decision withheld the candidate only
// for its open GitHub blocked-by edges: waiting for dependencies, and every
// blocker is one of deps' unresolved native edges. A bead-ledger edge or an
// unknown dependency keeps today's hold.
func onlyNativeBlockers(decision contributorAdmissionDecision, deps []ghpkg.IssueDependency) bool {
	if decision.admitted || decision.reason != contributorAdmissionReasonDependencyBlocked ||
		decision.convergence.Reason != convergence.ReasonWaitingForDependency || len(decision.convergence.Blockers) == 0 {
		return false
	}
	open := map[string]bool{}
	for _, d := range deps {
		if k := strings.TrimSpace(d.Key); k != "" && !d.Resolved {
			open[k] = true
		}
	}
	for _, b := range decision.convergence.Blockers {
		if !open[strings.TrimSpace(b)] {
			return false
		}
	}
	return true
}

// relayStackFamilyKey names a family for the in-flight index.
func relayStackFamilyKey(repo string, root int) string {
	return strings.ToLower(worksource.Ref{Repo: repo, Number: root}.Key())
}

// relayStackView builds the planners' view from the status snapshot.
func (h *ContributeWSHub) relayStackView(repos []FrontendRepo, inFlight map[string][]int) scheduler.RelayStackView {
	prs := map[string][]ghpkg.PullRequest{}
	red := map[string]*ghpkg.RedMainFact{}
	for _, repo := range repos {
		key := strings.ToLower(repo.Full)
		for _, raw := range repo.OpenPrs {
			if entry, ok := frontendPullRequest(raw); ok {
				pr := entry.pr
				if strings.TrimSpace(pr.Repo) == "" {
					pr.Repo = repo.Full
				}
				prs[key] = append(prs[key], pr)
			}
		}
		if repo.RedMain != nil {
			red[key] = repo.RedMain
		}
	}
	var record *ghpkg.RelayStackRecord
	var client *ghpkg.Client
	if h.server != nil && h.server.deps != nil {
		client = h.server.deps.GHClient
		record = client.RelayStackRecord()
	}
	return scheduler.RelayStackView{
		Policy:  h.relayStackPolicy,
		PRs:     func(repo string) []ghpkg.PullRequest { return prs[strings.ToLower(repo)] },
		RedMain: func(repo string) *ghpkg.RedMainFact { return red[strings.ToLower(repo)] },
		Native: func() bool {
			if h.relayNativeStacks != nil {
				return h.relayNativeStacks()
			}
			if client == nil {
				return false
			}
			ctx, cancel := context.WithTimeout(context.Background(), relayStackNativeProbeTimeout)
			defer cancel()
			return client.NativeStacksSupported(ctx)
		},
		Owned: func(pr ghpkg.PullRequest) bool { return record.OwnsPR(pr) },
		InFlight: func(repo string, root int) []int {
			return inFlight[relayStackFamilyKey(repo, root)]
		},
	}
}

// relayStackBranchRe is the branch-name shape a stacked base may have
// before the relay prompt names it in git and gh commands: the prompt's
// release-line guard (taskBaseBranchForIssue) never takes a PR head, so the
// stack base is checked here instead.
var relayStackBranchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)

// relayStackBaseSafe reports whether plan's base branch may be written into
// a prompt: empty (a family bottom layer on the default branch) or a plain
// branch name with no "..", no trailing "/" or ".lock".
func relayStackBaseSafe(plan scheduler.StackLayerPlan) bool {
	base := plan.BaseBranch()
	if base == "" {
		return true
	}
	return relayStackBranchRe.MatchString(base) && !strings.Contains(base, "..") &&
		!strings.HasSuffix(base, "/") && !strings.HasSuffix(base, ".lock")
}

// relayStackPromptSection is the stacked-dispatch block appended to a
// planned task's prompt. For a layer on a prerequisite it replaces the
// prompt's base-branch instruction with the prerequisite's head.
func relayStackPromptSection(plan scheduler.StackLayerPlan) string {
	var b strings.Builder
	b.WriteString("\n\n")
	b.WriteString(plan.RelayInstruction())
	if base := plan.BaseBranch(); base != "" {
		fmt.Fprintf(&b, " This stacked base replaces the base-branch instruction above: run 'git fetch upstream', "+
			"start your work branch with 'git checkout -b <your-branch> upstream/%s', open the PR with "+
			"'gh pr create --base %s', and confirm before you report done that the PR's base is '%s'. "+
			"Never push to '%s' itself.", base, base, base, base)
	}
	b.WriteString("\n")
	return b.String()
}

// recordRelayBuiltPR writes a verified contributor PR to the relay stack
// record, so it can be a stack prerequisite (#22903). Only an issue task on
// GitHub in a repository that builds stacks, whose PR is open, targets the
// task's repo and comes from a branch in that same repository (never a
// fork, never the GraphQL fallback's unknown head) is recorded. Best-effort:
// a failure only means the PR is not trusted for stacking.
func (h *ContributeWSHub) recordRelayBuiltPR(task *WSTaskAssign, prURL, username string, v ghpkg.PRVerification) {
	if task == nil || !v.Verified || task.Kind != "issue" || task.Number <= 0 || username == "" {
		return
	}
	if task.SourceType != "" && task.SourceType != "github" {
		return
	}
	if f := strings.TrimSpace(task.Forge); f != "" && f != config.ForgeGitHub {
		return
	}
	if !h.relayStackingOn(task.Repo) {
		return
	}
	if !strings.EqualFold(v.State, "open") || v.Merged || strings.TrimSpace(v.HeadRef) == "" ||
		v.HeadRepo == "" || !strings.EqualFold(v.HeadRepo, v.BaseRepo) {
		return
	}
	ref, err := ghpkg.ParsePRURL(prURL)
	if err != nil || !strings.EqualFold(ref.FullName(), v.BaseRepo) {
		return
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return
	}
	record := h.server.deps.GHClient.RelayStackRecord()
	if record == nil {
		return
	}
	if err := record.Remember(ghpkg.RelayBuiltPR{
		Repo: v.BaseRepo, Number: ref.Number, Head: v.HeadRef, Login: username, Issue: task.Number, At: time.Now().UTC(),
	}); err != nil {
		h.logger.Warn("[contribute-ws] relay PR not recorded as a stack prerequisite",
			"repo", task.Repo, "pr_url", prURL, "username", username, "error", err.Error())
		return
	}
	h.logger.Info("[contribute-ws] relay PR recorded as a stack prerequisite",
		"repo", task.Repo, "pr_url", prURL, "head", v.HeadRef, "username", username)
}
