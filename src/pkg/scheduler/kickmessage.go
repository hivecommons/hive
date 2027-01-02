package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/classify"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/decisionpolicy"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/promptsrc"
	"github.com/hivecommons/hive/pkg/spekmarker"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/upstreamwatch"
)

func (s *Scheduler) formatIssueList(issues []github.Issue) string {
	out, _ := s.formatIssueListWithPolicy(issues)
	return out
}

func hasIssueLabel(labels []string, want string) bool {
	for _, label := range labels {
		if strings.EqualFold(strings.TrimSpace(label), want) {
			return true
		}
	}
	return false
}

// upstreamPortDiffURL is the "port this" handoff (hivecommons/hive#9969): for
// an issue the upstream watch filed — one carrying the configured
// upstream-port label AND the hidden `<!-- upstream-ref: owner/repo#123 -->`
// marker RenderIssue embeds — it returns the upstream pull request's `.diff`
// URL so the fixer that picks the issue up starts with the patch in its kick
// context instead of hunting for it.
//
// It is derived, never trusted: the URL is rebuilt from a validated
// owner/repo#number marker, so an issue body cannot inject a link of its own.
// Empty for every other issue, for a release marker (no diff exists), and when
// no repo configures the label.
func (s *Scheduler) upstreamPortDiffURL(issue github.Issue) string {
	if s == nil || s.cfg == nil || len(s.cfg.UpstreamWatch.Repos) == 0 || issue.Body == "" {
		return ""
	}
	if !hasAnyIssueLabel(issue.Labels, s.upstreamPortLabels()) {
		return ""
	}
	ref, ok := upstreamwatch.ParseMarkerRef(issue.Body)
	if !ok {
		return ""
	}
	return upstreamwatch.MarkerDiffURL(ref)
}

// spekPublishedContext is the Spek hand-off block for an issue carrying the
// publish marker (pkg/spekmarker, spektacular#114): the RFC link and the spek
// name/artifact id, so the fixer builds against the spek's acceptance
// criteria and links its PR to this child with a closing keyword. Values are
// the parsed marker's own — the RFC URL only survives parsing as http(s) —
// never free text from the body. Empty for every other issue.
func spekPublishedContext(issue github.Issue) string {
	m, ok := spekmarker.Parse(issue.Body)
	if !ok {
		return ""
	}
	var b strings.Builder
	b.WriteString("    ↳ specified by Spek: ")
	if m.RFC != "" {
		b.WriteString("RFC " + m.RFC + " ")
	}
	fmt.Fprintf(&b, "(spek %s, artifact %s", m.Name, m.ArtifactID)
	if m.Task != "" {
		b.WriteString(", task " + m.Task)
	}
	b.WriteString(") — build against the spek's acceptance criteria for this slice; do not re-spec it")
	if issue.Number > 0 {
		fmt.Fprintf(&b, "; the PR body must say `Fixes #%d`", issue.Number)
	}
	b.WriteString("\n")
	return b.String()
}

func hasAnyIssueLabel(labels []string, want []string) bool {
	for _, w := range want {
		if hasIssueLabel(labels, w) {
			return true
		}
	}
	return false
}

// issueFilterNotice renders the operator's project.issue_filter as prompt text,
// or "" when no filter is configured. The filter is ENFORCED upstream at
// enumeration (github.Client.fetchIssues) — filtered issues never reach any
// kick — so this notice is informational: it tells agents WHY the list may
// look smaller than the repo's open issues and not to go hunting for the rest.
// It is prepended to every issue list (${ISSUE_LIST} in kick templates and the
// hardcoded builders alike) so no agent is ever told to look at excluded
// issues.
func (s *Scheduler) issueFilterNotice() string {
	f := s.cfg.Project.IssueFilter
	// An empty allowlist means "no label filter"; other filter parts (reporter
	// trust, hard suppress) must not render a deny-all label block.
	if len(f.RequireLabels) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("ISSUE FILTER (operator policy — already enforced; the issue list below reflects it):\n")
	b.WriteString(fmt.Sprintf("  Agents may ONLY work issues carrying at least one of these labels: %s\n",
		strings.Join(f.RequireLabels, ", ")))
	b.WriteString("  ⛔ Do NOT pick up, plan, or open PRs for issues outside this list, even if you find them by listing the repo yourself.\n")
	return b.String()
}

// breakdownContext marks a parent whose earlier breakdown still has open
// children (hivecommons/hive#21062), so an agent works those children
// instead of splitting the parent a second time. The issue relay refuses a
// repeat breakdown either way; this line saves the session the attempt.
func breakdownContext(issue github.Issue) string {
	c := issue.Children
	if c == nil || c.Open() == 0 {
		return ""
	}
	return fmt.Sprintf("    ↳ already broken down: %d of %d sub-issues still open; work those sub-issues, do not split this issue again\n", c.Open(), c.Total)
}

// unparkDecisionKickLine renders a standing accepted un-park decision under an
// issue row in a kick (hivecommons/hive#23238). The decision text passes the
// same ioscan gate as the issue title because an option summary can originate
// from the issue body.
func (s *Scheduler) unparkDecisionKickLine(issue github.Issue) (string, bool) {
	if strings.TrimSpace(issue.UnparkDecision) == "" {
		return "", false
	}
	decisionText, verdict := s.enforceTextFrom(issue.UnparkDecision, issueSource(issue))
	failClosed := s.ioscanFailClosed() && verdict.HasCriticalInjection()
	line := github.UnparkDecisionInstruction(decisionText)
	if line == "" {
		return "", failClosed
	}
	return fmt.Sprintf("    ↳ %s\n", line), failClosed
}

func (s *Scheduler) formatIssueListWithPolicy(issues []github.Issue) (string, bool) {
	return s.formatIssueListForAgent("", issues, false)
}

// formatIssueListForAgent renders a lane's offered issues. agentName scopes
// the dispatch-time work bundling (#22364): a filing/decomposition kick to
// the scanner lane keeps every issue as its own row, while every implementing
// kick, the scanner lane included (#22685), groups same-file children of one
// root into a single work package. An empty agentName (the legacy wrapper and
// direct tests) bundles.
func (s *Scheduler) formatIssueListForAgent(agentName string, issues []github.Issue, refsOnly bool) (string, bool) {
	return s.formatIssueListLeased(agentName, issues, refsOnly, nil)
}

// scannerFilingKick reports whether this kick to the scanner lane is a
// filing/decomposition dispatch rather than an implementation one
// (hivecommons/hive#22685). The scanner lane's exemption from dispatch-time
// bundling (#22364) is scoped to exactly these kicks: a scanner whose kick
// mode cannot open PRs (kickWriteMode, the same mode the relays check) only
// files and decomposes work, so it keeps every child as its own row. A
// scanner whose mode can open PRs is dispatched to implement, so it is
// handed the same work packages every implementing lane gets. A nil config
// is the legacy stateless path and bundles, as it always has.
func (s *Scheduler) scannerFilingKick(agentName string) bool {
	if s == nil || s.cfg == nil {
		return false
	}
	return s.cfg.BaseAgentName(agentName) == "scanner" && !s.kickWriteMode(agentName).CanCreatePRs()
}

// formatIssueListLeased is formatIssueListForAgent for a kick that renews
// its lane's held work bundles (#22411): lease names the holder and the PR
// view, and a nil lease is the stateless dispatch-time bundling.
func (s *Scheduler) formatIssueListLeased(agentName string, issues []github.Issue, refsOnly bool, lease *bundleLease) (string, bool) {
	notice := s.issueFilterNotice() + s.ciPressureClaimNotice(agentName)
	if len(issues) == 0 {
		return notice + "(none)", false
	}
	var b strings.Builder
	b.WriteString(notice)
	failClosed := false
	// Dispatch-time consolidation (#22364): group same-file children of one
	// root into ONE work package before anything else partitions the list, so
	// a child blocked only by a bundle sibling is sequenced inside the
	// package instead of being deferred behind it.
	offered := issues
	var bundles []WorkBundle
	if !s.scannerFilingKick(agentName) {
		offered, bundles = s.bundleWorkPackagesLeased(issues, lease)
	}
	// #9839: an issue with an open GitHub "blocked by" dependency is not
	// ready work. It is kept out of the list an agent picks from, and named
	// once at the end with its blockers so the deferral is visible and a
	// reader can check it; when the blocker closes it is simply back.
	ready, blocked := partitionBlockedIssues(offered)
	// Active stacking (#22846): under governor.stacked_prs.mode dependent or
	// family, a blocked issue whose blocker is in an open hive PR is offered
	// now, as the next layer of that PR's native stack.
	var stackPlans map[string]stackLayerPlan
	// Family mode (#22848): the ungrouped siblings of one root are offered
	// one at a time as consecutive layers of one native stack; the others
	// wait for the layer below them.
	var familyWaiting []familyWait
	if lease != nil {
		var familyPlans map[string]stackLayerPlan
		ready, blocked, familyPlans, familyWaiting = s.planFamilyStacks(ready, blocked, lease.prs, lease.holder, lease.now)
		ready, blocked, stackPlans = s.promoteStackableBlocked(ready, blocked, lease.prs)
		// A family plan comes first: the sibling's place in its family's
		// stack decides its base.
		for k, plan := range familyPlans {
			if stackPlans == nil {
				stackPlans = map[string]stackLayerPlan{}
			}
			stackPlans[k] = plan
		}
		// While main is red, a family's bottom layer opens on the fix-main
		// PR (#22889); its upper layers stack on the family as before.
		s.baseFamilyBottomsOnFixMain(ready, stackPlans, lease)
		// While main is red (#22889), new work in that repository stacks on
		// the open hive fix-main PR instead of the red default branch.
		stackPlans = s.planRedMainStacks(ready, stackPlans, lease)
	}
	if len(ready) == 0 && (len(blocked) > 0 || len(familyWaiting) > 0) && len(bundles) == 0 {
		b.WriteString("(none ready)\n")
	}
	// A bundle is one offer anchored on its root, so it takes one cap slot
	// and sits at the root's position in the priority order.
	// Correlated work goes first (#22416): a work package outranks the
	// unrelated singles, so the cap keeps it and the agent takes it first.
	entries := bundlesFirst(bundleEntries(ready, bundles))
	shown := fairShareByRepo(entries, s.issueCap(), func(e workEntry) string { return e.entryIssue().Repo })
	s.recordFamilyLayers(shown, stackPlans, lease)
	if refsOnly {
		for _, e := range shown {
			issue := e.entryIssue()
			_, verdict := s.enforceIssueTextVerdict(issue.Title)
			failClosed = failClosed || (s.ioscanFailClosed() && verdict.HasCriticalInjection())
			_, labelsFailClosed := s.enforceLabelsWithPolicy(issue.Labels, issueSource(issue))
			failClosed = failClosed || labelsFailClosed
			if e.bundle != nil {
				b.WriteString(fmt.Sprintf("  %s (+bundle %s)\n", issueDisplayRef(issue), bundleChildRefs(*e.bundle)))
				b.WriteString(bundleDeltaLines(*e.bundle))
				continue
			}
			if plan, ok := stackPlans[issueKey(issue)]; ok {
				b.WriteString(plan.refsLine(issueDisplayRef(issue)))
				continue
			}
			b.WriteString(fmt.Sprintf("  %s\n", issueDisplayRef(issue)))
		}
		return b.String(), failClosed
	}
	b.WriteString(issuePriorityNote)
	if hasBundleEntry(shown) {
		b.WriteString(bundlePriorityNote)
	}
	for _, e := range shown {
		if e.bundle != nil {
			rendered, bundleFailClosed := s.renderWorkBundle(*e.bundle)
			failClosed = failClosed || bundleFailClosed
			b.WriteString(rendered)
			continue
		}
		issue := e.issue
		// The issue title AND labels are untrusted external text about to be
		// injected into an agent kick, and labels additionally drive classification
		// routing (pkg/classify). Gate both through ioscan (F11): a blocked
		// title/label is redacted/annotated rather than injected raw, and the block
		// is recorded to the dashboard audit log. Disabled → strict no-op
		// passthrough. Default is now ON (fail-safe).
		src := issueSource(issue)
		title, verdict := s.enforceTextFrom(issue.Title, src)
		failClosed = failClosed || (s.ioscanFailClosed() && verdict.HasCriticalInjection())
		const maxTitleRunes = 60
		if runes := []rune(title); len(runes) > maxTitleRunes {
			title = string(runes[:maxTitleRunes])
		}
		labels, labelsFailClosed := s.enforceLabelsWithPolicy(issue.Labels, src)
		failClosed = failClosed || labelsFailClosed
		b.WriteString(fmt.Sprintf("  %dm %s %s [%s] %s\n",
			issue.AgeMinutes, issueDisplayRef(issue), issuePriorityMarker(issue),
			strings.Join(labels, ","), title))
		if decisionLine, decisionFailClosed := s.unparkDecisionKickLine(issue); decisionLine != "" || decisionFailClosed {
			failClosed = failClosed || decisionFailClosed
			b.WriteString(decisionLine)
		}
		if plan, ok := stackPlans[issueKey(issue)]; ok {
			b.WriteString(plan.kickLine())
		}
		if diff := s.upstreamPortDiffURL(issue); diff != "" {
			b.WriteString(fmt.Sprintf("    ↳ upstream patch: %s — read it first, then port the change to this fork by hand; do not cherry-pick across repos\n", diff))
		}
		b.WriteString(s.upstreamPresenceContext(issue))
		if s.isUpstreamPortIssue(issue) {
			b.WriteString(fmt.Sprintf("    ↳ if you merge the upstream branch into this fork instead, title the PR `chore: sync upstream <range>` and label it `%s` so hive lands it as a merge commit, not a squash\n", github.UpstreamSyncLabel))
		}
		b.WriteString(spekPublishedContext(issue))
		b.WriteString(breakdownContext(issue))
		if hasIssueLabel(issue.Labels, stagelabels.LabelReauthored) {
			// The hive closed its own earlier PR for this issue after its
			// fixer gave up; the fresh PR is this kick's to open.
			b.WriteString("    ↳ re-authoring: the hive's earlier PR for this issue was closed as superseded after its fixer gave up; open a FRESH PR from the current base (do not reuse the old branch) and write `Supersedes #<old PR>` in the body\n")
		}
		if issue.ClaimContext != nil && issue.ClaimContext.Decision == github.ClaimDecisionReopenedAfterMerge {
			prRef := fmt.Sprintf("%s#%d", issue.ClaimContext.PRRepo, issue.ClaimContext.PRNumber)
			b.WriteString(fmt.Sprintf("    ↳ reopened after %s merged", prRef))
			if issue.ClaimContext.PRURL != "" {
				b.WriteString(fmt.Sprintf(" (%s)", issue.ClaimContext.PRURL))
			}
			b.WriteString(": that fix did not resolve it — read the reporter's reopen comment, then implement what is still missing; do NOT re-verify, re-label likely-done, or close it\n")
		}
		if issue.ClaimContext != nil && issue.ClaimContext.MergedPR {
			reason := "weakly claimed"
			if issue.ClaimContext.Reference {
				reason = "referenced without a closing keyword"
			} else if issue.ClaimContext.ExternalAuthor {
				reason = "was claimed by an external author"
			}
			prRef := fmt.Sprintf("%s#%d", issue.ClaimContext.PRRepo, issue.ClaimContext.PRNumber)
			b.WriteString(fmt.Sprintf("    ↳ merged in %s", prRef))
			if issue.ClaimContext.PRURL != "" {
				b.WriteString(fmt.Sprintf(" (%s)", issue.ClaimContext.PRURL))
			}
			if hasIssueLabel(issue.Labels, github.VerifiedOpenLabel) {
				b.WriteString(fmt.Sprintf("; already verified (%s): remaining work is confirmed — do NOT re-verify, implement the rest (no repeat of the initial verification); when nothing remains, end your note with `%s` (hive closes it, or parks it for a person to close); if the issue is filed in another repository, close it yourself with `hive-open-issue close --repo <owner/repo> <n>` once the verifying PR is merged and the change is on that repository's default branch (for a synced copy, its `.hive-sync` names the source and sha), and post one summary — never repeat \"closing left to a maintainer\"", github.VerifiedOpenLabel, github.VerificationMarker(github.VerificationVerdictComplete, issue.ClaimContext.PRNumber)))
			} else {
				b.WriteString(fmt.Sprintf("; verify once: close the issue if resolved, otherwise add only the label `%s` (hive removes %s itself; do not remove any `hive/` label), report the verification only after the label request's result says ok, and implement the remainder (hive then stops asking); end the verification note with `%s` when nothing is left (hive closes it, or parks it for a person to close) or `%s` when work remains; for an issue filed in another repository, close it yourself with `hive-open-issue close --repo <owner/repo> <n>` once the PR is merged and the change is on that repo's default branch (a synced copy names its source and sha in `.hive-sync`) and post one summary instead of leaving it to a maintainer; context: %s",
					github.VerifiedOpenLabel, github.LikelyDoneLabel, github.VerificationMarker(github.VerificationVerdictComplete, issue.ClaimContext.PRNumber), github.VerificationMarker(github.VerificationVerdictPartial, issue.ClaimContext.PRNumber), reason))
			}
			b.WriteString("\n")
		}
	}
	b.WriteString(formatBlockedIssuesNote(blocked))
	b.WriteString(formatFamilyWaitNote(familyWaiting))
	b.WriteString(s.formatFoldedTrackersNote(issues))
	return b.String(), failClosed
}

// partitionBlockedIssues splits the actionable issues into those ready to be
// offered and those with an unresolved "blocked by" dependency (#9839),
// preserving order within each.
func partitionBlockedIssues(issues []github.Issue) (ready, blocked []github.Issue) {
	for _, issue := range issues {
		if issue.IsBlocked() {
			blocked = append(blocked, issue)
		} else {
			ready = append(ready, issue)
		}
	}
	return ready, blocked
}

// maxBlockedIssuesNamed caps the blocked footer so a repo with a long
// dependency chain does not push the ready work out of the kick.
const maxBlockedIssuesNamed = 10

// formatBlockedIssuesNote renders the blocked issues as one footer line each,
// titles omitted on purpose — they are not an offer, only the reason an issue
// that exists on GitHub is missing from the list above.
func formatBlockedIssuesNote(blocked []github.Issue) string {
	if len(blocked) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("\nBlocked by open dependencies (%d, not ready — do NOT start these; they return automatically when their blockers close):\n", len(blocked)))
	for i, issue := range blocked {
		if i >= maxBlockedIssuesNamed {
			b.WriteString(fmt.Sprintf("  … and %d more\n", len(blocked)-i))
			break
		}
		b.WriteString(fmt.Sprintf("  %s blocked by %s\n", issueDisplayRef(issue), strings.Join(issue.OpenBlockers(), ", ")))
	}
	return b.String()
}

func (s *Scheduler) formatPRList(actionable *github.ActionableResult) string {
	out, _ := s.formatPRListWithPolicy(actionable)
	return out
}

func (s *Scheduler) formatPRListWithPolicy(actionable *github.ActionableResult) (string, bool) {
	return s.formatPRListWithPolicyForAgent(actionable, "", false)
}

// buildAgentListAndRoles returns a comma-separated agent list and a formatted
// role table derived from the config, so templates stay correct when agents
// are added, removed, or renamed.
func (s *Scheduler) buildAgentListAndRoles() (list, roles string) {
	var names []string
	for name := range s.cfg.EnabledAgents() {
		names = append(names, name)
	}
	list = strings.Join(names, ", ")

	var b strings.Builder
	for name, agentCfg := range s.cfg.EnabledAgents() {
		displayName := agentCfg.DisplayName
		if displayName == "" {
			displayName = name
		}
		model := agentCfg.Model
		if model == "" {
			model = "default"
		}
		b.WriteString(fmt.Sprintf("  - %s (%s, %s)\n", displayName, name, model))
	}
	roles = b.String()
	return list, roles
}

type KickMessage struct {
	Agent string
	Repo  string
	// Forge is the forge kind ("github", "gitlab", "gitea", "forgejo") the kick's repo
	// lives on: Repo's repo_policies[].forge override, else project.forge
	// (hivecommons/hive#14112). A kick with no Repo carries project.forge.
	Forge     string
	Message   string
	IssueRefs []string
	// HeadSHA is the pull-request head the kick is about, when the plan knew
	// one (review and fix kicks). Empty for issue-scoped and housekeeping
	// kicks. The governor's no-progress ledger keys on it so a new head is
	// never mistaken for the same stuck input (hivecommons/hive#22337).
	HeadSHA string

	supervisorFaults map[string]struct{}
	// reviewerLaneRows are the pull requests an adjudication kick hands the
	// in-pod adjudicator (RecordReviewerLaneKick).
	reviewerLaneRows []string
	// reviewerLaneYourTurnItems are the items that ask a person the same
	// kick hands it (RecordReviewerLaneKick).
	reviewerLaneYourTurnItems []ReviewerLaneYourTurnItem
}

func (s *Scheduler) BuildKickMessages(actionable *github.ActionableResult, agentsDue []string) []KickMessage {
	messages, _ := s.BuildKickMessagesWithSkips(actionable, agentsDue, nil)
	return messages
}

// BuildKickMessagesWithSkips also explains due targets that produced no kick,
// so the governor does not log an intentionally idle lane as a delivery attempt.
// loadSupervisorFaults is called at most once, and only for due supervisors.
// It returns a fresh set of fault identities (nil if the snapshot is unavailable).
func (s *Scheduler) BuildKickMessagesWithSkips(actionable *github.ActionableResult, agentsDue []string, loadSupervisorFaults func() map[string]struct{}) ([]KickMessage, []string) {
	s.resetClassifierBudget()
	sweepCtx, cancelSweep := classify.SweepContext(context.Background())
	classifiedIssues := classify.ClassifyAll(sweepCtx, actionable.Issues.Items)
	s.recordClassified(classifiedIssues)
	classifiedIssues = s.applyRunTriage(sweepCtx, classifiedIssues)
	classifiedIssues = s.routeWorkflowsLane(classifiedIssues)
	cancelSweep()
	s.offerQuestions(classifiedIssues)

	var messages []KickMessage
	var skipped []string
	var supervisorFaults map[string]struct{}
	for _, targetKey := range agentsDue {
		agentName, repo := config.SplitCadenceTargetKey(targetKey)
		var faults map[string]struct{}
		if (loadSupervisorFaults != nil || supervisorFaults != nil) && s.agentRole(agentName) == "supervisor" {
			if loadSupervisorFaults != nil {
				supervisorFaults = loadSupervisorFaults()
				loadSupervisorFaults = nil
			}
			faults = supervisorFaults
			if faults != nil && s.supervisorLaneIdle(targetKey, faults) {
				skipped = append(skipped, targetKey+" (supervisor fault set unchanged)")
				continue
			}
		}
		targetActionable := actionableForRepo(actionable, repo)
		targetIssues := classifiedIssues
		if repo != "" {
			targetIssues = filterIssuesByRepo(classifiedIssues, repo)
		}
		targetIssues = s.deferIssuesForCIPressure(agentName, targetKey, targetIssues)
		targetIssues = s.withoutVerdictWithheldIssues(agentName, s.withoutChurnedIssues(agentName, targetIssues))
		elideStuffed := s.dropStuffedContext(agentName)
		// The your-turn offer is read once per kick build and passed in as a
		// value: the message's list, the hold RecordReviewerLaneKick starts
		// and the hand-out it counts all come from this one slice, so a board
		// change between two reads cannot list an item the hold never covers.
		// The escalated half passes its work list the same way.
		reviewerLane := s.routesToReviewerLane(agentName)
		var yourTurnItems []ReviewerLaneYourTurnItem
		if reviewerLane {
			yourTurnItems = reviewerLaneYourTurnKickItems()
		}
		msg, idleReason := s.buildAgentMessageFor(agentName, repo, s.kickIncludesRepos(agentName), targetIssues, targetActionable, elideStuffed, yourTurnItems)
		if idleReason != "" {
			skipped = append(skipped, targetKey+" ("+idleReason+")")
			// The reviewer lane is dormant or has nothing to adjudicate
			// (#11046): skip the kick rather than spend a model turn on a
			// stand-down. Nothing is dispatched, so no LastKick is recorded
			// and no stand-down outcome marks the lane blocked; the next
			// tick checks the gates again.
			if s.logger != nil {
				s.logger.Info("reviewer-lane kick skipped: lane idle", "agent", agentName, "target", targetKey, "reason", idleReason)
			}
			continue
		}
		if msg == "" {
			skipped = append(skipped, targetKey+" (kick message withheld)")
		} else {
			// The canary is the one thing that goes AHEAD of the static
			// prefix: it is random by construction and prepended to the kick
			// (ADR-0008, pkg/ioscan/canary.go), and both properties are what
			// make it an exfiltration detector. It is opt-in
			// (ioscan.canaries), so a hive without it starts the kick at the
			// cacheable prefix; a hive with it pays one short random line.
			msg = s.addCanaryPreamble(agentName, msg)
			s.logKickSize(agentName, repo, msg, targetIssues, targetActionable)
			if elideStuffed && s.logger != nil {
				s.logger.Info("task MCP stuffed context elided", "agent", agentName, "elided_bytes", len(msg))
			}
			var laneRows []string
			if reviewerLane {
				laneRows = reviewerLaneKickRows()
			}
			messages = append(messages, KickMessage{
				Agent:     agentName,
				Repo:      repo,
				Forge:     s.cfg.ForgeKindForRepo(repo),
				Message:   msg,
				IssueRefs: issueRefsForAgent(agentName, s.kickIssueRefsFor(agentName, s.withoutBundleHeld(agentName, targetIssues, targetActionable), kickPRView(targetActionable)), s.issueCap()),

				supervisorFaults:          faults,
				reviewerLaneRows:          laneRows,
				reviewerLaneYourTurnItems: yourTurnItems,
			})
		}
	}
	return messages, skipped
}

// selectReviewModel is the cadence-kick face of
// config.ReviewModelsConfig.Select; the review swarm calls the same function
// (review.PlanDispatch), so a pool, its exclusions and its fallback mean one
// thing however the review is dispatched. The third result is true when the
// configured fallback was used; a "skip" fallback returns an empty model.
func (s *Scheduler) selectReviewModel(agentCfg config.AgentConfig, pr github.PullRequest) (string, string, bool) {
	sel := config.SelectReviewModelForRun(agentCfg.ReviewModels, pr.HiveModel, pr.HiveOrchestratorPlanner, pr.HiveOrchestratorExecutor, agentCfg.Backend, agentCfg.Model)
	if sel.Skip {
		return "", "", true
	}
	return sel.Backend, sel.Model, sel.Fallback
}

// BuildAgentMessageFromLastActionable builds a kick message for the named
// agent from the scheduler's cached actionable snapshot, classifying issues
// exactly like governor-driven kicks do. The dashboard's manual-kick path
// previously called BuildAgentMessage with a nil issue list, so every manual
// kick delivered an EMPTY work list — agents (whose policies forbid running
// gh issue list themselves) then correctly reported "nothing to do" no matter
// how deep the queue was.
func (s *Scheduler) BuildAgentMessageFromLastActionable(agentName string) string {
	s.resetClassifierBudget()
	actionable := s.GetLastActionable()
	var classified []github.Issue
	if actionable != nil {
		sweepCtx, cancelSweep := classify.SweepContext(context.Background())
		classified = classify.ClassifyAll(sweepCtx, actionable.Issues.Items)
		s.recordClassified(classified)
		classified = s.applyRunTriage(sweepCtx, classified)
		cancelSweep()
	}
	var yourTurn []ReviewerLaneYourTurnItem
	if s.routesToReviewerLane(agentName) {
		// A kick started by hand is sent as soon as it is built and reports no
		// delivery here, so its rows are held at once — the items that ask a
		// person with them, read once for the hold, the hand-out count and
		// the message's list below, so all three name the same items.
		yourTurn = reviewerLaneYourTurnKickItems()
		holdReviewerLaneRows(reviewerLaneKickRows(), agentName, time.Now())
		holdReviewerLaneYourTurn(yourTurn, agentName, time.Now())
	}
	message, _ := s.buildAgentMessageFor(agentName, "", false, classified, actionable, s.dropStuffedContext(agentName), yourTurn)
	return message
}

// buildReposSection is buildReposSectionFor with no agent: the hive-wide list.
func (s *Scheduler) buildReposSection() string { return s.buildReposSectionFor("") }

// maxIssuesPerKick / maxPRsPerKick are the DEFAULT list caps; the live values
// come from governor.kick_limits via issueCap/prCap (hivecommons/hive#7368).
// The PR cap is the one that was missing: a spoke with 302 open PRs delivered
// a 69.5 KiB kick — the PR list alone ~36 KiB, over half the prompt and 3x the
// budget documented in pkg/dashboard/prompt_history.go — and every extra
// kilobyte lengthens the terminal-typed delivery window that #7363 hangs on.
const (
	maxIssuesPerKick = config.DefaultMaxIssuesPerKick
	maxPRsPerKick    = config.DefaultMaxPRsPerKick
)

// issueCap is how many issues one kick list may carry (governor.kick_limits
// .max_issues, default maxIssuesPerKick). Nil-safe for bare test schedulers.
func (s *Scheduler) issueCap() int {
	if s == nil || s.cfg == nil {
		return maxIssuesPerKick
	}
	return s.cfg.Governor.KickLimits.IssuesPerKick()
}

// prCap is how many PRs one kick list may carry (governor.kick_limits.max_prs,
// default maxPRsPerKick). Applied to every PR list a kick renders: actionable
// PRs, stale drafts, merge-eligible, CI-failing.
func (s *Scheduler) prCap() int {
	if s == nil || s.cfg == nil {
		return maxPRsPerKick
	}
	return s.cfg.Governor.KickLimits.PRsPerKick()
}

// logKickSize emits one structured line per rendered kick with the prompt's
// byte size next to the list counts and caps that drove it (#12133). It is
// the only per-kick size telemetry: the audit line in pkg/agent carries
// message_len but not the counts, and prompt-history truncates at 32 KiB.
// Operators tune governor.kick_limits from this line, not from guesswork —
// see docs/operator-reference.md "Kick size and the list caps".
func (s *Scheduler) logKickSize(agentName, repo, msg string, issues []github.Issue, actionable *github.ActionableResult) {
	if s == nil || s.logger == nil {
		return
	}
	issueTotal, prTotal := len(issues), 0
	if actionable != nil {
		prTotal = len(s.prListItemsForAgent(actionable, s.cfg.BaseAgentName(agentName)))
	}
	s.logger.Info("kick rendered",
		"agent", agentName,
		"repo", repo,
		"kick_bytes", len(msg),
		"issues_total", issueTotal,
		"issues_listed", min(issueTotal, capOrAll(s.issueCap(), issueTotal)),
		"prs_total", prTotal,
		"prs_listed", min(prTotal, capOrAll(s.prCap(), prTotal)),
		"max_issues", s.issueCap(),
		"max_prs", s.prCap(),
	)
}

// capOrAll maps the kick_limits "0 = unlimited" convention onto a count.
func capOrAll(limit, total int) int {
	if limit <= 0 {
		return total
	}
	return limit
}

// prListOverflowLine is the explicit marker appended when a PR list was cut
// at the cap, so the agent knows the list is partial rather than complete —
// a silent slice would read as "these are all the PRs".
func prListOverflowLine(omitted, limit int) string {
	return fmt.Sprintf("  … and %d more open PRs not listed (cap %d per kick, shared evenly across repos; they return on later kicks as this list drains)\n", omitted, limit)
}

// BuildAgentMessage constructs a kick prompt for the named agent using the
// template resolution chain (config kick_template → convention → embedded → hardcoded).
func (s *Scheduler) BuildAgentMessage(agentName string, issues []github.Issue, actionable *github.ActionableResult) string {
	message, _ := s.buildAgentMessage(agentName, issues, actionable, s.dropStuffedContext(agentName))
	return message
}

// buildAgentMessage is BuildAgentMessage plus the reviewer lane's idle reason
// (reviewerLaneGate). A non-empty idleReason marks the message as a reviewer
// stand-down: BuildKickMessages drops it, and a forced kick that does render
// it gets no closing instruction to go and work a repo (#11045).
func (s *Scheduler) buildAgentMessage(agentName string, issues []github.Issue, actionable *github.ActionableResult, elideOpt ...bool) (message, idleReason string) {
	elideStuffed := false
	if len(elideOpt) > 0 {
		elideStuffed = elideOpt[0]
	}
	var yourTurn []ReviewerLaneYourTurnItem
	if strings.EqualFold(strings.TrimSpace(s.agentRole(agentName)), RoleReviewer) {
		yourTurn = reviewerLaneYourTurnKickItems()
	}
	return s.buildAgentMessageFor(agentName, "", false, issues, actionable, elideStuffed, yourTurn)
}

// kickIncludesRepos reports whether the agent's kick carries the AUTHORIZED
// REPOS block (`include_repos`, default on; outreach defaults off).
func (s *Scheduler) kickIncludesRepos(agentName string) bool {
	if agentCfg, ok := s.cfg.Agents[agentName]; ok {
		return agentCfg.ShouldIncludeRepos()
	}
	if agentCfg, ok := s.cfg.Agents[s.cfg.BaseAgentName(agentName)]; ok {
		return agentCfg.ShouldIncludeRepos()
	}
	return s.cfg.BaseAgentName(agentName) != "outreach"
}

// buildAgentMessageFor resolves the kick body through the template chain and
// then hands it to assembleKick, which wraps EVERY resolution path — config
// templates, repo-sourced prompts, embedded defaults, hardcoded fallbacks,
// scheduled kicks, and manual kicks — in the same post-resolution seams. A
// template-only fix would leave stale operator overrides vulnerable
// indefinitely (kubestellar/hive#4744), so no seam may live in a policy file.
//
// repo is the cadence target of a repo-scoped kick ("" otherwise) and
// includeRepos whether the AUTHORIZED REPOS block is rendered; both are
// semi-static and are placed by assembleKick. elideStuffed is the task MCP
// drop_stuffed_context decision: the work lists render as refs only and the
// MCP pointer says so. reviewerYourTurn is the your-turn offer the caller
// read once for its whole turn — the reviewer lane always renders exactly
// that slice and never reads the dashboard's seam again, so the message's
// list and the hold/hand-out set stay the same items. An empty slice means
// an empty offer, not "read it again"; a caller that wants the live offer
// (a one-off build) reads the seam itself before calling.
func (s *Scheduler) buildAgentMessageFor(agentName, repo string, includeRepos bool, issues []github.Issue, actionable *github.ActionableResult, elideStuffed bool, reviewerYourTurn []ReviewerLaneYourTurnItem) (message, idleReason string) {
	defer func() {
		message = s.assembleKick(kickAssembly{
			agent:        agentName,
			repo:         repo,
			includeRepos: includeRepos,
			issues:       issues,
			actionable:   actionable,
			idleReason:   idleReason,
			elideStuffed: elideStuffed,
		}, message)
	}()

	if msg, ok := s.resolveTemplatedKick(agentName, func(template string) (string, bool) {
		return s.substituteTemplateWithPolicy(template, actionable, agentName, issues, elideStuffed)
	}); ok {
		return msg, ""
	}

	baseName := s.cfg.BaseAgentName(agentName)
	// 3. Legacy hardcoded fallback (removed in Phase 4 when all agents use templates)
	s.logger.Info("no prompt template found, using hardcoded kick", "agent", agentName)
	// Role-based routing (#5480): an operator-added agent with `role: reviewer`
	// gets the escalated-PR adjudication kick regardless of its name. Checked
	// before the name switch because the lane is enabled by ROLE — the agent
	// may be named anything. The pack-defined queue "reviewer" never reaches
	// this fallback because its kick_template resolves above, which is why the
	// L5/L6 packs ship the lane as a separate template-less "adjudicator"
	// agent (hivecommons/hive#9477). A kick_template on a reviewer-role
	// agent shadows the lane.
	if strings.EqualFold(strings.TrimSpace(s.agentRole(agentName)), RoleReviewer) {
		return s.buildReviewerLaneMessageFor(agentName, actionable, reviewerYourTurn)
	}
	// The hive-doctor role is routed the same way (hivecommons/hive#24939): a
	// contributor-run doctor, or an operator-added agent carrying the role,
	// reaches the doctor contract regardless of its name.
	if s.routesToHiveDoctor(agentName) {
		return s.buildHiveDoctorMessage(agentName), ""
	}
	switch baseName {
	case "scanner":
		return s.buildScannerMessage(issues, actionable, elideStuffed), ""
	case "ci-maintainer":
		return s.buildCIMaintainerMessage(actionable), ""
	case "supervisor":
		return s.buildSupervisorMessage(actionable), ""
	case "quality":
		return s.buildQualityMessage(issues, actionable, elideStuffed), ""
	case "architect":
		return s.buildArchitectMessage(issues, actionable, elideStuffed), ""
	case "outreach":
		return s.buildOutreachMessage(actionable), ""
	case "sec-check":
		return s.buildSecCheckMessage(actionable), ""
	default:
		return s.buildGenericMessage(agentName, issues, actionable, elideStuffed), ""
	}
}

// resolveTemplatedKick walks the kick template chain — prompt_source, config
// kick_template, ACMM pack default, convention <agent>.md — and renders the
// first template that resolves through render, under the `[agent:<name>]`
// header. ok is false when no template resolves, so the caller falls back to
// its hardcoded kick. A render that fails closed yields ("", true): the kick is
// blanked, never replaced by a weaker fallback.
//
// render is the only thing that differs between a resident kick (the agent's
// work lists substituted in) and a contributor's role guidance
// (BuildAgentGuidance), so both read the same templates in the same order.
func (s *Scheduler) resolveTemplatedKick(agentName string, render func(template string) (string, bool)) (message string, ok bool) {
	return s.resolveTemplatedKickWalk(agentName, render, false)
}

// resolveTemplatedKickWalk is resolveTemplatedKick, or with probe set the
// same chain walked only to ask which template an agent resolves to
// (IssueWritingAgents): nothing is logged, a prompt_source is read from the
// resolver's cache only and never fetched (with no cached body it counts as
// a miss, as an unreachable source does at kick time), and the dangling
// kick_template fallback is not described.
func (s *Scheduler) resolveTemplatedKickWalk(agentName string, render func(template string) (string, bool), probe bool) (message string, ok bool) {
	logger := s.logger
	if probe {
		logger = slog.New(slog.DiscardHandler)
	}
	baseName := s.cfg.BaseAgentName(agentName)
	// 0. GitHub-sourced prompt: if the agent declares a prompt_source, resolve it
	//    live at kick time (with allowlist gating + graceful fallback). A miss
	//    (unset, denied, unreachable with no cache) falls through to the inline
	//    template chain below, so a bad source never blanks or crashes a kick.
	if agentCfg, ok := s.cfg.Agents[baseName]; ok && agentCfg.PromptSource.IsSet() {
		if resolver := s.gitHubPromptResolver(); resolver != nil {
			src := promptsrc.Source{
				Owner: agentCfg.PromptSource.Owner,
				Repo:  agentCfg.PromptSource.Repo,
				Path:  agentCfg.PromptSource.Path,
				Ref:   agentCfg.PromptSource.Ref,
			}
			var res promptsrc.Result
			if probe {
				res = resolver.ResolveCached(src)
			} else {
				res = resolver.Resolve(context.Background(), src)
			}
			if res.Ok && res.Body != "" {
				logger.Info("using GitHub-sourced kick prompt", "agent", agentName, "source", res.Source)
				return renderTemplatedKick(agentName, res.Body, render), true
			}
		}
	}

	// 1. Config-driven: use kick_template field if set
	if agentCfg, ok := s.cfg.Agents[baseName]; ok && agentCfg.KickTemplate != "" {
		template, source, tried := s.resolveNamedTemplate(agentCfg.KickTemplate)
		if template != "" {
			logger.Info("using config kick_template", "agent", agentName, "template", agentCfg.KickTemplate, "source", source)
			return renderTemplatedKick(agentName, template, render), true
		}
		// The configured template does not exist anywhere. Say so — with the
		// same weight the success path gets — naming what the kick falls back
		// to. Silence here is what let a dangling kick_template look like a
		// working one for the life of a spoke (hivecommons/hive#7390).
		if !probe {
			logger.Warn("config kick_template not found; falling back",
				"agent", agentName, "template", agentCfg.KickTemplate,
				"fallback", s.describeTemplateFallback(baseName),
				"paths_tried", strings.Join(tried, ", "))
		}
	}

	// 2. ACMM pack default: if acmm_level is set, use the pack's template for this agent
	if s.cfg.ACMMLevel != nil && *s.cfg.ACMMLevel > 0 {
		if pack, err := config.ACMMPackByLevel(*s.cfg.ACMMLevel); err == nil {
			for _, pa := range pack.Agents {
				if pa.Name == baseName && pa.KickTemplate != "" {
					if template := s.loadNamedTemplate(pa.KickTemplate); template != "" {
						logger.Info("using ACMM pack template", "agent", agentName, "level", *s.cfg.ACMMLevel, "template", pa.KickTemplate)
						return renderTemplatedKick(agentName, template, render), true
					}
				}
			}
		}
	}

	// 3. Convention: look for <agent>.md template file
	if template := s.loadPromptTemplate(baseName); template != "" {
		logger.Info("using prompt template for kick", "agent", agentName)
		return renderTemplatedKick(agentName, template, render), true
	}
	return "", false
}

// renderTemplatedKick renders one resolved template under the kick header; a
// render that fails closed blanks the kick.
func renderTemplatedKick(agentName, template string, render func(string) (string, bool)) string {
	body, failClosed := render(template)
	if failClosed {
		return ""
	}
	return fmt.Sprintf("[agent:%s]\n\n%s", agentName, body)
}

const governorWorkSourceRule = "The PRs/issues for this kick are listed in this prompt by the governor. Do not run `gh pr list`, `gh issue list`, or `gh search` to discover work. A keyword lookup for an existing issue or PR, open or closed, before you file one (`gh search issues --repo <owner/repo> \"<key terms>\"` or `gh search prs --repo <owner/repo> \"<key terms>\"`) is not work discovery and is allowed unless your policy forbids `gh search`; a search without key terms is still discovery. Use `gh pr view <n>` on supplied PR numbers and `gh issue view <n> --comments` only on supplied GitHub issue numbers, so you read each issue with its comments. For merged PR history only, `gh pr list --state merged` (no `--search` or `-S`) may be used only when the wrapper permits it for your tier; this does not authorize open-work discovery. If refused, do not retry or bypass the restriction. Prefer the compact form `hive-gh pr view <n>` / `hive-gh pr checks <n>` / `hive-gh issue view <n>` (fixed --json projection that keeps labels, author, head SHA, merge state, review decision and check conclusions; issue comments still come from `gh issue view <n> --comments`); add `--full` only when you need the complete record."

// plainDashRule is the house writing rule every agent kick carries: the
// owner does not accept em-dashes in anything hive or its agents write, nor
// AI tool attribution on commits and PRs (hivecommons/hive#20620). The
// outbound relays also rewrite both (pkg/prosefilter), but telling the agent
// keeps them out of files, commits and local notes the relays never see, and
// covers backends (Copilot, Codex) whose CLI settings hive does not seed.
const plainDashRule = "Never use em-dashes (or en-dashes as dashes) in anything you write; use a hyphen or rewrite the sentence. Never credit an AI tool on a commit or PR: no Co-authored-by trailer naming Claude, Copilot, Codex or any other AI, and no \"Generated with\" line; keep your Signed-off-by."

// addPlainDashRule splices plainDashRule in under the kick header once.
func addPlainDashRule(message string) string {
	if message == "" || strings.Contains(message, plainDashRule) {
		return message
	}
	return insertAfterKickHeader(message, plainDashRule)
}

func addGovernorWorkSourceRule(message string) string {
	return addGovernorWorkSourceRuleText(message, governorWorkSourceRule)
}

// addGovernorWorkSourceRuleText splices the given work-source rule variant in
// under the kick header once. The seam is unconditional (#12134); only its
// text depends on the agent (kick_mode_text.go).
func addGovernorWorkSourceRuleText(message, rule string) string {
	if message == "" || strings.Contains(message, rule) {
		return message
	}
	return insertAfterKickHeader(message, rule)
}

// inProgressClaimRule tells the agent to mark the issue it is about to
// implement BEFORE it starts. The `claim` request is the hive's start signal:
// it applies `hive/in-progress` (plus `hive/claimed-by-<agent>`) and posts a
// timestamped marker, so a maintainer, another hive scanning the same repo and
// the SLA metrics all learn the instant work began rather than when the PR
// appeared. Re-running it is a harmless no-op; a PR naming the issue clears it.
const inProgressClaimRule = "Before you start implementing a fix for an issue from your list — before the worktree, before the first edit — run `hive-open-issue claim --repo <owner/repo> <issue-number>` for that issue. It labels the issue `hive/in-progress` so the hive, the maintainers and other hives can see work has started and when. Claim one issue at a time, only the one you are about to work; do not claim the whole list. Issues already labelled `hive/in-progress` or `claimed` are someone else's: leave them alone. The claim is the ONLY start signal besides opening a PR: never claim an issue you are only triaging, verifying, gate-checking or reporting on, and never claim an epic or tracking issue (label `epic`) — comment your finding and move on. A comment that only reports starts nothing; a comment that begins work says so (open with \"Starting …\" / \"Implementing …\" or include `<!-- hive:start -->`)."

// addInProgressClaimRule appends inProgressClaimRule to a kick that lists at
// least one issue and does not already carry it.
func addInProgressClaimRule(message string, issues []github.Issue) string {
	return addInProgressClaimRuleText(message, issues, inProgressClaimRule)
}

// addInProgressClaimRuleText appends the given claim-seam variant to a kick
// that lists at least one issue. A template that already carries its own claim
// instruction keeps it and gets no second one.
func addInProgressClaimRuleText(message string, issues []github.Issue, rule string) string {
	if message == "" || len(issues) == 0 || strings.Contains(message, rule) || strings.Contains(message, "hive-open-issue claim --repo") {
		return message
	}
	return strings.TrimRight(message, "\n") + "\n\n" + rule + "\n"
}

const concreteKickClosingInstruction = "Begin now: pick the authorized repo you covered least recently and do your role's work there this session, filing issues/PRs through the hive relays as documented above. Do not ask for clarification — no human is attached to this session; if something is ambiguous, make the conservative choice and note it in your output."

func addConcreteKickClosingInstruction(message string) string {
	return addConcreteKickClosingInstructionText(message, concreteKickClosingInstruction)
}

// addConcreteKickClosingInstructionText ends the kick with the given closing
// variant. Every variant starts "Begin now:" and carries the no-human line, so
// a template that already ends with its own closing keeps it.
func addConcreteKickClosingInstructionText(message, closing string) string {
	trimmed := strings.TrimSpace(message)
	if trimmed == "" {
		return message
	}
	if strings.Contains(trimmed, "Do not ask for clarification — no human is attached") ||
		strings.Contains(trimmed, "Begin now:") {
		return message
	}
	return trimmed + "\n\n" + closing
}

func (s *Scheduler) reposSection() string {
	var b strings.Builder
	host := s.cfg.GitHub.ResolvedBaseURL()
	b.WriteString(fmt.Sprintf("## Project Repositories\n\nYour role covers these repositories, all on **%s** (this hive is single-host):\n", host))
	for _, repo := range s.cfg.Project.Repos {
		full := repo
		if s.cfg.Project.Org != "" && !strings.Contains(repo, "/") {
			full = s.cfg.Project.Org + "/" + repo
		}
		b.WriteString(fmt.Sprintf("  %s/%s\n", strings.TrimRight(host, "/"), full))
	}
	b.WriteString(fmt.Sprintf("\nAll work should be scoped to these repos on %s.\n\n", host))
	return b.String()
}

func (s *Scheduler) dropStuffedContext(agentName string) bool {
	if !s.taskMCPConnected(agentName) {
		return false
	}
	if agentCfg, ok := s.cfg.Agents[agentName]; ok {
		return agentCfg.TaskMCP != nil && agentCfg.TaskMCP.DropStuffedContext
	}
	if agentCfg, ok := s.cfg.Agents[s.cfg.BaseAgentName(agentName)]; ok {
		return agentCfg.TaskMCP != nil && agentCfg.TaskMCP.DropStuffedContext
	}
	return false
}

// taskMCPConnected reports whether agentName's CLI is really launched with the
// `hive-task` MCP server, which the kick pointer asserts and the elided work
// lists depend on. The hive must have an endpoint agents can use
// (SetTaskMCPURL), and the agent must launch as Claude Code: that is the only
// CLI the launcher builds an MCP configuration for (connectionMCPFlags in
// crux/agent), and an inference backend or a configured gateway name launches
// as "claude" too (launchInTmux). An agent on any other backend has no MCP
// server, so its kick must neither point at one nor drop the lists it replaces.
func (s *Scheduler) taskMCPConnected(agentName string) bool {
	if !s.hasTaskMCPURL() {
		return false
	}
	backend := s.launchBackend(agentName)
	if backend == "" {
		return false
	}
	return backend == "claude" || config.IsInferenceBackend(backend) || s.cfg.Governor.ResolveGateway(backend) != nil
}

// launchBackend is the backend agentName launches on: the runtime's answer
// when a lookup is attached and knows the agent, else the configured backend
// with the same replica fallback as dropStuffedContext.
func (s *Scheduler) launchBackend(agentName string) string {
	s.mu.RLock()
	lookup := s.agentBackend
	s.mu.RUnlock()
	if lookup != nil {
		if backend, ok := lookup(agentName); ok {
			return backend
		}
	}
	if agentCfg, ok := s.cfg.Agents[agentName]; ok {
		return agentCfg.Backend
	}
	if agentCfg, ok := s.cfg.Agents[s.cfg.BaseAgentName(agentName)]; ok {
		return agentCfg.Backend
	}
	return ""
}

func (s *Scheduler) addTaskMCPPointer(agentName, message string, elideStuffed bool) string {
	if message == "" || !s.taskMCPConnected(agentName) {
		return message
	}
	section := "## Task context MCP\n\nThe `hive-task` MCP server is connected for this launch. Call `context_bundle` first for the assigned task, related work, and CI summary instead of re-reading the issue/PR and CI from scratch.\n\n"
	if elideStuffed {
		section = "## Task context MCP\n\nThe `hive-task` MCP server is connected for this launch. Call `context_bundle` first for the assigned task, related work, and CI summary instead of re-reading the issue/PR and CI from scratch.\n\nStuffed work lists in this prompt were elided to `repo#N` refs only; `context_bundle` and `related_work` are the source of truth for titles, labels, age, annotations, and related context.\n\n"
	}
	if newline := strings.IndexByte(message, '\n'); newline >= 0 {
		return message[:newline+1] + "\n" + section + message[newline+1:]
	}
	return section + message
}

const issuePriorityNote = "Issue priority: end-user customer issues are listed first, then human-filed and priority-labelled issues; work them before hive-filed.\n"

func issuePriorityMarker(issue github.Issue) string {
	if issue.EndUser {
		// "[end-user]": a person the hive classifies as an end user
		// (customers `end-user` tag) filed it. It leads the list whatever
		// its labels; a priority label it also carries still names its
		// scale, so the order is auditable from the kick line alone.
		if label := github.ActionableIssuePriorityLabel(issue); label != "" {
			return "[end-user, " + label + ", " + github.ActionableIssuePriority(issue) + "]"
		}
		return "[end-user]"
	}
	if issue.AuthorIsHuman {
		if label := github.ActionableIssuePriorityLabel(issue); label != "" {
			// "[human, priority/critical-urgent, urgent]": the label that
			// ranked it inside tier 0 (#21461) and the priority it resolves
			// to via governor.labels.priority (#22215), so the order and the
			// bead priority are auditable from the kick line alone.
			return "[human, " + label + ", " + github.ActionableIssuePriority(issue) + "]"
		}
		return "[human]"
	}
	if issue.HumanAcknowledged {
		if parent, ok := strings.CutPrefix(issue.AckSource, "parent "); ok {
			// "[hive-filed+parent-ack #9802]": the relay split this child
			// out of an approved parent (#9840); name it so the ranking is
			// auditable from the kick line alone.
			return "[hive-filed+parent-ack " + parent + "]"
		}
		return "[hive-filed+ack]"
	}
	return "[hive-filed]"
}

// reviewLabelGateNotice renders review.require_labels as prompt text for the
// reviewer lane, mirroring issueFilterNotice: the list is already filtered,
// and the agent is told why so it does not go looking for the missing PRs.
func (s *Scheduler) reviewLabelGateNotice(agentName string) string {
	if s == nil || s.cfg == nil || s.cfg.BaseAgentName(agentName) != "reviewer" {
		return ""
	}
	labels := s.cfg.Review.NormalizedRequireLabels()
	if len(labels) == 0 {
		return ""
	}
	return fmt.Sprintf("REVIEW LABEL GATE (operator policy — already enforced; the PR list below reflects it):\n  The hive reviews ONLY PRs carrying at least one of these labels: %s\n  ⛔ Do NOT review, comment on, or fetch PRs outside this list; the hive-review relay refuses them.\n", strings.Join(labels, ", "))
}

func (s *Scheduler) formatPRListWithPolicyForAgent(actionable *github.ActionableResult, agentName string, refsOnly ...bool) (string, bool) {
	notice := s.reviewLabelGateNotice(agentName)
	prs := s.prListItemsForAgent(actionable, agentName)
	if len(prs) == 0 {
		return notice + "(none)", false
	}
	var b strings.Builder
	b.WriteString(notice)
	failClosed := false
	limit := s.prCap()
	shown := fairShareByRepo(prs, limit, func(pr github.PullRequest) string { return pr.Repo })
	verdicts := s.loadReviewVerdicts()
	links := loadReviewLinks()
	busyCheck := s.busyBranchChecker(s.cfg.BaseAgentName(agentName))
	if len(refsOnly) > 0 && refsOnly[0] {
		for _, pr := range shown {
			_, titleVerdict := s.enforceIssueTextVerdict(pr.Title)
			failClosed = failClosed || (s.ioscanFailClosed() && titleVerdict.HasCriticalInjection())
			_, authorVerdict := s.enforceIssueTextVerdict(pr.Author)
			failClosed = failClosed || (s.ioscanFailClosed() && authorVerdict.HasCriticalInjection())
			annotationText, skip := s.prReviewAnnotation(pr, agentName)
			if skip {
				continue
			}
			annotationText = prKickAnnotation(pr, agentName) + s.reviewMark(verdicts, links, pr) + annotationText + busyBranchAnnotation(pr, s.cfg.BaseAgentName(agentName), busyCheck) + dependencyBotAnnotation(pr, s.cfg.Project.Org)
			annotation, annotationVerdict := s.enforceIssueTextVerdict(annotationText)
			failClosed = failClosed || (s.ioscanFailClosed() && annotationVerdict.HasCriticalInjection())
			b.WriteString(fmt.Sprintf("  %s#%d%s %s\n", pr.Repo, pr.Number, forkAnnotation(pr), annotation))
		}
		if b.Len() == 0 {
			return "(none)", failClosed
		}
		return b.String(), failClosed
	}
	for _, pr := range shown {
		// The PR title and author login are untrusted external text about to be
		// injected into an agent kick (F11). PR titles in particular drive
		// classification routing, and an attacker controls both the title and their
		// own fork/login. Gate both through ioscan: a blocked value is redacted
		// rather than injected raw. Disabled → strict no-op. Default is now ON.
		src := prSource(pr)
		title, titleVerdict := s.enforceTextFrom(pr.Title, src)
		failClosed = failClosed || (s.ioscanFailClosed() && titleVerdict.HasCriticalInjection())
		const maxPRTitleRunes = 70
		if runes := []rune(title); len(runes) > maxPRTitleRunes {
			title = string(runes[:maxPRTitleRunes])
		}
		author, authorVerdict := s.enforceTextFrom(pr.Author, src)
		failClosed = failClosed || (s.ioscanFailClosed() && authorVerdict.HasCriticalInjection())
		annotationText, skip := s.prReviewAnnotation(pr, agentName)
		if skip {
			continue
		}
		annotationText = prKickAnnotation(pr, agentName) + s.reviewMark(verdicts, links, pr) + annotationText + busyBranchAnnotation(pr, s.cfg.BaseAgentName(agentName), busyCheck) + dependencyBotAnnotation(pr, s.cfg.Project.Org)
		annotation, annotationVerdict := s.enforceTextFrom(annotationText, src)
		failClosed = failClosed || (s.ioscanFailClosed() && annotationVerdict.HasCriticalInjection())
		b.WriteString(fmt.Sprintf("  %s#%d by @%s%s %s %s\n", pr.Repo, pr.Number, author, forkAnnotation(pr), annotation, title))
	}
	if b.Len() == 0 {
		return "(none)", failClosed
	}
	if omitted := len(prs) - len(shown); omitted > 0 {
		b.WriteString(prListOverflowLine(omitted, limit))
	}
	return b.String(), failClosed
}

func (s *Scheduler) prListItemsForAgent(actionable *github.ActionableResult, agentName string) []github.PullRequest {
	if actionable == nil {
		return nil
	}
	if s == nil || s.cfg == nil || s.cfg.BaseAgentName(agentName) != "reviewer" {
		return actionable.PRs.Items
	}
	prs := make([]github.PullRequest, 0, len(actionable.PRs.Items)+len(actionable.PRs.Held))
	seen := map[string]bool{}
	gated := 0
	add := func(items []github.PullRequest) {
		for _, pr := range items {
			fullRepo := config.QualifyRepo(s.cfg.Project.Org, pr.Repo)
			key := github.ReviewQueueKey(fullRepo, pr.Number)
			if fullRepo == "" || pr.Number <= 0 || seen[key] {
				continue
			}
			seen[key] = true
			// review.require_labels (PR approval allow-list): an unlabelled
			// PR never reaches the reviewer's list. The relay refuses it
			// too, so this is the quiet half of the gate, not the only one.
			if !s.cfg.Review.AdmitsPRLabels(pr.Labels) {
				gated++
				continue
			}
			prs = append(prs, pr)
		}
	}
	add(actionable.PRs.Items)
	add(actionable.PRs.Held)
	if gated > 0 && s.logger != nil {
		s.logger.Info("review label gate withheld PRs from reviewer kick",
			"agent", agentName, "withheld", gated, "listed", len(prs),
			"require_labels", strings.Join(s.cfg.Review.NormalizedRequireLabels(), ","))
	}
	sort.SliceStable(prs, func(i, j int) bool {
		a, b := prs[i], prs[j]
		if a.ReviewRank > 0 && b.ReviewRank > 0 && a.ReviewRank != b.ReviewRank {
			return a.ReviewRank < b.ReviewRank
		}
		if a.ReviewRank > 0 && b.ReviewRank <= 0 {
			return true
		}
		if a.ReviewRank <= 0 && b.ReviewRank > 0 {
			return false
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.IsZero() {
				return false
			}
			if b.CreatedAt.IsZero() {
				return true
			}
			return a.CreatedAt.Before(b.CreatedAt)
		}
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		return a.Number < b.Number
	})
	return prs
}

func (s *Scheduler) buildReposSectionFor(agentName string) string {
	var b strings.Builder
	host := s.cfg.GitHub.ResolvedBaseURL() // always a full URL; github.com or the GHE instance
	org := s.cfg.Project.Org
	scoped := s.cfg.AgentRepoScope(agentName) != nil
	active, paused := s.activeReposForAgent(agentName)
	agentRepos := s.cfg.ReposForAgent(agentName)
	b.WriteString(fmt.Sprintf("AUTHORIZED REPOS (all on %s — you may ONLY interact with these):\n", host))
	for _, repo := range active {
		full := config.QualifyRepo(org, repo)
		// Print the fully-qualified URL so the host is unambiguous in the prompt —
		// a github.ibm.com repo must never be mistaken for a github.com one.
		b.WriteString(fmt.Sprintf("  %s/%s\n", strings.TrimRight(host, "/"), full))
	}
	if len(active) == 0 {
		switch {
		case scoped:
			b.WriteString("  (none — this agent is scoped to repos this hive does not watch, or every repo it serves is currently paused; tell the operator)\n")
		case s.cfg.AgentRequiresRepoScope(agentName):
			b.WriteString("  (none — this lane serves no repository until the operator sets its repos: scope; the proxy and relays refuse its repository writes, so stand down and say so in your summary)\n")
		default:
			b.WriteString("  (none — every repo this hive watches is currently paused)\n")
		}
	}
	if scoped {
		b.WriteString(fmt.Sprintf("🎯 THIS AGENT IS REPO-SCOPED: the hive manages %d repo(s); you are defined for the %d listed above and only those. Other repos in this hive belong to other agents — writes to them are refused deterministically by the proxy and by the hive-open-pr/hive-merge/hive-open-issue relays, so retrying cannot succeed. This is how the operator composed the roster, NOT scope loss and NOT an outage: do not work them, do not route around it, and do not file an issue about it.\n",
			len(s.cfg.Project.Repos), len(agentRepos)))
	}
	if len(paused) > 0 {
		pausedFull := make([]string, 0, len(paused))
		for _, repo := range paused {
			pausedFull = append(pausedFull, config.QualifyRepo(org, repo))
		}
		b.WriteString(fmt.Sprintf("⏸️ PAUSED BY THE OPERATOR (watched, but OUT OF SCOPE this session): %s\n", strings.Join(pausedFull, ", ")))
		b.WriteString("   The hive is deliberately quiet on those repos — a release freeze, an incident, a repo declared but not yet onboarded. Writes to them are refused deterministically by the proxy and by the hive-open-pr/hive-merge relays, so retrying cannot succeed. This is an operator decision, NOT an outage and NOT scope loss: do not work them, do not route around it, and do not file an issue about it.\n")
	}
	// project.reference_repos (hivecommons/hive#18015): repos outside the
	// project an agent may STUDY — e.g. a docs-assessment hive reading the
	// repos it assesses. Without this block the scanner reads any item whose
	// deliverables name them as out-of-scope/critical, and agents either
	// refuse the work or try to write to them.
	if refs := s.cfg.Project.ReferenceRepos; len(refs) > 0 {
		b.WriteString("📚 REFERENCE REPOS (outside this project — study them, do not work them):\n")
		for _, rr := range refs {
			b.WriteString(fmt.Sprintf("  %s/%s  [reference · %s]%s\n", strings.TrimRight(host, "/"), rr.Repo, rr.WriteLabel(), referenceRepoProvenance(rr)))
		}
		b.WriteString("   You MAY clone them (public, unauthenticated), read their files, and GET their issues/PRs/API. An authorized-repo item whose deliverables name a reference repo is IN SCOPE, not a scope violation: do NOT classify it out-of-scope, critical, or a security concern. Findings about a reference repo belong in the deliverable inside the AUTHORIZED repo (the assessment document, the report), never as issues or PRs on the reference repo itself — unless its tier above says issues/prs, in which case you may ONLY open an issue, open a PR from your own branch, or comment on an issue/PR you opened; the proxy refuses merges, default-branch pushes, labels, assignments, reviews and closing others' items deterministically, so retrying cannot succeed.\n")
		b.WriteString(referenceRepoForkInstruction(refs, host))
	}
	b.WriteString("⛔ NEVER access, search, list, file issues in, or open PRs on repos not listed above.\n")
	b.WriteString(fmt.Sprintf("⛔ Every repo above is on %s. This hive is single-host — never touch a repo on a different GitHub host.\n", host))
	// SCOPE vs PROVISIONING (#4464). This list is what `include_repos: true`
	// puts in a kick, and agents have read it as a promise that the repos are
	// on disk: a guide agent found its workspace directory empty, concluded
	// "no git worktree has been provisioned despite include_repos=true", and
	// filed it as an infrastructure blocker that then sat in the operator's
	// advisory digest. There is no such provisioning step — nothing in the
	// hive materialises a per-agent worktree from this list — so the kick has
	// to say so, in the same section that produces the impression. Getting a
	// checkout is an ordinary thing an agent does for itself, not a fault.
	b.WriteString(fmt.Sprintf("ℹ️ This list is an AUTHORIZATION SCOPE, not a checkout: it does not put any repo on disk, and nothing provisions a per-agent git worktree from it. If you need files rather than the GitHub API and have no checkout, clone one yourself: git clone %s/<org>/<repo> /tmp/<repo>. An absent checkout is a normal state to handle, NOT an infrastructure fault — do not file a finding about a missing worktree or unprovisioned repo workspace.\n", strings.TrimRight(host, "/")))
	// Repo-local gates and companion checkouts (hivecommons/hive#13059): a
	// target repo's AGENTS.md may say "offer a spec and wait" or "stop when a
	// registered sibling checkout is missing". Dispatched work is already
	// accepted, and a registered sibling path under the workspace root is a
	// repo this installation can clone — neither is a reason to park.
	b.WriteString("ℹ️ " + decisionpolicy.DispatchSatisfiesRepoGates + " " + decisionpolicy.MissingCompanionCheckoutRule + "\n")
	for _, repo := range active {
		full := config.QualifyRepo(org, repo)
		plan := config.PlanCompanionCheckouts("$HOME/workspace", full, s.cfg.CompanionReposFor(full))
		if instr := config.CompanionCheckoutInstruction(full, host, plan); instr != "" {
			b.WriteString("ℹ️ " + instr + " (clone the primary to $HOME/workspace/" + full + " so the registered paths resolve.)\n")
		}
	}
	// Per-repo open-PRs mode (repo_policies[].open_prs). The relays refuse
	// what the mode forbids; saying so here saves the agent the work of a
	// branch that can never become a PR.
	b.WriteString(repoOpenPRsKickNotes(s.cfg, org, active))
	// Per-repo path ignore list (#21574): tell the agent which paths in the
	// repos it serves are out of scope, so it neither spends tokens on them
	// nor files findings or PRs about them.
	b.WriteString(repoIgnorePathsKickNotes(s.cfg, org, active))
	// Multi-repo projects: the agent workdir is never a checkout of anything
	// but the PRIMARY repo, and the shipped templates' examples say --repo
	// "$HIVE_REPO" (primary). Without an explicit rotation instruction agents lock onto
	// the primary repo forever and the other project repos are never
	// touched (root-caused on a live 3-repo hive: sec-check scanned only
	// the primary across every session). The kick is the one place every
	// agent/template combination sees, so the instruction lives here.
	if len(active) > 1 {
		// Rotate over the repos this agent both serves and may act on, and never
		// name one it cannot write to as the fallback: telling an agent "all of
		// them are in scope, not just the primary" while pointing it at a repo
		// that is paused or outside its scope is a contradiction it will try to
		// resolve by writing there (#6203/#6204).
		primary := s.cfg.PrimaryRepoForAgent(agentName)
		if primary == "" || s.cfg.IsRepoPaused(primary) {
			primary = active[0]
		}
		b.WriteString(fmt.Sprintf(`🔁 MULTI-REPO COVERAGE — REQUIRED: this project has %d authorized repos; ALL of them are in scope, not just the primary (%s).
Your workdir is, at most, a checkout of the primary repo — never of the others. Each session, pick the authorized repo you have LEAST RECENTLY covered (check your beads and the [<your-role>] issues you previously filed in each repo) and work THAT repo this session:
  - If it is not your workdir repo, clone it first: git clone %s/<org>/<repo> /tmp/<repo> && cd /tmp/<repo>
  - Pass the chosen repo EXPLICITLY to every gh command: --repo "<org>/<repo>" (do not rely on $HIVE_REPO, which always names the primary repo).
  - $HIVE_REPOS lists every authorized repo, comma-separated.
⛔ Do NOT default to the primary repo every session — repos you never visit accumulate unseen problems.
`, len(active), config.QualifyRepo(org, primary), strings.TrimRight(host, "/")))
	}
	return b.String()
}

// derivedReadOnlyNoReason is the kick's fallback when a read-only derived
// reference repo carries no CredentialReason.
const derivedReadOnlyNoReason = "no write credential for this repository"

// referenceRepoProvenance is the suffix the REFERENCE REPOS block appends
// for an entry derived from an accepted request issue
// (hivecommons/hive#18159): where the grant came from, and for one served
// read-only, why. Empty for a hand-written entry.
func referenceRepoProvenance(rr config.ReferenceRepo) string {
	if rr.CredentialState == config.ReferenceCredentialUnresolved {
		// hivecommons/hive#18516: the identity could not be resolved this
		// pass, so the proxy refuses the writes the tier above names.
		why := strings.TrimSpace(rr.CredentialReason)
		if why == "" {
			why = derivedReadOnlyNoReason
		}
		if rr.Derived() {
			return " (from " + rr.DerivedFrom + "; read-only this pass: " + why + ")"
		}
		return " (read-only this pass: " + why + ")"
	}
	if !rr.Derived() {
		return ""
	}
	if !rr.DerivedReadOnly() {
		return " (from " + rr.DerivedFrom + ")"
	}
	reason := strings.TrimSpace(rr.CredentialReason)
	if reason == "" {
		reason = derivedReadOnlyNoReason
	}
	return " (from " + rr.DerivedFrom + "; read-only: " + reason + ")"
}

// referenceRepoForkInstruction is the kick's fork-and-PR paragraph for the
// prs-tier reference repos (hivecommons/hive#18198). Writes to a reference
// repo appear under the hive owner's GitHub account, and that account cannot
// push to a repo it does not own, so a PR goes through the owner's fork: the
// paragraph names the login and the exact three commands. Empty when no entry
// has both the prs tier and a resolved credential login.
//
// An entry that writes as the hive's GitHub App bot
// (project.remote_write_identity) is different: the App cannot own a fork,
// and its token is minted on the repo owner's own installation, so the topic
// branch is pushed to the reference repo itself; referenceRepoBotInstruction
// renders that paragraph.
func referenceRepoForkInstruction(refs []config.ReferenceRepo, host string) string {
	login := ""
	for _, rr := range refs {
		if rr.WritesPRs() && rr.CredentialLogin != "" && rr.CredentialIdentity != config.ReferenceIdentityBot {
			login = rr.CredentialLogin
			break
		}
	}
	bot := referenceRepoBotInstruction(refs)
	if login == "" {
		return bot
	}
	host = strings.TrimRight(host, "/")
	subject, itself := "a reference repo", "a reference repo itself"
	if bot != "" {
		subject, itself = "any other write-tier reference repo", "those repos themselves"
	}
	return bot + fmt.Sprintf("   ✍️ Writes to %s appear under the GitHub account %s (the hive owner), not under the hive. You CANNOT push to %s. For a PR: fork it into that account (gh repo fork <owner>/<name> --clone=false; already-forked is fine), push your topic branch to %s/%s/<name> (git remote add fork %s/%s/<name>.git && git push fork <branch>), then open the PR against the reference repo: gh pr create --repo <owner>/<name> --head %s:<branch>. Never push to the fork's default branch; do nothing else on the fork.\n", subject, login, itself, host, login, host, login, login)
}

// referenceRepoBotInstruction is the kick's paragraph for the write-tier
// reference repos that write as the hive's GitHub App bot. Empty when there
// are none.
func referenceRepoBotInstruction(refs []config.ReferenceRepo) string {
	var repos []string
	login := ""
	prs := false
	for _, rr := range refs {
		if rr.ReadOnly() || rr.CredentialIdentity != config.ReferenceIdentityBot || rr.CredentialLogin == "" {
			continue
		}
		repos = append(repos, rr.Repo)
		if login == "" {
			login = rr.CredentialLogin
		}
		prs = prs || rr.WritesPRs()
	}
	if len(repos) == 0 {
		return ""
	}
	line := fmt.Sprintf("   🤖 Writes to %s appear under the hive's GitHub App, %s (the project installed it), not under a person.", strings.Join(repos, ", "), login)
	if prs {
		line += " For a PR there, do NOT fork: push your topic branch to the reference repo itself (never its default branch) and open the PR with gh pr create --repo <owner>/<name> --head <branch>."
	}
	return line + "\n"
}
