package dashboard

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/gfi"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Close an issue on a worker's verified "nothing is left" (hivecommons/hive#27312).
//
// A worker looks at an issue, finds every part of it merged, and says so with
// the pull requests that did the work. Until now the row then asked the owner
// "A worker says nothing is left. Close it?", and the owner pressed Close after
// reading the same pull request numbers. Three of those on 2026-12-27:
// hivecommons/hive#27300 (the fix merged two minutes after the task was handed
// out, so the settle check refused it as "merged after dispatch"),
// hivecommons/docs#966 (partly addressed, which the hive never closes by
// itself) and hivecommons/pluk#752.
//
// The hive now checks the report itself and closes the issue as completed when
// all of this holds:
//
//   - the report comes from a worker the hive already trusts to act
//     unattended: one of the hive's own identities, a worker running under an
//     owner's account, or a contributor at the trusted tier or above (the
//     same tier table the role floors use, trustTierRank) — and the login it
//     comes as is a proven identity: either the server resolved the login
//     itself (the lane release path, resolveVerifiedContributorIdentity) or
//     the contributor profile behind it carries GitHubVerifiedAt, the proof
//     reissue-token's GitHub-token validation writes. The WS relay path's
//     only handshake credential is the registration token, whose login is
//     self-asserted at the unauthenticated register endpoint, so a login
//     that is neither resolved nor verified is a name anybody could have
//     registered — including an owner's or the hive's own — and triggers
//     nothing, however well its report is cited;
//   - at least one of the merged pull requests it names mentions this issue
//     (ghpkg.PRTextReferencesIssue);
//   - the report names at least one pull request, every pull request it names
//     is merged, and each is in the issue's own organization;
//   - the report does not say that work is left;
//   - the issue has no unticked task-list box and no open sub-issue;
//   - the issue wears no label that asks for a person (needs-human, a hold,
//     the hive's own question labels, stage/045-needs-decision, human-only);
//   - the issue check-run hold the settle check enforced applies here too
//     (verdictHeldForIssueCheckRun, hivecommons/hive#23245): a later run of
//     the issue's referenced check workflow that still failed after the
//     cited merges is evidence the issue is not done, and a report that the
//     issue closes on the next green run waits for that run. The hold is
//     enforced on what could be read, exactly as the settle check enforces
//     it: a check-run lookup that errors does not by itself keep the ask.
//
// The close is a settlement like the settle check's: what the report cited
// is recorded in the claim ledger first (a merged claim for every cited pull
// request, hivecommons/hive#7871; the ledger keeps one claim per issue, so
// the last cited pull request wins), so a reopened issue does not start
// churn and partial-coverage accounting from nothing.
//
// Anything else, including a number that cannot be read, keeps today's
// behaviour: the owner is asked. hub.close_on_verified_report switches it
// (on by default).
//
// A mention is the only relevance check there is: the hive cannot read whether
// a merged pull request finished the issue. That is why the report must come
// from a trusted worker. A report from anyone else, however well cited, keeps
// asking the owner. A wrong close is undone with /reopen, and the comment
// lists exactly what was checked.

// verifiedCloseMinTier is the contributor trust tier a report needs before the
// hive closes an issue on it.
const verifiedCloseMinTier = "trusted"

// verifiedCloseTrusted is the trust rule: the hive itself, an owner's account,
// or a contributor whose tier is at or above verifiedCloseMinTier in the role
// floors' own table.
func verifiedCloseTrusted(hiveIdentity, owner bool, tier string) bool {
	return hiveIdentity || owner || trustTierRank[normalizeAgentRole(tier)] >= trustTierRank[verifiedCloseMinTier]
}

// verifiedCloseReporterTrusted applies it to the login that reported.
// reporterProven says the server resolved that login itself: the lane release
// path hands the close an identity that came from
// resolveVerifiedContributorIdentity (a session the auth middleware
// validated, or a GitHub token checked against the API). The WS relay path
// passes false — its only handshake credential is the registration token,
// whose login is self-asserted at the unauthenticated register endpoint
// (api_contribute.go) — so there the proof is the contributor profile's
// GitHubVerifiedAt, set only by reissue-token's GitHub-token validation
// (contribute_profiles.go). A login that is neither server-resolved nor
// GitHub-verified is a name anybody could have registered, including an
// owner's or the hive's own: no branch of the trust rule runs for it, and
// the owner is asked.
func (h *ContributeWSHub) verifiedCloseReporterTrusted(reporter string, reporterProven bool) bool {
	reporter = strings.TrimSpace(reporter)
	if h == nil || h.server == nil || reporter == "" {
		return false
	}
	tier := ""
	proven := reporterProven
	// The profile is read by the login it is filed under and must name the
	// same login back (the guard findContributorByVerifiedLogin uses), so a
	// hand-edited file cannot lend another login its tier or its proof.
	if p, err := loadContributorProfile(reporter); err == nil && p != nil && strings.EqualFold(strings.TrimSpace(p.GitHubUsername), reporter) {
		tier = p.TrustTier
		proven = proven || strings.TrimSpace(p.GitHubVerifiedAt) != ""
	}
	if !proven {
		return false
	}
	hive := h.server.deps != nil && h.server.deps.GHClient != nil && h.server.deps.GHClient.IsHiveAuthorLogin(reporter)
	return verifiedCloseTrusted(hive, h.server.isOwnerLogin(reporter), tier)
}

// verifiedCloseForge is what the close reads and writes on the forge. Tests
// substitute a fixture (ContributeWSHub.verifiedCloseForge).
type verifiedCloseForge interface {
	IssueCloseFacts(ctx context.Context, repo string, number int) (ghpkg.IssueCloseFacts, error)
	CitedItem(ctx context.Context, repo string, number int) (ghpkg.CitedItem, error)
	// CloseVerified closes the issue as completed and posts comment. It
	// returns the close gate's refusal unchanged.
	CloseVerified(ctx context.Context, repo string, number int, comment string) error
}

// verifiedCloseAsksPerson is the label on an issue that asks for a person, ""
// when none does.
func verifiedCloseAsksPerson(labels []string) string {
	for _, l := range labels {
		name := strings.TrimSpace(l)
		switch {
		case escalation.HasNeedsHumanLabel([]string{name}),
			ghpkg.HasHoldLabel([]string{name}),
			ghpkg.IsHiveGateLabel(name),
			strings.EqualFold(name, gfi.SkipHumanOnly),
			strings.EqualFold(name, stagelabels.IssueNeedsDecision.Label()):
			return name
		}
	}
	return ""
}

// verifiedCloseVerdict decides from what was read. evidence lists the merged
// pull requests, as the comment names them; refusal says in plain words why
// the issue is not closed, "" when it may be.
func verifiedCloseVerdict(repo string, number int, reason string, issue ghpkg.IssueCloseFacts, cited []ghpkg.CitedItem) (evidence []string, refusal string) {
	owner, _, _ := strings.Cut(repo, "/")
	switch {
	case issue.PullRequest:
		return nil, "it is a pull request, not an issue"
	case issue.State != "open":
		return nil, "the issue is not open"
	case workLeftPattern.MatchString(reason):
		return nil, "the report itself says work is left"
	}
	if label := verifiedCloseAsksPerson(issue.Labels); label != "" {
		return nil, "the issue wears the " + label + " label, which asks for a person"
	}
	if n := ghpkg.UncheckedTaskBoxes(issue.Body); n > 0 {
		if n == 1 {
			return nil, "one task-list box in the issue is not ticked"
		}
		return nil, strconv.Itoa(n) + " task-list boxes in the issue are not ticked"
	}
	mentioned := false
	for _, c := range cited {
		name := ghpkg.BlockedRef{Repo: c.Repo, Number: c.Number}.From(repo)
		citedOwner, _, _ := strings.Cut(c.Repo, "/")
		switch {
		case !strings.EqualFold(citedOwner, owner):
			return nil, name + " is in another organization"
		case !c.Found:
			return nil, name + " could not be read"
		case !c.PullRequest:
			continue // an issue the report mentions is not evidence either way
		case !c.Merged && c.State == "open":
			return nil, name + " is still open"
		case !c.Merged:
			return nil, name + " was closed without merging"
		}
		evidence = append(evidence, name)
		mentioned = mentioned || ghpkg.PRTextReferencesIssue(c.Title, c.Body, c.Repo, c.Number, repo, number)
	}
	if len(evidence) == 0 {
		return nil, "the report names no merged pull request"
	}
	if !mentioned {
		return nil, "none of the pull requests the report names mentions this issue"
	}
	return evidence, ""
}

// verifiedCloseComment is the hive's comment on an issue it closes this way.
// It carries no mention and no link a worker wrote.
func verifiedCloseComment(evidence []string, reason string) string {
	var b strings.Builder
	b.WriteString("Hive: closing this as completed. A trusted worker reported that nothing is left, and the hive checked what it cited:\n\n")
	for _, e := range evidence {
		b.WriteString("- " + e + " is merged\n")
	}
	b.WriteString("\nThe issue has no unticked task-list box, no open sub-issue and no label that asks for a person.")
	if note := strings.ReplaceAll(workerFindingText(reason), "<", "&lt;"); note != "" {
		b.WriteString(" The worker said: " + note + ".")
	}
	b.WriteString("\n\nIf work remains, reopen the issue or comment `/reopen` and say what is left.")
	return b.String()
}

// closeVerifiedReportEnabled resolves hub.close_on_verified_report.
func (h *ContributeWSHub) closeVerifiedReportEnabled() bool {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return false
	}
	return h.server.deps.Config.HubView().CloseOnVerifiedReportEnabled()
}

// closeIssueOnVerifiedReport closes repo#number when a worker's "nothing is
// left" report holds up (see the top of this file). It reports whether it
// closed the issue, and otherwise why not ("" when the setting is off or
// nothing could be read). dispatchedAt and reporter are the task's, as for the
// settle check; reporterProven says the server resolved the reporter's login
// itself (verifiedCloseReporterTrusted). It runs off the request, like the
// settle check.
func (h *ContributeWSHub) closeIssueOnVerifiedReport(repo string, number int, reason string, dispatchedAt time.Time, reporter string, reporterProven bool) (closed bool, refusal string) {
	if !h.closeVerifiedReportEnabled() || number <= 0 || strings.TrimSpace(reason) == "" {
		return false, ""
	}
	full := h.server.canonicalLaneRepo(repo)
	// Every refusal below logs one line and keeps the ask.
	log := func(why string) (bool, string) {
		if h.logger != nil {
			h.logger.Info("[contribute-ws] verified report: issue not closed; the owner is asked", "repo", full, "number", number, "reason", why)
		}
		return false, why
	}
	// Before any forge read: an untrusted report costs nothing and closes
	// nothing.
	if !h.verifiedCloseReporterTrusted(reporter, reporterProven) {
		return log("the report is not from a worker the hive trusts (the hive, an owner's worker, or a contributor at the " + verifiedCloseMinTier + " tier or above) or its login is not a proven identity (no GitHubVerifiedAt)")
	}
	forge := h.verifiedCloseForge
	if forge == nil {
		if h.server.deps.GHClient == nil {
			return false, ""
		}
		forge = ghVerifiedCloseForge{h.server.deps.GHClient}
	}
	var refs []ghpkg.SettlingRef
	for _, r := range ghpkg.ParseSettlingRefs(reason, full, number) {
		if r.Number > 0 {
			refs = append(refs, r)
		}
	}
	if len(refs) == 0 {
		return log("the report names no pull request")
	}
	if detail, paused := h.server.repoWritesPaused(full); paused {
		return log("repository writes are paused: " + detail)
	}
	ctx := h.server.deps.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, verdictSettleTimeout)
	defer cancel()
	issue, err := forge.IssueCloseFacts(ctx, full, number)
	if err != nil {
		return log("the issue could not be read: " + err.Error())
	}
	cited := make([]ghpkg.CitedItem, 0, len(refs))
	for _, r := range refs {
		item, err := forge.CitedItem(ctx, r.Repo, r.Number)
		if err != nil {
			return log(r.String() + " could not be read: " + err.Error())
		}
		cited = append(cited, item)
	}
	evidence, refusal := verifiedCloseVerdict(full, number, reason, issue, cited)
	if refusal != "" {
		return log(refusal)
	}
	if held, _ := h.verdictHeldForOpenChildren(ctx, full, number, strings.Join(evidence, ", "), false); held {
		return log("a sub-issue is still open, or the sub-issues could not be read")
	}
	// The issue check-run hold the settle check enforced for every verified
	// merged-PR claim (contribute_verdict_check_run.go, hivecommons/hive#23245):
	// a later run of the issue's referenced check workflow that still failed
	// after the cited merges is evidence the issue is not done, and a report
	// that the issue closes on the next green run waits for that run. The
	// claim anchors "later" at the newest merge among the cited pull
	// requests, so a run only counts when it is after all of them.
	claim := ghpkg.IssueClaim{Repo: full, Issue: number, MergedPR: true}
	for _, c := range cited {
		if !c.PullRequest || !c.Merged {
			continue
		}
		if claim.PRNumber == 0 {
			claim.PRNumber, claim.PRRepo = c.Number, c.Repo
		}
		if c.MergedAt.After(claim.MergedAt) {
			claim.MergedAt = c.MergedAt
		}
	}
	if held, disposition := h.verdictHeldForIssueCheckRun(ctx, full, number, reason, claim, reporter, dispatchedAt, false); held {
		if disposition == verdictDispositionAlreadyDoneCheckFailed {
			return log("a later run of the issue's referenced check still failed after the cited merge")
		}
		return log("the report says the issue closes on a later green run, and that run has not been seen yet")
	}
	// What the report cited is recorded exactly as the settle check records
	// it (hivecommons/hive#7871): a merged claim for every cited pull
	// request — the ledger keeps one claim per issue, so the last cited
	// pull request wins — so a reopened issue does not start churn and
	// partial-coverage accounting from nothing. A record that fails keeps
	// the ask rather than closing without the ledger.
	if record := h.server.deps.RecordIssueClaim; record != nil {
		for _, c := range cited {
			if !c.PullRequest || !c.Merged {
				continue
			}
			if err := record(ghpkg.IssueClaim{
				Repo: full, Issue: number,
				PRNumber: c.Number, PRRepo: c.Repo, PRURL: c.PRURL, PRAuthor: c.PRAuthor,
				ObservedAt: time.Now(), MergedPR: true, MergedAt: c.MergedAt,
				Source: ghpkg.ClaimSourceVerdict, SourceReporter: reporter,
			}); err != nil {
				return log("recording the claim for " + ghpkg.BlockedRef{Repo: c.Repo, Number: c.Number}.From(repo) + " failed: " + err.Error())
			}
		}
	}
	// A verified merged claim is what the already-done label stands for, so
	// an earlier unverified verdict's pending cleanup must not take the label
	// off now, and the issue wears the claim label the settle path adds.
	h.dropUnverifiedAlreadyDoneCleanup(full, number)
	if err := h.markIssuePRClaim(ctx, full, number, claim); err != nil && err != ghpkg.ErrNoGitHubClient && h.logger != nil {
		h.logger.Warn("[contribute-ws] verified report: claim label failed", "repo", full, "number", number, "error", err.Error())
	}
	if err := forge.CloseVerified(ctx, full, number, verifiedCloseComment(evidence, reason)); errors.Is(err, errVerifiedCloseCommentFailed) {
		if h.logger != nil {
			h.logger.Warn("[contribute-ws] verified report: closed the issue, but the comment failed", "repo", full, "number", number, "error", err.Error())
		}
	} else if err != nil {
		return log("the close was refused: " + err.Error())
	}
	if h.logger != nil {
		h.logger.Info("[contribute-ws] verified report: closed the issue as completed", "repo", full, "number", number, "evidence", evidence)
	}
	h.clearNoWorkVerdict(repo, number)
	h.server.laneSnapshots().invalidate()
	return true, ""
}

// settleThenCloseVerified is what a "nothing is left" report on an issue
// starts: the close above, and when that does not apply the older settle
// check, which records what the report cites and asks the owner.
// reporterProven says the server resolved the reporter's login itself
// (verifiedCloseReporterTrusted): true from the lane release path, false from
// the WS relay path, whose registration login is self-asserted.
func (h *ContributeWSHub) settleThenCloseVerified(repo string, number int, reason, reasonKind string, evidence *VerdictEvidence, dispatchedAt time.Time, reporter string, reporterProven bool) string {
	if h == nil {
		return ""
	}
	if closed, _ := h.closeIssueOnVerifiedReport(repo, number, reason, dispatchedAt, reporter, reporterProven); closed {
		return verdictDispositionAlreadyDoneClosed
	}
	return h.settleIssueFromVerdictWithEvidence(repo, number, reason, reasonKind, evidence, dispatchedAt, reporter)
}

// ghVerifiedCloseForge is the live forge.
type ghVerifiedCloseForge struct{ *ghpkg.Client }

func (f ghVerifiedCloseForge) CloseVerified(ctx context.Context, repo string, number int, comment string) error {
	item, err := f.WritebackItemForNumber(ctx, repo, number)
	if err != nil {
		return err
	}
	if d := f.WritebackAllowed(repo, item, writeback.KindIssueClose, "close issue a worker's verified report says is done"); !d.Allowed {
		return fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Detail)
	}
	// Close first: a comment that says "closing" on an issue the close gate
	// then keeps open would be wrong.
	if err := f.CloseIssue(ctx, repo, number, ghpkg.IssueCloseOptions{StateReason: ghpkg.IssueStateReasonCompleted}); err != nil { // writeback:gated
		return err
	}
	if err := f.CreateIssueComment(ctx, repo, number, comment); err != nil { // writeback:solicited the worker's own report on this item
		return errors.Join(errVerifiedCloseCommentFailed, err)
	}
	return nil
}

// errVerifiedCloseCommentFailed marks a close that went through without its
// comment.
var errVerifiedCloseCommentFailed = errors.New("the issue is closed, but the comment could not be posted")

// The issue-close permission behind verified-close dispatch
// (hivecommons/hive#29428).
//
// Close-only work — an issue whose terminal action is closing it, not opening
// a pull request — is handed only to a contributor the hub has verified holds
// a repository permission that can close issues. The observation is cached
// briefly so one denied worker does not turn every dispatch pass into a
// permission read.

const closeCapabilityObservationTTL = 5 * time.Minute

type closeCapabilityObservation struct {
	allowed  bool
	verified time.Time
}

func closeCapabilityKey(repoFull, username string) string {
	return strings.ToLower(strings.TrimSpace(username)) + "\x00" + strings.ToLower(strings.TrimSpace(repoFull))
}

// contributorCanCloseIssue verifies the contributor's effective permission on
// the target repository. Issue triage can close issues without code-write,
// while read-only and unverified identities cannot. The caller's context
// bounds the forge read (a selection pass hands its budget so the lookup
// cannot stall the selectMu section past it; a caller with no budget of its
// own passes the hub's standalonePermissionCtx). A failed lookup is denied,
// never cached as a capability observation, so a transient error costs one
// pass, not the TTL.
func (h *ContributeWSHub) contributorCanCloseIssue(ctx context.Context, repoFull, username string) (bool, error) {
	key := closeCapabilityKey(repoFull, username)
	now := time.Now()
	h.closeCapabilitiesMu.Lock()
	if cached, ok := h.closeCapabilities[key]; ok && now.Sub(cached.verified) < closeCapabilityObservationTTL {
		allowed := cached.allowed
		h.closeCapabilitiesMu.Unlock()
		if allowed {
			return true, nil
		}
		return false, errors.New("contributor has no verified issue-close permission")
	}
	h.closeCapabilitiesMu.Unlock()

	level, err := h.contributorPermissionLevelCtx(ctx, repoFull, username)
	allowed := err == nil && contributorLevelCanCloseIssue(level)
	if err == nil {
		h.closeCapabilitiesMu.Lock()
		if h.closeCapabilities == nil {
			h.closeCapabilities = make(map[string]closeCapabilityObservation)
		}
		h.closeCapabilities[key] = closeCapabilityObservation{allowed: allowed, verified: now}
		h.closeCapabilitiesMu.Unlock()
	}
	if err != nil {
		return false, err
	}
	if !allowed {
		return false, fmt.Errorf("contributor repository permission %q cannot close issues", level)
	}
	return true, nil
}

func contributorLevelCanCloseIssue(level string) bool {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "admin", "maintain", "write", "triage":
		return true
	default:
		return false
	}
}

// closeCapabilityWait reports a terminal-close row that has recently been
// checked for dispatch and found no close-capable contributor. A positive
// observation wins so a capable worker leaves the row actionable.
func (h *ContributeWSHub) closeCapabilityWait(repoFull string) (waiting bool, checked int) {
	if h == nil {
		return false, 0
	}
	now := time.Now()
	repoFull = strings.ToLower(strings.TrimSpace(repoFull))
	denied := 0
	h.closeCapabilitiesMu.Lock()
	for key, observation := range h.closeCapabilities {
		_, repo, ok := strings.Cut(key, "\x00")
		if !ok || repo != repoFull || now.Sub(observation.verified) >= closeCapabilityObservationTTL {
			continue
		}
		checked++
		if observation.allowed {
			h.closeCapabilitiesMu.Unlock()
			return false, checked
		}
		denied++
	}
	h.closeCapabilitiesMu.Unlock()
	return denied > 0 && denied == checked, checked
}
