package dashboard

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/convergence"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

const blockedWorkflowLabel = "blocked"

func blockedWorkflowAdmissionDecision(label string) contributorAdmissionDecision {
	return contributorAdmissionDecision{
		reason:       contributorAdmissionReasonWorkflowBlocked,
		skippedLabel: label,
		convergence: convergence.Decision{
			Reason:   contributorAdmissionReasonWorkflowBlocked,
			Blockers: []string{label},
		},
	}
}

func labelSkippedAdmissionDecision(label string) contributorAdmissionDecision {
	return contributorAdmissionDecision{
		reason:       contributorAdmissionReasonLabelSkipped,
		skippedLabel: label,
		convergence: convergence.Decision{
			Reason:   contributorAdmissionReasonLabelSkipped,
			Blockers: []string{label},
		},
	}
}

// contributeSkipSubject is what the contribute skip-label decision reads
// about one issue: its labels and whether its author is trusted
// (github.Issue.AuthorTrusted, false when unknown). A trusted author's issue
// is not skipped for the reporter-trust awaiting label alone
// (config.HubConfig.MatchContributeSkipLabelFor, hivecommons/hive#13298).
//
// Every path that applies the skip labels to a contributor candidate builds
// one and decides with contributeSkipLabelFor: candidate admission (the
// Ready and Operations queues and selection) and the convergence kick from
// the enumerated candidate (contributorAdmissionCandidate.skipSubject), the
// live assignment gate and the held-task reconcile from the live read
// (liveSkipSubject). The trust travels with the labels, so no path can apply
// the trusted exemption while another drops it (hivecommons/hive#20885).
type contributeSkipSubject struct {
	labels        []string
	authorTrusted bool
}

// skipSubject is the candidate's skip-label input, as enumerated.
func (c contributorAdmissionCandidate) skipSubject() contributeSkipSubject {
	return contributeSkipSubject{labels: c.labels, authorTrusted: c.authorTrusted}
}

// liveSkipSubject is the skip-label input from a live issue read: the labels
// and the author trust the forge reports now, derived as the enumeration
// derives them.
func liveSkipSubject(res ghpkg.IssueAssignGate) contributeSkipSubject {
	return contributeSkipSubject{labels: res.Labels, authorTrusted: res.AuthorTrusted}
}

// contributeSkipLabelFor is the one contribute skip-label decision: the
// first label of subject that matches hub's skip set, passing over the
// reporter-trust awaiting label for a trusted author. A verified-done label
// is not a skip for close-only dispatch: eligible workers still have to pass
// the close-permission gate.
func contributeSkipLabelFor(hub config.HubConfig, subject contributeSkipSubject) (string, bool) {
	labels := subject.labels
	alreadyDone := hub.ContributeAlreadyDoneLabelOrDefault()
	if issueRequiresCloseCapability(labels, "") {
		labels = make([]string, 0, len(subject.labels))
		for _, label := range subject.labels {
			if strings.EqualFold(strings.TrimSpace(label), alreadyDone) {
				continue
			}
			labels = append(labels, label)
		}
	}
	return hub.MatchContributeSkipLabelFor(labels, subject.authorTrusted)
}

// contributeSkipLabel is contributeSkipLabelFor with the hub's live config.
func (h *ContributeWSHub) contributeSkipLabel(subject contributeSkipSubject) (string, bool) {
	if h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		return contributeSkipLabelFor(h.server.deps.Config.HubView(), subject)
	}
	return contributeSkipLabelFor(config.HubConfig{}, subject)
}

// contributeSkipLabel is contributeSkipLabelFor with the server's live config.
func (s *Server) contributeSkipLabel(subject contributeSkipSubject) (string, bool) {
	if s != nil && s.deps != nil && s.deps.Config != nil {
		return contributeSkipLabelFor(s.deps.Config.HubView(), subject)
	}
	if s != nil && s.contributeHub != nil {
		return s.contributeHub.contributeSkipLabel(subject)
	}
	return contributeSkipLabelFor(config.HubConfig{}, subject)
}

type contributorAdmissionCandidate struct {
	repoFull string
	repoName string
	number   int
	// ref is the candidate's canonical, source-aware identity
	// (kubestellar/hive#4245). repoFull/repoName/number remain for the
	// GitHub-only observers below, which can act on nothing else; ref is what
	// every identity-keyed surface (hold, cooldown, active, order, task key)
	// uses, so a Linear or Jira candidate is no longer indistinguishable from
	// every other zero-numbered item.
	//
	// A zero ref means the caller predates source-aware identity; isGitHubBacked
	// falls back to the number so such a caller behaves exactly as before.
	ref worksource.Ref
	// dependsOn carries source-native dependency edges: non-GitHub work-source
	// adapters populate it, and so do GitHub "blocked by" links (#9839,
	// gated for GitHub-backed work since #22618). It is kept on
	// the candidate rather than inserted into the durable bead ledger: the
	// external source remains authoritative and every sweep re-evaluates its
	// current edge snapshot through the same convergence evaluator.
	dependsOn []ghpkg.IssueDependency
	labels    []string
	// issueClaim / claimed carry a LIVE issue claim read off the enumerator's
	// envelope (hivecommons/hive#8380) via claimFromIssueMap. claimed is false
	// whenever claims are disabled, so the gate below never fires then.
	issueClaim ghpkg.IssueClaimMark
	claimed    bool
	// createdAt is the issue's creation time from the enumerated envelope;
	// zero when unknown. The owner-grace hold (Dependencies.ContributorHold)
	// uses it to skip the forge read for an old issue.
	createdAt time.Time
	// authorTrusted is the enumerated envelope's author_trusted
	// (github.Issue.AuthorTrusted): filed by one of the hive's own
	// accounts, or by an author the reporter-trust predicate trusts. Only the skip-label gate reads
	// it, to pass over the reporter-trust awaiting label a triage bot put
	// on a trusted author's issue. False when absent (unknown author).
	authorTrusted bool
	// author, authorIsHuman and authorAssociation describe the reporter as
	// the enumerator saw them, for the cached reporter-trust triage check.
	// An empty association (older enumerator) skips that check; the live
	// gate in selectTask still applies it.
	author            string
	authorIsHuman     bool
	authorAssociation string
	// closesOnNextRun, authorCommentedAt and waitForRunDecidedAt are the
	// enumerated envelope's closes_on_next_run, author_commented_at and
	// wait_for_run_decided_at (github.Issue), for the self-closing workflow
	// wait (hivecommons/hive#21670, hivecommons/hive#22381).
	closesOnNextRun     bool
	authorCommentedAt   time.Time
	waitForRunDecidedAt time.Time
	// directionAt is when the owner direction standing on the issue was
	// recorded (ContributeWSHub.standingDirectionAt), zero when none
	// stands. A merged-pull-request claim older than it and the churn hold
	// do not withhold the candidate (hivecommons/hive#25980).
	directionAt time.Time
}

// closesOnNextRunFromIssueMap reads the self-closing workflow fields the
// enumerator puts on an issue envelope.
func closesOnNextRunFromIssueMap(issue map[string]any) (marked bool, authorCommentedAt, waitForRunDecidedAt time.Time) {
	marked, _ = issue["closes_on_next_run"].(bool)
	if raw, ok := issue["author_commented_at"].(string); ok {
		authorCommentedAt, _ = time.Parse(time.RFC3339, raw)
	}
	if raw, ok := issue["wait_for_run_decided_at"].(string); ok {
		waitForRunDecidedAt, _ = time.Parse(time.RFC3339, raw)
	}
	return marked, authorCommentedAt, waitForRunDecidedAt
}

// reporterFieldsFromIssueMap reads the reporter fields the enumerator puts
// on an issue envelope.
func reporterFieldsFromIssueMap(issue map[string]any) (author string, human bool, association string) {
	author, _ = issue["author"].(string)
	human, _ = issue["author_is_human"].(bool)
	association, _ = issue["author_association"].(string)
	return author, human, strings.TrimSpace(association)
}

// isGitHubBacked reports whether this candidate may be handed to the two
// deliberately GitHub-only observers: the open-PR claim ledger and the legacy
// bead dependency gate.
//
// Both accept a repository plus a POSITIVE issue number and can infer nothing
// from an external work item. Passing them a Linear or Jira candidate would
// mean synthesising "#0", which either matches an unrelated record or invents
// one — so such a candidate SKIPS both observers instead. That is a deliberate
// scope boundary, not a gap: GitHub is the first operational observer here, not
// the identity ontology.
func (c contributorAdmissionCandidate) isGitHubBacked() bool {
	if c.ref != (worksource.Ref{}) {
		return c.ref.IsGitHubIssue()
	}
	return c.repoFull != "" && c.number > 0
}

type contributorAdmissionDecision struct {
	admitted bool
	reason   string
	claim    ghpkg.IssueClaim
	// openPR carries the live open PR behind an open_pr_linked refusal
	// (hivecommons/hive#14799). Zero for every other reason.
	openPR ghpkg.OpenPRLink
	// churn carries the pull-request history behind an issue_churn refusal
	// (#7995): which PRs merged, which closed unmerged. Zero-valued for every
	// other reason.
	churn ghpkg.IssueChurn
	// skippedLabel carries the exact issue label that matched the contribute
	// skip-label set for workflow_blocked / label_skipped refusals.
	skippedLabel string
	// issueClaim carries the live claim behind an issue_claim refusal
	// (#8380): who holds it and until when. Zero for every other reason.
	issueClaim ghpkg.IssueClaimMark
	// detail is the human-readable refusal behind owner_grace (the forge's own
	// "owner grace: filed by ... N ago" sentence) and covering_pr_stalled
	// ("Open PR #N stalled Nd — …").
	detail string
	// convergence carries the dependency judgment behind a dependency-based
	// refusal (#3845): which record was observed, at which generation, and
	// which dependency IDs blocked. Zero-valued when admission never reached
	// the dependency gate (an open-PR claim short-circuits first).
	convergence convergence.Decision
}

const (
	contributorAdmissionReasonOpenPRClaim = "open_pr_claim"
	// contributorAdmissionReasonOpenPRLinked: the forge says an OPEN pull
	// request already links this issue with a closing keyword, checked live
	// rather than through the eval cycle's ledger (hivecommons/hive#14799).
	// It is what open_pr_claim becomes once the ledger catches up; the
	// distinct code tells an operator the guard, not the ledger, caught it.
	contributorAdmissionReasonOpenPRLinked = "open_pr_linked"
	// contributorAdmissionReasonIssueClaim: someone has claimed the issue on
	// the issue itself — a `hive:claim` marker comment or an assignee the
	// claim ledger backs — and the claim has not expired (hivecommons/hive#8380). It covers the window
	// before a PR exists that open_pr_claim cannot see. Never returned while
	// governor.claims.enabled is off.
	contributorAdmissionReasonIssueClaim = "issue_claim"
	// contributorAdmissionReasonMergedClaimStale: a merged pull request has
	// claimed to fix this issue for at least SettledClaimStaleAfter and the
	// issue is still open (#8003). Nothing an agent can do moves it — the
	// next step is a maintainer closing it or saying what remains — so it is
	// withheld under a reason that asks for exactly that, instead of reading
	// as "an open pull request already claims this issue" forever.
	contributorAdmissionReasonMergedClaimStale = "merged_claim_stale"
	// contributorAdmissionReasonMergedPRClaim: the claim ledger holds a claim
	// from a MERGED pull request (a merged fix the scan found, or a verified
	// no_work_needed verdict citing one) that is not yet SettledStale. The
	// issue is withheld exactly as it was under open_pr_claim, which this
	// window used to report: only the words change, because the pull request
	// is merged, not open. A settled claim becomes merged_claim_stale once it
	// is SettledClaimStaleAfter old; an unsettled merged claim (an external
	// author's) keeps this reason until the ledger drops it.
	contributorAdmissionReasonMergedPRClaim = "merged_pr_claim"
	// contributorAdmissionReasonClosesOnNextRun: a bot or App account opened
	// the issue with the closes-on-next-run marker, a merged pull request
	// claims it, and its author has not commented since the merge
	// (hivecommons/hive#21670), or a maintainer decided to leave it for its
	// workflow's next run with `/hive wait-for-run` and no maintainer has
	// commented since (hivecommons/hive#22381, checked before any claim).
	// The repository's workflow closes it after its next passing run, so it
	// waits on that run: neither an agent's work nor the owner's to close.
	// Checked before merged_pr_claim, merged_claim_stale and the churn guard.
	contributorAdmissionReasonClosesOnNextRun = "closes_on_next_run"
	// contributorAdmissionReasonIssueChurn: the issue has already consumed
	// enough pull requests (merged, closed, or both) that what remains is a
	// maintainer's judgment call rather than dispatchable work (#7995).
	contributorAdmissionReasonIssueChurn = "issue_churn"
	// contributorAdmissionReasonWorkflowBlocked: the historical blocked workflow
	// label says the work is waiting on an external dependency or human input.
	contributorAdmissionReasonWorkflowBlocked = "workflow_blocked"
	// contributorAdmissionReasonLabelSkipped: an operator-configured contribute
	// skip-label says the item is not contributor work.
	contributorAdmissionReasonLabelSkipped = "label_skipped"
	// contributorAdmissionReasonDependencyBlocked: a declared dependency is
	// established as NOT satisfied.
	contributorAdmissionReasonDependencyBlocked = "dependency_blocked"
	// contributorAdmissionReasonDependencyUnknown: a declared dependency could
	// not be resolved, so satisfaction cannot be asserted and the candidate is
	// not mutably dispatched.
	contributorAdmissionReasonDependencyUnknown = "dependency_unknown"
	// contributorAdmissionReasonOwnerGrace: an owner, maintainer or this hive
	// filed the issue inside the contributor grace window and no person has
	// opened it to outside help yet (hivecommons/hive#18898).
	contributorAdmissionReasonOwnerGrace = "owner_grace"
	// contributorAdmissionReasonCoveringPRStalled: an open pull request by
	// another author covers this issue and its stage record carries the
	// abandoned flag (governor.labels.stage.abandon_after): it has sat at
	// 071 or at an adoption-stalled 085 with no outside activity past the
	// threshold. The issue stays locked exactly as under open_pr_claim /
	// open_pr_linked — an open external PR is a claim the owner decides
	// about (hivecommons/hive#9691, #17292), so the hive neither releases
	// it nor re-implements it — but the reason says what the lock is
	// waiting on: a person closing the PR or taking it over.
	contributorAdmissionReasonCoveringPRStalled = "covering_pr_stalled"
	// contributorAdmissionReasonHeld: the issue's labels, as the cached
	// snapshot has them after a webhook patch, carry a hold (the hold family
	// or a configured hold label). A held issue is never offered.
	contributorAdmissionReasonHeld = "issue_held"
	// contributorAdmissionReasonAwaitingTriage: reporter trust is on, the
	// reporter is not trusted, and the issue carries none of the configured
	// triage labels (hivecommons/hive#9665).
	contributorAdmissionReasonAwaitingTriage = "awaiting_triage"
)

// cachedLabelsHeld reports whether the snapshot's labels carry a hold, using
// the GitHub client's hold set (the hold family plus the configured hold
// labels) — the predicate enumeration uses. Without a client the generic
// hold family still applies.
func (h *ContributeWSHub) cachedLabelsHeld(labels []string) bool {
	var gh *ghpkg.Client
	if h != nil && h.server != nil && h.server.deps != nil {
		gh = h.server.deps.GHClient
	}
	return gh.IsHeldLabels(labels)
}

// cachedAwaitingTriage applies the reporter-trust triage gate to the
// snapshot's labels and reporter, with the configured trusted associations,
// trusted logins and triage labels. Unknown reporter data admits: the live
// gate reads the forge before anything is assigned.
func (h *ContributeWSHub) cachedAwaitingTriage(candidate contributorAdmissionCandidate) bool {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return false
	}
	if !candidate.authorIsHuman || candidate.authorAssociation == "" {
		return false
	}
	filter := h.server.deps.Config.Project.IssueFilter
	if !filter.ReporterTrustEnabled() {
		return false
	}
	return !filter.AdmitsReporter(candidate.labels, candidate.author, candidate.authorAssociation)
}

// evaluateContributorNeutralAdmission applies repository-global admission
// decisions shared by ReadyQueue and selectTask. Contributor-specific policy,
// ranking, cooldowns, rate limits, role matching, and routing remain in their
// existing downstream paths.
//
// sweep is the per-pass ledger snapshot the caller built once before iterating
// candidates (see newAdmissionSweep). A nil sweep is legal and builds a
// single-use snapshot inline — correct, just wasteful — so a future call site
// that forgets to thread one through gets the right answer rather than
// accidentally skipping the dependency gate.
//
// Gate order is deliberate for GitHub-backed work: the open-PR claim is checked
// first because it is the cheapest and most specific "someone is already on
// it" signal. External work bypasses that GitHub-only observer and evaluates
// the source-native dependency edges carried by its enumeration snapshot.
func (h *ContributeWSHub) evaluateContributorNeutralAdmission(sweep *contributorAdmissionSweep, candidate contributorAdmissionCandidate) contributorAdmissionDecision {
	if h != nil && h.server != nil {
		ref := candidate.ref
		if ref == (worksource.Ref{}) {
			ref = worksource.Ref{Repo: candidate.repoFull, Number: candidate.number}
		}
		if d := h.server.integrationDispatchCheck(ref); !d.Allowed {
			return contributorAdmissionDecision{reason: "integration_orchestration: " + d.Reason}
		}
	}
	if label, ok := h.contributeSkipLabel(candidate.skipSubject()); ok {
		if strings.EqualFold(strings.TrimSpace(label), blockedWorkflowLabel) {
			return blockedWorkflowAdmissionDecision(label)
		}
		return labelSkippedAdmissionDecision(label)
	}
	// A hold or a missing triage label on the cached labels (webhook-patched
	// within seconds of the change) keeps the issue out of the Ready queue
	// and out of selection. The enumerator never lists such an issue; this
	// covers the window before the next enumeration drops it.
	if h.cachedLabelsHeld(candidate.labels) {
		return contributorAdmissionDecision{reason: contributorAdmissionReasonHeld}
	}
	if candidate.isGitHubBacked() && h.cachedAwaitingTriage(candidate) {
		return contributorAdmissionDecision{reason: contributorAdmissionReasonAwaitingTriage}
	}

	// isGitHubBacked remains the hard boundary around BOTH legacy observers: the
	// PR-claim ledger and bead identity lookup still see only real issue numbers.
	// External work takes a parallel convergence path over the adapter-provided
	// source edges; with no edges it is admitted just as it was before #4730.
	if !candidate.isGitHubBacked() {
		if h.simpleWorkflow() {
			// An open dependency does not withhold work: it is on offer itself.
			return contributorAdmissionDecision{admitted: true}
		}
		return admissionDecisionFromConvergence(convergence.Evaluate(observeExternalDependencies(candidate)))
	}

	// A maintainer decided to leave a self-closing workflow issue for its
	// workflow's next run (#22381): it waits on that run with or without a
	// claim, until a maintainer comments again.
	if ghpkg.ClosesOnNextRunWaitDecided(candidate.closesOnNextRun, candidate.waitForRunDecidedAt) {
		return contributorAdmissionDecision{reason: contributorAdmissionReasonClosesOnNextRun}
	}
	// hive/verified-open (hivecommons/hive#25929): once the hive's own
	// verification note disproves the recorded merged verdict claim behind
	// this issue, that claim no longer withholds it — the issue is work
	// again, and the rest of this ladder (live PR, live claim, owner,
	// churn, dependencies) decides as for any other candidate. Only a
	// recorded no_work_needed claim is tested, and never on the self-closing
	// workflow path, whose wait reads the same claim. Read-only: the
	// disproven claim stays in the ledger as historical evidence.
	var disproved func(ghpkg.IssueClaim) bool
	if !candidate.closesOnNextRun && hasLabelFold(candidate.labels, ghpkg.VerifiedOpenLabel) {
		disproved = func(claim ghpkg.IssueClaim) bool {
			return h.recordedVerdictDisproved(candidate.repoFull, candidate.number, claim)
		}
	}
	// A standing owner direction (hivecommons/hive#25980): a merged claim
	// whose evidence is older than the direction restates what the owner
	// knew when they gave it, so it no longer withholds the issue. Tested
	// before the disproof, which costs a forge read, and never on the
	// self-closing workflow path, for the same reason as above.
	discard := disproved
	if !candidate.closesOnNextRun && !candidate.directionAt.IsZero() {
		discard = func(claim ghpkg.IssueClaim) bool {
			return claimPredatesDirection(claim, candidate.directionAt) || claimDisproved(disproved, claim)
		}
	}
	claim, claimed := h.issueClaimedByOpenPRWithDisproof(candidate.repoFull, candidate.repoName, candidate.number, discard)
	// A self-closing workflow issue (#21670): while its merged fix waits on
	// the workflow's next run it is nobody's work here; once its author
	// comments after the merge (the run failed again) the merged claim no
	// longer stands for it, and it is plain work again.
	if claimed && candidate.closesOnNextRun && claim.MergedPR {
		if ghpkg.ClosesOnNextRunWaits(true, candidate.authorCommentedAt, claim) {
			return contributorAdmissionDecision{reason: contributorAdmissionReasonClosesOnNextRun, claim: claim}
		}
		claimed = false
	}
	if claimed {
		reason := contributorAdmissionReasonOpenPRClaim
		var detail string
		if claim.SettledStale(time.Now()) {
			reason = contributorAdmissionReasonMergedClaimStale
		} else if !claim.MergedPR {
			if d, ok := h.coveringPRStalledDetail(candidate.repoFull, claim.PRRepo, claim.PRNumber, time.Now()); ok {
				reason, detail = contributorAdmissionReasonCoveringPRStalled, d
			}
		} else {
			// Withheld exactly as before; only the reason stops calling a
			// merged pull request open.
			reason = contributorAdmissionReasonMergedPRClaim
		}
		return contributorAdmissionDecision{
			reason: reason,
			claim:  claim,
			detail: detail,
		}
	}

	// Live open-PR link (#14799): the ledger above is one eval cycle old;
	// a PR opened since is only visible on the forge. One listing per repo
	// per sweep, cached by the client.
	if link, ok := h.openPRLinkingIssue(candidate); ok {
		if d, stalled := h.coveringPRStalledDetail(candidate.repoFull, link.PRRepo, link.PRNumber, time.Now()); stalled {
			return contributorAdmissionDecision{
				reason: contributorAdmissionReasonCoveringPRStalled,
				openPR: link,
				detail: d,
			}
		}
		return contributorAdmissionDecision{
			reason: contributorAdmissionReasonOpenPRLinked,
			openPR: link,
		}
	}

	// Issue claim (#8380): checked after the open-PR claim — a PR is the
	// stronger, later signal and subsumes the claim — and before churn, which
	// is a property of the issue's history rather than of who is on it now.
	// The candidate's claimed flag is only ever set while claims are enabled.
	if candidate.claimed {
		return contributorAdmissionDecision{
			reason:     contributorAdmissionReasonIssueClaim,
			issueClaim: candidate.issueClaim,
		}
	}

	// Owner grace (#18898): an issue an owner, maintainer or this hive filed
	// moments ago is the owner's to claim first. Checked after the claim gates
	// (a PR or claim already on it says more) and before churn.
	if reason := h.contributorHold(candidate); reason != "" {
		return contributorAdmissionDecision{
			reason: contributorAdmissionReasonOwnerGrace,
			detail: reason,
		}
	}

	// Churn guard (#7995). An issue nobody is on right now, but which has
	// already absorbed several pull requests without settling, is not ready
	// work — the open question on it is "what is left?", and only a maintainer
	// can answer that. Checked after the claim gate because a live open PR is
	// the more specific and more current signal, and before the dependency
	// gate because churn is a property of the issue itself.
	if churn, needs := h.issueNeedsHumanTriage(candidate); needs {
		return contributorAdmissionDecision{
			reason: contributorAdmissionReasonIssueChurn,
			churn:  churn,
		}
	}

	if h.simpleWorkflow() {
		// Simple workflow: an open dependency does not withhold the issue. The
		// churn hold above stays because it is a decision for the owner, with
		// its own control on the board (decisionForIssueChurn).
		return contributorAdmissionDecision{admitted: true}
	}

	// Dependency-aware convergence admission (#3845). The judgment is recomputed
	// from current ledger state on every sweep, so satisfaction changes take
	// effect without a restart or manual queue surgery, and a dependency that
	// becomes unsatisfied again removes the dependent from the ready set.
	if sweep == nil {
		sweep = h.newAdmissionSweep()
	}
	// GitHub native "blocked by" edges (#22618) ride on the candidate, not in
	// the bead ledger, so a candidate with no bead record must still wait on
	// them in the ready queue and in the live assignment gate alike.
	obs := withGitHubNativeDependencies(h.observeCandidateDependencies(sweep, candidate), candidate)
	return admissionDecisionFromConvergence(convergence.Evaluate(obs))
}

func admissionDecisionFromConvergence(decision convergence.Decision) contributorAdmissionDecision {
	if !decision.Admitted {
		reason := contributorAdmissionReasonDependencyBlocked
		if decision.Reason != convergence.ReasonWaitingForDependency {
			reason = contributorAdmissionReasonDependencyUnknown
		}
		return contributorAdmissionDecision{reason: reason, convergence: decision}
	}
	return contributorAdmissionDecision{admitted: true, convergence: decision}
}

func observeExternalDependencies(candidate contributorAdmissionCandidate) convergence.Observation {
	obs := convergence.Observation{
		Subject:  convergence.Subject{WorkKey: candidate.ref.Key()},
		Found:    true,
		RecordID: candidate.ref.Key(),
	}
	for _, edge := range candidate.dependsOn {
		status := convergence.ConditionFalse
		detail := "external dependency is still open"
		if edge.Resolved {
			status = convergence.ConditionTrue
			detail = "external dependency is resolved"
		}
		if _, ok := worksource.ParseKey(edge.Key); !ok {
			status = convergence.ConditionUnknown
			detail = "external dependency has no canonical work identity"
		}
		obs.Dependencies = append(obs.Dependencies, convergence.Dependency{
			ID: edge.Key, Status: status, Detail: detail,
		})
	}
	return obs
}

// issueClaimedByOpenPR reports whether ANY open PR already claims to fix the
// given issue (kubestellar/hive#3768), via the Dependencies.IssueClaimed hook
// into the governor's duplicate-PR claim ledger. Unlike the agent-side
// FilterClaimedIssues — which deliberately honours only hive-authored claims —
// the contribute queue must honour EVERY claim: a human contributor's open PR
// is exactly the "someone is already on it" signal whose absence let the same
// issue be handed to contributor after contributor.
//
// The ledger keys claims by the repo spelling used in the hive config, which
// FrontendRepo.Name preserves; repo.Full is the org-qualified form and is tried
// first since cross-repo `owner/repo#N` closing references key on it. A hub
// with no hook wired (tests, or a hive booted without GitHub credentials)
// reports no claims and selection proceeds exactly as before.
//
// A merged `Refs #N` claim does not count. The PR landed part of the work and
// deliberately left the issue open for the rest, so the issue goes back to
// the queue, as it already does for agents (#7061). Before this it was held as
// "already claimed by a PR" for the whole merged-claim scan window, and the
// remainder sat unoffered. A never-merge claim — a draft PR, or one carrying
// a do-not-merge marker — does not count either (hivecommons/hive#25907): the
// PR can never deliver the work, so withholding the issue under it strands it
// forever; the stage engine reads the same verdict and keeps the issue at its
// unclaimed stage.
func (h *ContributeWSHub) issueClaimedByOpenPR(repoFull, repoName string, number int) (ghpkg.IssueClaim, bool) {
	return h.issueClaimedByOpenPRWithDisproof(repoFull, repoName, number, nil)
}

// issueClaimedByOpenPRWithDisproof is issueClaimedByOpenPR with an optional
// per-claim disproof predicate (hivecommons/hive#25929): each key's claim is
// dropped when discard reports it disproved, independently of the other key,
// so a disproven merged claim under owner/repo cannot hide a real open claim
// under the configured short name. A nil discard keeps
// issueClaimedByOpenPR's behavior exactly, for its other callers.
func (h *ContributeWSHub) issueClaimedByOpenPRWithDisproof(repoFull, repoName string, number int, discard func(ghpkg.IssueClaim) bool) (ghpkg.IssueClaim, bool) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.IssueClaimed == nil {
		return ghpkg.IssueClaim{}, false
	}
	if claim, ok := h.server.deps.IssueClaimed(repoFull, number); ok && !claimReleasesIssue(claim) && !claimDisproved(discard, claim) {
		return claim, true
	}
	if repoName != "" && repoName != repoFull {
		if claim, ok := h.server.deps.IssueClaimed(repoName, number); ok && !claimReleasesIssue(claim) && !claimDisproved(discard, claim) {
			return claim, true
		}
	}
	return ghpkg.IssueClaim{}, false
}

// claimDisproved applies a nil-safe disproof predicate to one claim.
func claimDisproved(discard func(ghpkg.IssueClaim) bool, claim ghpkg.IssueClaim) bool {
	return discard != nil && discard(claim)
}

// recordedVerdictDisproved reports whether the hive's own verification notes
// on repoFull#number disprove claim (github.Client.VerdictClaimVerifiedOpen),
// read with a bounded timeout on the dashboard's dependency context. It is
// only consulted for a candidate carrying hive/verified-open.
func (h *ContributeWSHub) recordedVerdictDisproved(repoFull string, number int, claim ghpkg.IssueClaim) bool {
	if h == nil {
		return false
	}
	read := h.verdictDisproofRead
	if read == nil {
		if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
			return false
		}
		read = h.readVerdictDisproof
	}
	// hivecommons/hive#26207: this is a forge read made from inside the
	// candidate scan, under the selection lock, once per verified-open
	// candidate and once per relay asking. The answer is the same for every
	// relay, so one read serves them all for verdictDisproofMemoTTL.
	key := verdictDisproofKey(repoFull, number, claim)
	now := time.Now()
	if disproved, ok := h.verdictDisproofs.get(key, now); ok {
		return disproved
	}
	disproved := read(repoFull, number, claim)
	h.verdictDisproofs.put(key, disproved, now)
	return disproved
}

// readVerdictDisproof is the forge read behind recordedVerdictDisproved,
// bounded by verdictDisproofReadTimeout on the dashboard's dependency context.
func (h *ContributeWSHub) readVerdictDisproof(repoFull string, number int, claim ghpkg.IssueClaim) bool {
	ctx := context.Background()
	if h.server.deps.Ctx != nil {
		ctx = h.server.deps.Ctx
	}
	ctx, cancel := context.WithTimeout(ctx, verdictDisproofReadTimeout)
	defer cancel()
	return h.server.deps.GHClient.VerdictClaimVerifiedOpen(ctx, repoFull, number, claim)
}

const (
	// verdictDisproofReadTimeout bounds one disproof read.
	verdictDisproofReadTimeout = 2 * time.Second
	// verdictDisproofMemoTTL is how long one disproof answer is reused. A new
	// verification note therefore takes effect within this long; an
	// unreadable timeline is remembered for the same time as "the claim
	// stands", which is what a failed read already meant.
	verdictDisproofMemoTTL = time.Minute
	// verdictDisproofMemoMax bounds the memo; past it the memo is emptied
	// rather than grown, since every entry can be read again.
	verdictDisproofMemoMax = 4096
)

// verdictDisproofKey names one issue and one recorded claim on it. Every
// field VerdictClaimVerifiedOpen decides on is part of the key (the claiming
// pull request, when the claim was first observed, and whether it is a
// merged, non-closing verdict claim), so a claim that changes is read again
// rather than answered from the claim it replaced.
func verdictDisproofKey(repoFull string, number int, claim ghpkg.IssueClaim) string {
	return fmt.Sprintf("%s#%d|%s#%d|%d|%t|%t|%s", strings.ToLower(repoFull), number,
		strings.ToLower(claim.PRRepo), claim.PRNumber, claim.FirstObservedAt.UnixNano(),
		claim.MergedPR, claim.Closing, claim.Source)
}

// verdictDisproofMemo is the short-lived memo of disproof reads.
type verdictDisproofMemo struct {
	mu      sync.Mutex
	entries map[string]verdictDisproofEntry
}

type verdictDisproofEntry struct {
	disproved bool
	at        time.Time
}

func (m *verdictDisproofMemo) get(key string, now time.Time) (disproved, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, found := m.entries[key]
	if !found || now.Sub(entry.at) >= verdictDisproofMemoTTL {
		return false, false
	}
	return entry.disproved, true
}

func (m *verdictDisproofMemo) put(key string, disproved bool, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries == nil || len(m.entries) >= verdictDisproofMemoMax {
		m.entries = map[string]verdictDisproofEntry{}
	}
	m.entries[key] = verdictDisproofEntry{disproved: disproved, at: now}
}

// claimReleasesIssue reports whether a ledger claim does NOT keep an issue
// out of the contribute queue: a merged reference released its remainder
// (#7061), and an open never-merge claim can never deliver the work at all
// (hivecommons/hive#25907). A PR that merged while still labelled
// do-not-merge did deliver, so it keeps the merged-claim hold.
func claimReleasesIssue(c ghpkg.IssueClaim) bool {
	return mergedReferenceClaim(c) || (c.NeverMerges && !c.MergedPR)
}

// mergedReferenceClaim reports whether a claim comes from a merged PR that
// only referenced the issue (`Refs #N`, `Part of #N`).
func mergedReferenceClaim(c ghpkg.IssueClaim) bool {
	return c.MergedPR && c.Reference
}

// openPRLinkingIssue asks the Dependencies.OpenPRLinkingIssue hook whether an
// open PR already links the candidate (hivecommons/hive#14799). Repo
// spellings are tried in the same order and for the same reason as
// issueClaimedByOpenPR. No hook wired (tests, or a hive booted without
// GitHub credentials) reports no link and selection proceeds as before.
func (h *ContributeWSHub) openPRLinkingIssue(candidate contributorAdmissionCandidate) (ghpkg.OpenPRLink, bool) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.OpenPRLinkingIssue == nil {
		return ghpkg.OpenPRLink{}, false
	}
	if link, ok := h.server.deps.OpenPRLinkingIssue(candidate.repoFull, candidate.number, candidate.labels); ok {
		return link, true
	}
	if candidate.repoName != "" && candidate.repoName != candidate.repoFull {
		if link, ok := h.server.deps.OpenPRLinkingIssue(candidate.repoName, candidate.number, candidate.labels); ok {
			return link, true
		}
	}
	return ghpkg.OpenPRLink{}, false
}

// contributorHold asks the Dependencies.ContributorHold hook whether the
// forge says the contributor lane must hold this candidate off. Repo
// spellings are tried as in issueClaimedByOpenPR. No hook wired reports "".
func (h *ContributeWSHub) contributorHold(candidate contributorAdmissionCandidate) string {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.ContributorHold == nil {
		return ""
	}
	if reason := h.server.deps.ContributorHold(candidate.repoFull, candidate.number, candidate.createdAt); reason != "" {
		return reason
	}
	if candidate.repoName != "" && candidate.repoName != candidate.repoFull {
		return h.server.deps.ContributorHold(candidate.repoName, candidate.number, candidate.createdAt)
	}
	return ""
}

// churnTriagedMarker is the label a maintainer applies to say "I have looked
// at the churn on this issue; it is still ordinary work". It clears the churn
// guard for that issue and nothing else — the guard's whole purpose is to ask
// a human a question, so the human's answer has to be able to end it.
//
// It matches the shape CONTRIBUTING already documents for the reporter-
// confirmation gate ("hive: reporter-confirmed"), so an operator who has met
// one of these conventions can guess the other. Matching is case-insensitive
// and whitespace-tolerant, because a label typed by hand is.
const churnTriagedMarker = "hive: churn-triaged"

// issueNeedsHumanTriage reports whether the churn on this candidate has passed
// the #7995 thresholds, via the Dependencies.IssueChurn hook into the same
// ledger IssueClaimed reads. Repo spellings are tried in the same order and
// for the same reason as issueClaimedByOpenPR.
//
// It fails OPEN in every direction that matters: no hook wired (tests, or a
// hive booted without GitHub credentials), no history for the issue, or churn
// below the thresholds all admit the candidate exactly as before. Only a
// positive count of finished pull requests can withhold anything.
func (h *ContributeWSHub) issueNeedsHumanTriage(candidate contributorAdmissionCandidate) (ghpkg.IssueChurn, bool) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.IssueChurn == nil {
		return ghpkg.IssueChurn{}, false
	}
	if hasChurnTriagedLabel(candidate.labels) {
		return ghpkg.IssueChurn{}, false
	}
	churn, ok := h.server.deps.IssueChurn(candidate.repoFull, candidate.number)
	if !ok && candidate.repoName != "" && candidate.repoName != candidate.repoFull {
		churn, ok = h.server.deps.IssueChurn(candidate.repoName, candidate.number)
	}
	// A standing owner direction answers the guard's question for every
	// pull request that came before it: only those opened after the
	// direction count toward the next hold (hivecommons/hive#25980).
	if ok {
		churn = churn.Since(candidate.directionAt)
		if h.simpleWorkflow() {
			churn = churn.WithoutPartialMerges(candidate.labels)
		}
	}
	if !ok || !churn.NeedsHumanTriage() {
		return ghpkg.IssueChurn{}, false
	}
	return churn, true
}

// hasChurnTriagedLabel reports whether a maintainer has already dispositioned
// this issue's churn.
func hasChurnTriagedLabel(labels []string) bool {
	for _, label := range labels {
		if strings.EqualFold(strings.TrimSpace(label), churnTriagedMarker) {
			return true
		}
	}
	return false
}
