package scheduler

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Mode-dependent seam text (hivecommons/hive#20036).
//
// The work-source, in-progress claim and closing seams are added to every kick
// and stay unconditional (#12134). What they tell the agent to do must still
// be something its mode can do: the issue-request relay refuses issue,
// comment, claim, close and label requests below ISSUES_ONLY
// (crux/agent/manager_modes.go, CanCreateIssues), and the PR and push relays
// refuse below ISSUES_AND_PRS (CanPush). An ADVISORY agent told to "file
// issues/PRs" or to "run hive-open-issue claim" spends turns on refused calls
// and reports its work as blocked. So the seams stay, and only their wording
// follows the mode the relays check.

// supervisorRole is the role whose shipped policies (supervisor-nogithub.md,
// supervisor-advisory.md) forbid all GitHub use.
const supervisorRole = "supervisor"

// inProgressClaimRuleIssuesOnly is the claim seam for an ISSUES_ONLY agent.
// It may file and comment on issues but cannot push, so it never starts a fix
// and never sends the claim request that marks one as started.
const inProgressClaimRuleIssuesOnly = "Your mode can file and comment on issues but cannot push or open PRs, so you do not implement fixes and you do not claim issues: never mark an issue from your list as started. Triage, verify and report on it through the issue relay as your policy describes; the agent that implements the fix marks the start. Issues already labelled `hive/in-progress` or `claimed` are someone else's: leave them alone."

// inProgressClaimRuleAdvisory is the claim seam for an ADVISORY agent, which
// can make no GitHub write at all.
//
// It does not forbid comments: an ADVISORY agent with the `converse`
// capability may comment directly (crux/proxy/rules.go), and its policy says
// when to.
const inProgressClaimRuleAdvisory = "Your mode cannot file, claim, label or close issues, and you do not implement fixes: never mark an issue from your list as started. Record what you find in an advisory bead; an agent whose mode allows it acts on the issue."

// concreteKickClosingInstructionIssuesOnly / concreteKickClosingInstructionAdvisory
// are the closing seam for the two modes that cannot open PRs. Each keeps the
// "Begin now:" lead and the no-human line that addConcreteKickClosingInstruction
// keys on.
const (
	concreteKickClosingInstructionIssuesOnly = "Begin now: pick the authorized repo you covered least recently and do your role's work there this session, filing issues through the hive relays as documented above. Your mode cannot push or open PRs, so do not implement fixes. Do not ask for clarification: no human is attached to this session; if something is ambiguous, make the conservative choice and note it in your output."
	concreteKickClosingInstructionAdvisory   = "Begin now: pick the authorized repo you covered least recently and do your role's work there this session, recording each finding in an advisory bead. Your mode cannot file issues, claim them, apply labels or open PRs, so do not try. Do not ask for clarification: no human is attached to this session; if something is ambiguous, make the conservative choice and note it in your output."
	concreteKickClosingInstructionNoGitHub   = "Begin now: do your role's work this session from the bead store and the hive's own state, recording each new or changed finding in an advisory bead; if an open bead already covers a finding, update that bead instead of writing a duplicate. When the pass is done, reply with the summary and stop. You have no GitHub access: do not run GitHub commands or open issues, comments, labels or PRs. Do not ask for clarification: no human is attached to this session; if something is ambiguous, make the conservative choice and note it in your output."
	concreteKickClosingInstructionNoForge    = "Begin now: do your role's work this session from the bead store and the hive's own state, recording each new or changed finding in an advisory bead; if an open bead already covers a finding, update that bead instead of writing a duplicate. When the pass is done, reply with the summary and stop. This is a Forgejo-only hive and you have no forge access: do not run `gh`, `hive-gh`, `hive-clone`, `hive-open-issue` or `hive-push-branch`, or open issues, comments, labels or PRs. Do not ask for clarification: no human is attached to this session; if something is ambiguous, make the conservative choice and note it in your output."
)

// governorWorkSourceRuleNoGitHub is the work-source seam for an agent whose
// policy forbids every GitHub call (#20038). It names no GitHub command, so an
// agent cannot read it as a hint to use one.
const governorWorkSourceRuleNoGitHub = "This kick lists no PRs or issues, and you have no GitHub access: do not run `gh` or any other GitHub command to find or read work. Work from the bead store and the hive's own state as your policy describes."

// governorWorkSourceRuleNoForge is the no-access seam for a Forgejo-only hive.
const governorWorkSourceRuleNoForge = "This kick lists no PRs or issues. Every repository of this hive is on Forgejo, and you have no forge access: do not run `gh`, `hive-gh`, `hive-clone`, `hive-open-issue` or `hive-push-branch` to find or read work. Work from the bead store and the hive's own state as your policy describes."

// governorWorkSourceRuleForgejo is the work-source seam for a hive whose
// repos are all on Forgejo (#20222). Such a hive has no GitHub client, so
// `gh` cannot read anything there, and an agent told only about it never
// learns that the clone relay (hive-clone, forge_clone_relay.go), the push
// relay (hive-push-branch) and the read relay behind `hive-gh pr view`,
// `issue view` and `pr checks` (forge_read_relay.go, #20230) and `pr
// reviews`, `pr comments`, `issue comments` and `run view --log` (#20277)
// exist, nor that the forge request relay posts a comment through
// `hive-open-issue comment` (#20283). It names those tools instead, and says
// which `hive-review` form is served: the forge relay records a verdict
// (`--record-verdict`, #20292) and posts a review (`--approve`,
// `--request-changes`, `--comment` and thread replies, #22074), rejecting
// only `--resolve-thread`. It also names the claim, close and edit-pr
// requests, and the merge request (`hive-merge`, #22074) in the
// `--repo <owner/repo> --number <N>` form bin/hive-merge.sh parses (#22216).
const governorWorkSourceRuleForgejo = "The PRs/issues for this kick are listed in this prompt by the governor, and every repository of this hive is on Forgejo. `gh` has no Forgejo equivalent: do not run it, and do not call the Forgejo API or `git clone` a private repo directly, since you hold no forge credential. To read one pull request or issue run `hive-gh pr view <N> --repo <owner/repo>`, `hive-gh issue view <N> --repo <owner/repo>` or `hive-gh pr checks <N> --repo <owner/repo>`; the hive's read relay answers these with the compact JSON keys used on GitHub, except that it has no `mergeStateStatus`, `reviewDecision`, diff stats, `stateReason` or `milestone`. Read a pull request's reviews (reviewer, state, commit and inline comments) with `hive-gh pr reviews <N> --repo <owner/repo>`, the comments of a pull request or issue with `hive-gh pr comments <N> --repo <owner/repo>` or `hive-gh issue comments <N> --repo <owner/repo>`, and the log of a Forgejo Actions run with `hive-gh run view <run-id> --log --repo <owner/repo>` (or `--log-failed` for the failed jobs only, or `hive-gh run view --job <job-id> --log --repo <owner/repo>`); each answers with JSON, and a job's log is cut to its last 256 KiB. No other `hive-gh` verb works on Forgejo. For a checkout run `hive-clone --repo <owner/repo> [--pr <N>]`; the hive's clone relay fetches the repo and checks out its default branch. With `--pr <N>` the pull request's head arrives as the read-only ref `refs/hive/pull/<N>/head`: read its commits and diff with `git log` / `git diff origin/<base>...refs/hive/pull/<N>/head` (use the PR's base branch for `<base>`), or check it out detached. To update a checkout run `hive-clone --repo <owner/repo> --fetch [--pr <N>]` instead of `git fetch origin`. Of a pull request you can read what this prompt lists, its state, CI checks, reviews, comments and job logs through `hive-gh`, and its commits and diff through that checkout. When your mode allows a comment, publish a review, finding or status note on a pull request or issue with `hive-open-issue comment <N> --repo <owner/repo> --body-file <path>`, which the hive's forge request relay posts; take up an issue with `hive-open-issue claim <N> --repo <owner/repo>`, close one you verified with `hive-open-issue close <N> --repo <owner/repo>`, and correct the title or body of a pull request the hive opened with `hive-open-issue edit-pr <N> --repo <owner/repo>`. A formal review is served too: `hive-review <N> --repo <owner/repo> --approve`, `--request-changes --body-file <path>` or `--comment --body-file <path>` posts it through the relay, and `--comment --thread <id>` replies in one of the hive's review threads (the thread ids are the `id` fields of `hive-gh pr reviews <N> --repo <owner/repo>` output); `--resolve-thread` is not served on a forge-only hive, so resolve the thread in the forge's web UI or leave it for a human. When your mode allows a merge, ask for it with `hive-merge --repo <owner/repo> --number <N> --expect-sha <sha>`: the relay lands only a change request the governor listed merge-eligible, at the head it reviewed. After posting a review or comment, record your verdict for the head you reviewed with `hive-review <N> --repo <owner/repo> --record-verdict --verdict-file <path>`, which writes nothing to the forge. When your mode allows a push, publish a topic branch with `hive-push-branch --repo <owner/repo> [--branch <name>]`, never a direct `git push`. This paragraph overrides your role policy below: where it tells you to run `gh`, `gh api`, `hive-review --resolve-thread` or any `hive-gh` verb other than the reads above (for example to list or search), that step does not apply on this hive; use those reads, the checkout and this prompt instead, and record what you could not read in your output rather than reporting a GitHub token or operator fault."

// hiveOnForgejoOnly reports whether every repo of the hive resolves to
// Forgejo: config.AllReposOffGitHub holds, project.forge is Forgejo and no
// repo_policies override moves a repo to another forge. The clone relay
// serves Forgejo repos only, so a GitLab or Gitea hive is not one. A mixed
// hive keeps the GitHub text.
func (s *Scheduler) hiveOnForgejoOnly() bool {
	if s.cfg == nil || !s.cfg.AllReposOffGitHub() || s.cfg.Project.ForgeKind() != config.ForgeForgejo {
		return false
	}
	for _, repo := range s.cfg.Project.Repos {
		if s.cfg.ForgeKindForRepo(repo) != config.ForgeForgejo {
			return false
		}
	}
	return true
}

// kickWriteMode is the GitHub mode the relays check for this agent: the
// configured mode (tools-derived when set, as agentEffectiveMode resolves it),
// else the ACMM default table the agent manager falls back to
// (crux/agent/manager_modes.go agentMode). An unset ACMM level resolves as the
// default table's lowest tier, which is what the manager does too.
func (s *Scheduler) kickWriteMode(agentName string) crux.AgentMode {
	if configured := s.configuredAgentMode(agentName); configured != "" {
		if parsed, ok := crux.ParseAgentMode(configured); ok {
			return parsed
		}
	}
	return crux.DefaultAgentMode(agentName, s.cfg.ACMMLevelOrZero())
}

// kickWriteModeFor is kickWriteMode for a kick whose target repository is
// known (a repo-scoped kick's cadence target; "" otherwise). A repository a
// repo policy holds below the hive's ACMM level is written at its own level:
// the PR and issue relays cap the agent at the repository's level default
// (Config.PRRepoPolicyRefusal / IssueRepoPolicyRefusal,
// hivecommons/hive#28677), so the seam wording follows the lower of the
// agent's own mode and that cap — whatever the rest of the kick says, that is
// what the relays enforce there. A repository without a lower override, and a
// fleet-wide kick, keep the hive-level answer.
func (s *Scheduler) kickWriteModeFor(agentName, repo string) crux.AgentMode {
	mode := s.kickWriteMode(agentName)
	if s.cfg == nil || strings.TrimSpace(repo) == "" {
		return mode
	}
	hive := s.cfg.ACMMLevelOrZero()
	if hive <= 0 {
		return mode
	}
	level := s.cfg.EffectiveACMMLevelForRepo(repo)
	if level <= 0 || level >= hive {
		return mode
	}
	if capped := crux.DefaultAgentMode(agentName, level); capped < mode {
		return capped
	}
	return mode
}

// heldReposBelowHiveSection renders the kick's carve-out for repositories a
// repo policy holds below the hive's ACMM level (hivecommons/hive#28677): the
// per-agent seams above describe the hive's level, and without this block an
// agent that may open pull requests at the hive's level is told it may open
// them everywhere — then the relays refuse in every held repository and the
// agent burns turns on refused calls. One line per held repository the agent
// serves, saying what the agent's mode at THAT level may do there. Semi-static
// like AUTHORIZED REPOS: it changes when the operator changes a repo policy,
// not per kick, so it keeps the kick's cacheable prefix cacheable.
func (s *Scheduler) heldReposBelowHiveSection(agentName string) string {
	if s.cfg == nil {
		return ""
	}
	hive := s.cfg.ACMMLevelOrZero()
	if hive <= 0 {
		return ""
	}
	active, _ := s.activeReposForAgent(agentName)
	var lines []string
	for _, repo := range active {
		level := s.cfg.EffectiveACMMLevelForRepo(repo)
		if level <= 0 || level >= hive {
			continue
		}
		full := config.QualifyRepo(s.cfg.Project.Org, repo)
		lines = append(lines, fmt.Sprintf("  %s — held at ACMM L%d: %s\n", full, level, s.heldRepoCapabilitySentence(agentName, repo, level)))
	}
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("REPOS HELD BELOW THE HIVE'S LEVEL: this hive runs at ACMM L%d, but a repository policy holds the repositories below lower, and the write relays enforce the level in force THERE, not the hive's. Whatever the rest of this kick says you may do, these limits win:\n", hive))
	for _, line := range lines {
		b.WriteString(line)
	}
	return strings.TrimRight(b.String(), "\n")
}

// heldRepoCapabilitySentence is the one-line statement of what agentName may
// do in a repository held at level, as the relays enforce it there. The mode
// is the lower of the agent's own and the repository's level default
// (kickWriteModeFor), so a configured mode cannot lift the repository's cap.
func (s *Scheduler) heldRepoCapabilitySentence(agentName, repo string, level int) string {
	mode := s.kickWriteModeFor(agentName, repo)
	switch {
	case mode.CanPush():
		if level >= holdGatedACMMMinLevel && level <= holdGatedACMMMaxLevel {
			return fmt.Sprintf("you may open pull requests there, and each one carries `%s`, so green CI does not merge it — it merges after a maintainer reviews it and removes that label.", github.ReadyForReviewLabelName())
		}
		return "you may open pull requests there as elsewhere."
	case mode.CanCreateIssues():
		return "your mode there is ISSUES_ONLY — you may file and comment on issues but not open pull requests or push; do not run `hive-open-pr`, `gh pr create` or `git push` there: the relays refuse."
	default:
		return "your mode there is ADVISORY — you cannot file issues, open pull requests or push; record findings in an advisory bead instead, and do not run `hive-open-issue`, `hive-open-pr`, `gh pr create` or `git push` there: the relays refuse."
	}
}

// configuredAgentMode is the agent's `mode:` exactly as the agent manager
// reads it (Manager.agentMode): the configured string, with no tools-derived
// override, because the relays and the .hive-mode file ignore `tools:` too.
func (s *Scheduler) configuredAgentMode(agentName string) string {
	if s.cfg == nil {
		return ""
	}
	agentCfg, ok := s.cfg.Agents[agentName]
	if !ok {
		agentCfg, ok = s.cfg.Agents[s.cfg.BaseAgentName(agentName)]
	}
	if !ok {
		return ""
	}
	return agentCfg.Mode
}

// ghAuthNoPushNote replaces the PR-opening and push guidance of ${GH_AUTH}
// for an agent whose mode cannot push (#20039): the push and PR relays refuse
// it, so telling it how to open a PR only invites refused calls.
const ghAuthNoPushNote = "- Your mode cannot push or open PRs: the push and PR relays refuse it. Do not run `hive-open-pr`, `gh pr create` or `git push`.\n"

// ghAuthInstructionsFor is ghAuthInstructions for one agent's mode at the
// hive's level. A mode that can push gets the full block; a lower mode gets it
// without the PR-opening, PR-title and push bullets. It stays at the hive's
// level on purpose: it is a template variable rendered into the agent's
// cacheable prefix, so it cannot follow one kick's target repository; the
// held-repositories section (heldReposBelowHiveSection) carries the per-repo
// carve-out instead (hivecommons/hive#28677).
func (s *Scheduler) ghAuthInstructionsFor(agentName string) string {
	block := s.ghAuthInstructions()
	if s.kickWriteMode(agentName).CanPush() {
		return block
	}
	start := strings.Index(block, ghAuthPRBulletStart)
	end := strings.Index(block, ghAuthGhCLIBulletStart)
	if start < 0 || end <= start {
		return block
	}
	return block[:start] + ghAuthNoPushNote + block[end:]
}

// The bullets of ghAuthInstructions that ghAuthInstructionsFor cuts for an
// agent that cannot push: from the PR-opening bullet up to the gh CLI bullet.
const (
	ghAuthPRBulletStart    = "- To OPEN A PULL REQUEST"
	ghAuthGhCLIBulletStart = "- gh CLI:"
)

// isNoGitHubAgent reports whether the agent is the ADVISORY supervisor, whose
// shipped policies forbid every GitHub call. Hive has no per-agent "no GitHub"
// setting, so the role selects it, guarded by the mode: a supervisor an
// operator promotes to a writing mode gets the ordinary text.
func (s *Scheduler) isNoGitHubAgent(agentName string) bool {
	if s.cfg == nil {
		return false
	}
	return s.agentRole(agentName) == supervisorRole && !s.kickWriteMode(agentName).CanCreateIssues()
}

// governorWorkSourceRuleFor returns the work-source seam text for the agent.
func (s *Scheduler) governorWorkSourceRuleFor(agentName string) string {
	if s.isNoGitHubAgent(agentName) {
		if s.hiveOnForgejoOnly() {
			return governorWorkSourceRuleNoForge
		}
		return governorWorkSourceRuleNoGitHub
	}
	if s.hiveOnForgejoOnly() {
		return governorWorkSourceRuleForgejo
	}
	return governorWorkSourceRule
}

// inProgressClaimRuleFor returns the claim seam text for the agent's mode.
// repo is the kick's target repository when the kick is repo-scoped (""
// otherwise): a repository held below the hive's ACMM level is written at its
// own level (hivecommons/hive#28677), so a repo-scoped kick follows the level
// in force there.
func (s *Scheduler) inProgressClaimRuleFor(agentName, repo string) string {
	mode := s.kickWriteModeFor(agentName, repo)
	switch {
	case mode.CanPush():
		return inProgressClaimRule
	case mode.CanCreateIssues():
		return inProgressClaimRuleIssuesOnly
	default:
		return inProgressClaimRuleAdvisory
	}
}

// concreteKickClosingInstructionFor returns the closing seam text for the
// agent's mode. repo is as in inProgressClaimRuleFor.
func (s *Scheduler) concreteKickClosingInstructionFor(agentName, repo string) string {
	if s.isNoGitHubAgent(agentName) {
		if s.hiveOnForgejoOnly() {
			return concreteKickClosingInstructionNoForge
		}
		return concreteKickClosingInstructionNoGitHub
	}
	mode := s.kickWriteModeFor(agentName, repo)
	switch {
	case mode.CanPush():
		return concreteKickClosingInstruction
	case mode.CanCreateIssues():
		return concreteKickClosingInstructionIssuesOnly
	default:
		return concreteKickClosingInstructionAdvisory
	}
}

// hiveHoldsAgentPRs reports whether this hive's ACMM level gates every agent
// PR on a maintainer: at L3-L5 the PR-request watcher labels each new agent PR
// with the ready-for-review gate label (cmd/hive shouldHoldAgentPR), and that
// label blocks the merge like `hold` until a person removes it (#20044). The
// red-team lane is held at every level.
func (s *Scheduler) hiveHoldsAgentPRs(agentName string) bool {
	return s.hiveHoldsAgentPRsAt(agentName, "")
}

// hiveHoldsAgentPRsAt is hiveHoldsAgentPRs for a kick whose target repository
// is known: a repository held below the hive's level is written at its own
// level (hivecommons/hive#28677), so the hold gate there follows the
// repository's level, as cmd/hive's shouldHoldAgentPR labeling does.
func (s *Scheduler) hiveHoldsAgentPRsAt(agentName, repo string) bool {
	if s.cfg == nil {
		return false
	}
	if s.cfg.IsRedTeamAgent(agentName) {
		return true
	}
	level := s.cfg.ACMMLevelOrZero()
	if repo != "" {
		if forRepo := s.cfg.EffectiveACMMLevelForRepo(repo); forRepo > 0 {
			level = forRepo
		}
	}
	return level >= holdGatedACMMMinLevel && level <= holdGatedACMMMaxLevel
}

// mergeAfterGreenSentence says what happens to the agent's PR once its checks
// pass. At hold-gated levels green CI does not merge it; elsewhere the sweep
// does.
func (s *Scheduler) mergeAfterGreenSentence(agentName string) string {
	return s.mergeAfterGreenSentenceFor(agentName, "")
}

// mergeAfterGreenSentenceFor is mergeAfterGreenSentence for a kick whose
// target repository is known (hivecommons/hive#28677): the sentence follows
// the level in force there.
func (s *Scheduler) mergeAfterGreenSentenceFor(agentName, repo string) string {
	if s.hiveHoldsAgentPRsAt(agentName, repo) {
		return fmt.Sprintf("at this level the hive labels every agent PR `%s`, so green CI does not merge it: it merges after a maintainer reviews it and removes that label", github.ReadyForReviewLabelName())
	}
	return redPRFixMergeAfterGreenDefault
}

// reviewerLaneMergeAfterGreen is the reviewer lane's version of the same
// clause, for a PR it repaired. heldRepoRows is true when the lane's work
// list carries a pull request in a repository this hive holds at a
// hold-gated level below its own (hivecommons/hive#28677): such a PR carries
// the ready-for-review label even when the hive's level would merge it.
func (s *Scheduler) reviewerLaneMergeAfterGreen(agentName string, heldRepoRows bool) string {
	if s.hiveHoldsAgentPRs(agentName) {
		return fmt.Sprintf("at this level the PR carries `%s`, so green CI does not merge it: it merges after a maintainer reviews it and removes that label", github.ReadyForReviewLabelName())
	}
	if heldRepoRows {
		return fmt.Sprintf("a PR you repaired in a repository this hive holds below its level carries `%s`, so green CI does not merge it: it merges after a maintainer reviews it and removes that label; the sweep merges every other green PR", github.ReadyForReviewLabelName())
	}
	return "the automerge sweep merges it the moment its checks are green"
}
