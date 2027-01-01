package dashboard

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// verdictSettleTimeout bounds the detached GitHub work settleIssueFromVerdict
// does per completion: up to maxSettlingRefs candidates, each one or two
// round trips.
const verdictSettleTimeout = 90 * time.Second

const (
	verdictReasonKindAlreadyDone = "already_done"

	verdictDispositionAlreadyDoneVerified   = "already-done-verified"
	verdictDispositionAlreadyDoneUnverified = "already-done-unverified"
	verdictDispositionAlreadyDoneLabeled    = "already-done-labeled"
	verdictDispositionAlreadyDoneClosed     = "already-done-closed"
	// The citation verified, but the issue has an open sub-issue, so nothing
	// was recorded, labelled or closed (contribute_parent_children.go).
	verdictDispositionAlreadyDoneOpenSubIssues = "already-done-open-sub-issues"
	// The verdict says the issue closes on the next green run (or its body
	// does) and no post-merge green run has been observed yet
	// (contribute_verdict_check_run.go, hivecommons/hive#23245).
	verdictDispositionAlreadyDoneAwaitingRun = "already-done-awaiting-run"
	// A later run of the issue's referenced check workflow still failed after
	// the cited fix merged, so the already-done claim was rejected
	// (contribute_verdict_check_run.go, hivecommons/hive#23245).
	verdictDispositionAlreadyDoneCheckFailed = "already-done-check-failed"
	// A blocked verdict that named nothing the hive can check was refused
	// and left the item workable (hivecommons/hive#29179).
	verdictDispositionBlockedRefused = "blocked-refused"
)

var (
	mergedPRAlreadyDonePattern = regexp.MustCompile(`(?i)\bmerged\s+(?:pull\s+request|PR)\s*#\d+\b`)
	alreadyDoneReasonPattern   = regexp.MustCompile(`(?i)\b(?:already\s+(?:resolved|fixed|implemented|merged|done)|no[-\s]?op)\b`)
	// workLeftPattern matches a report that names work still to do. A report can
	// cite a merged pull request for one part of an issue and say in the same
	// sentence that another part is open.
	workLeftPattern = regexp.MustCompile(`(?i)\bwhat(?:'s| is)? (?:remains|left)\b|\bnot (?:yet )?done\b|\b(?:keep|leave) (?:this|the) issue open\b`)
)

// settleIssueFromVerdict turns a no_work_needed verdict's citation into a
// verified claim-ledger entry (hivecommons/hive#7871).
//
// The #6869 settle scan only recovers claims from PRs that REFERENCE the
// issue; a fix that landed without mentioning it is invisible, and the issue
// is re-offered every cooldown window to a contributor whose only possible
// verdict is the one the previous contributor already reached. The agent,
// however, DOES find the settling PR and says so in its reason ("already
// merged via #532", "already in upstream/main (e6d3de3)"). This parses those
// references, checks each against GitHub, and records the first that holds
// up exactly as the scan would have — a strong merged claim for a PR merged
// before dispatch or a commit on the default branch, a weak external claim
// for an open PR by someone else. Nothing matched, or no ledger/API wired:
// today's behaviour (the hub's own verdict ledger + cooldown) is unchanged.
//
// The text alone is never trusted. The API check is what turns the claim into
// a fact, and it also defuses a model fabricating "already fixed by #123" (a
// ref that does not exist — a real but unrelated ref is not detectable here
// and is bounded by the claim TTL). An open PR is recorded only when its
// author is not the reporter (hivecommons/hive#7890); a merged PR is a fact
// regardless of who merged it.
// Runs detached from the read loop; callers `go` it.
func (h *ContributeWSHub) settleIssueFromVerdict(repo string, number int, reason string, dispatchedAt time.Time, reporter string) string {
	if h == nil || repo == "" || number <= 0 || reason == "" {
		return ""
	}
	return h.settleIssueFromVerdictWithEvidence(repo, number, reason, "", nil, dispatchedAt, reporter)
}

func (h *ContributeWSHub) settleIssueFromVerdictWithEvidence(repo string, number int, reason, reasonKind string, evidence *VerdictEvidence, dispatchedAt time.Time, reporter string) string {
	if h == nil || repo == "" || number <= 0 {
		return ""
	}
	refs, alreadyDone := alreadyDoneVerdictRefs(repo, number, reason, reasonKind, evidence)
	if len(refs) == 0 {
		refs = ghpkg.ParseSettlingRefs(reason, repo, number)
	}
	if len(refs) == 0 {
		if alreadyDone {
			h.markAlreadyDoneUnverified(repo, number, reporter, reason, evidence, dispatchedAt)
			return verdictDispositionAlreadyDoneUnverified
		}
		return ""
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.RecordIssueClaim == nil {
		if alreadyDone {
			h.markAlreadyDoneUnverified(repo, number, reporter, reason, evidence, dispatchedAt)
			return verdictDispositionAlreadyDoneUnverified
		}
		return ""
	}
	verify := h.settleVerifier
	if verify == nil {
		if h.server.deps.GHClient == nil {
			if alreadyDone {
				h.markAlreadyDoneUnverified(repo, number, reporter, reason, evidence, dispatchedAt)
				return verdictDispositionAlreadyDoneUnverified
			}
			return ""
		}
		verify = h.server.deps.GHClient.VerifySettlingRef
	}
	ctx := h.server.deps.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, verdictSettleTimeout)
	defer cancel()
	var refused []string
	for _, ref := range refs {
		res, err := verify(ctx, repo, number, ref, dispatchedAt)
		if err != nil {
			h.logger.Warn("[contribute-ws] verdict settle: reference check failed",
				"repo", repo, "number", number, "ref", ref.String(), "reason", res.Reason, "error", err.Error())
			if ctx.Err() != nil {
				if alreadyDone {
					h.markAlreadyDoneUnverified(repo, number, reporter, reason, evidence, dispatchedAt)
					return verdictDispositionAlreadyDoneUnverified
				}
				return ""
			}
			continue
		}
		if !res.Settled {
			h.logger.Info("[contribute-ws] verdict settle: reference does not settle the issue",
				"repo", repo, "number", number, "ref", ref.String(), "reason", res.Reason)
			refused = append(refused, ref.String()+": "+res.Reason)
			continue
		}
		claim := res.Claim
		if claim.MergedPR && workLeftPattern.MatchString(reason) {
			const why = "the report itself says work is left"
			h.logger.Info("[contribute-ws] verdict settle: reference does not settle the issue",
				"repo", repo, "number", number, "ref", ref.String(), "reason", why)
			refused = append(refused, ref.String()+": "+why)
			continue
		}
		if !claim.MergedPR && reporter != "" && strings.EqualFold(strings.TrimSpace(claim.PRAuthor), reporter) {
			// hivecommons/hive#7890: an OPEN PR settles the issue only when
			// someone OTHER than the reporter is on it. The reporter citing
			// their own open PR — on anything, related or not — is not an
			// external claim; recording it would let the least-trusted write
			// path defer an issue on its own say-so. Skip to the next ref.
			h.logger.Info("[contribute-ws] verdict settle: open PR is the reporter's own, not an external claim",
				"repo", repo, "number", number, "ref", ref.String(), "pr_author", claim.PRAuthor, "reporter", reporter)
			continue
		}
		// A parent with an open sub-issue is not done on anyone's word: no
		// claim, no likely-done, no already-done, no close.
		if claim.MergedPR {
			if held, disposition := h.verdictHeldForOpenChildren(ctx, repo, number, ref.String(), alreadyDone); held {
				return disposition
			}
			if held, disposition := h.verdictHeldForIssueCheckRun(ctx, repo, number, reason, claim, reporter, dispatchedAt, alreadyDone); held {
				return disposition
			}
		}
		claim.Repo, claim.Issue = repo, number
		claim.Source = ghpkg.ClaimSourceVerdict
		claim.SourceReporter = reporter
		if err := h.server.deps.RecordIssueClaim(claim); err != nil {
			h.logger.Warn("[contribute-ws] verdict settle: recording claim failed",
				"repo", repo, "number", number, "ref", ref.String(), "error", err.Error())
			return ""
		}
		h.logger.Info("[contribute-ws] verdict settle: recorded verified claim from no_work_needed reason",
			"repo", repo, "number", number, "ref", ref.String(),
			"pr_url", claim.PRURL, "pr_author", claim.PRAuthor,
			"merged", claim.MergedPR, "merged_at", claim.MergedAt,
			"weak", claim.Reference || claim.ExternalAuthor, "reporter", reporter)
		// A verified merged claim is what the already-done label stands for,
		// so an earlier unverified verdict's pending cleanup must not take
		// the label off now.
		if claim.MergedPR {
			h.dropUnverifiedAlreadyDoneCleanup(repo, number)
		}
		if err := h.markIssuePRClaim(ctx, repo, number, claim); err != nil && err != ghpkg.ErrNoGitHubClient {
			h.logger.Warn("[contribute-ws] verified PR-claim label failed",
				"repo", repo, "number", number, "ref", ref.String(), "error", err.Error())
		}
		// Pending PR evidence must not inherit the generic no_work_needed offer
		// suppression booked before async verification completed (#8876).
		// Commit-only settlements have no linked PR to verify/confirm from the card,
		// so keep their existing no-work hold behavior.
		// A draft that can never merge covers nothing (#25907), so the report
		// is all that keeps the issue from going straight out again, unless the
		// draft is a hive task's own, which is offered to be finished
		// (hivecommons/hive#27892).
		if claim.PRNumber > 0 && (!claim.NeverMerges ||
			(sameRepoSpelling(coveringPRRepo(claim), repo) && h.verdictDraftIsToFinish(ctx, repo, claim.PRNumber))) {
			h.clearNoWorkVerdict(repo, number)
		}
		if alreadyDone {
			if claim.MergedPR && claim.PRNumber > 0 {
				if err := h.markAlreadyDoneIssue(ctx, repo, number, claim, reporter, true); err != nil {
					if errors.Is(err, ghpkg.ErrReporterConfirmationRequired) {
						return verdictDispositionAlreadyDoneLabeled
					}
					h.logger.Warn("[contribute-ws] already-done verdict mark failed",
						"repo", repo, "number", number, "ref", ref.String(), "close", true, "error", err.Error())
					return verdictDispositionAlreadyDoneVerified
				}
				return verdictDispositionAlreadyDoneClosed
			}
			return verdictDispositionAlreadyDoneVerified
		}
		return ""
	}
	if alreadyDone {
		h.markAlreadyDoneUnverifiedChecked(repo, number, reporter, reason, evidence, dispatchedAt, alreadyDoneCheckedText(refused))
		return verdictDispositionAlreadyDoneUnverified
	}
	return ""
}

// verdictDraftIsToFinish reports that pull request repo#number is a hive
// task's unfinished draft, so the report that names it must not hold its issue
// back: a draft on the repository's own branch is offered to be finished
// (hivecommons/hive#26549), and a fork draft has its own takeover hold
// (hivecommons/hive#27620). A failed read keeps the report.
func (h *ContributeWSHub) verdictDraftIsToFinish(ctx context.Context, repo string, number int) bool {
	facts, read, err := h.readUnfinishedDraftFacts(ctx, repo, number)
	if err != nil {
		h.logger.Warn("[contribute-ws] verdict settle: draft read failed, keeping the report",
			"repo", repo, "number", number, "error", err.Error())
		return false
	}
	return read && isHiveTaskDraft(repo, facts)
}

func alreadyDoneVerdictRefs(repo string, number int, reason, reasonKind string, evidence *VerdictEvidence) ([]ghpkg.SettlingRef, bool) {
	kind := strings.ToLower(strings.TrimSpace(reasonKind))
	structured := kind == verdictReasonKindAlreadyDone
	alreadyDone := structured || mergedPRAlreadyDonePattern.MatchString(reason) || alreadyDoneReasonPattern.MatchString(reason)
	if !alreadyDone {
		return nil, false
	}
	var refs []ghpkg.SettlingRef
	if evidence != nil {
		if evidence.PR > 0 {
			refs = append(refs, ghpkg.SettlingRef{Repo: repo, Number: evidence.PR})
		}
		if commit := strings.TrimSpace(evidence.Commit); commit != "" {
			refs = append(refs, ghpkg.SettlingRef{Repo: repo, SHA: commit})
		}
	}
	if len(refs) == 0 {
		refs = ghpkg.ParseSettlingRefs(reason, repo, number)
	}
	return refs, true
}

func (h *ContributeWSHub) markIssuePRClaim(ctx context.Context, repo string, number int, claim ghpkg.IssueClaim) error {
	if h != nil && h.issuePRClaimMarker != nil {
		return h.issuePRClaimMarker(ctx, repo, number, claim)
	}
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return ghpkg.ErrNoGitHubClient
	}
	if !claim.MergedPR {
		// The open PR covering the issue is a fact for the stage engine
		// (ADR-0025): it derives stage/040-covered-by-pr (hivecommons/hive#12436)
		// and the issue stage reconciler keeps it in step from the next
		// enumeration on (the PR's own stage is never mirrored onto the
		// issue, hivecommons/hive#12451).
		gh := h.server.deps.GHClient
		if err := gh.EnsureCoveredByPRLabel(ctx, repo); err != nil {
			return err
		}
		prRepo := claim.PRRepo
		if prRepo == "" {
			prRepo = repo
		}
		return gh.StageFacts().CoveredBy(ctx, gh.IssueStageRef(repo, number), gh.PRStageRef(prRepo, claim.PRNumber))
	}
	label := ghpkg.LikelyDoneLabel
	if err := h.server.deps.GHClient.EnsureIssueLabel(ctx, repo, label, ghpkg.LikelyDoneLabelColor, ghpkg.LikelyDoneLabelDescription); err != nil {
		return err
	}
	return h.server.deps.GHClient.AddLabels(ctx, repo, number, []string{label})
}

// removeUnverifiedAlreadyDoneLabel takes the already-done label off an issue
// whose verdict did not verify, when the hive itself added it after the task
// was dispatched (a relay labelling on the task credential). It reports
// whether it removed the label; a label that is already gone, one a person
// added, or one the hive added before dispatchedAt is no error and stays
// where it is. The caller logs a failure and queues the retry
// (contribute_already_done_cleanup.go).
func (h *ContributeWSHub) removeUnverifiedAlreadyDoneLabel(ctx context.Context, repo string, number int, dispatchedAt time.Time) (bool, error) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return false, nil
	}
	label := config.HubConfig{}.ContributeAlreadyDoneLabelOrDefault()
	if h.server.deps.Config != nil {
		label = h.server.deps.Config.HubView().ContributeAlreadyDoneLabelOrDefault()
	}
	removed, err := h.server.deps.GHClient.RemoveHiveLabelAddedSince(ctx, repo, number, label, dispatchedAt)
	if err != nil {
		return false, err
	}
	if removed && h.logger != nil {
		h.logger.Info("[contribute-ws] removed the already-done label the relay applied to an unverified verdict",
			"repo", repo, "number", number, "label", label)
	}
	return removed, nil
}

// noteAlreadyDoneUnverified posts the claim-worded comment for an already-done
// verdict with no verifiable evidence. It applies no label: the already-done
// label means verified, and hive/likely-done means an API-verified merged PR
// (the claim-label sync removes it from any issue without one). It reports
// whether it posted the comment; one already on the issue is left alone.
func (h *ContributeWSHub) noteAlreadyDoneUnverified(ctx context.Context, repo string, number int, reporter string, hold time.Duration, checked string) (bool, error) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return false, ghpkg.ErrNoGitHubClient
	}
	label := config.HubConfig{}.ContributeAlreadyDoneLabelOrDefault()
	if h.server.deps.Config != nil {
		label = h.server.deps.Config.HubView().ContributeAlreadyDoneLabelOrDefault()
	}
	who := "a contributor"
	if r := strings.TrimSpace(reporter); r != "" {
		who = "contributor " + r
	}
	checkedNote := ""
	if c := strings.TrimSpace(checked); c != "" {
		checkedNote = "The hive checked what the report cited and did not accept it as proof: " + c + ". "
	}
	body := fmt.Sprintf("Hive: %s reports this issue may already be resolved, but cited no PR or commit the hive could verify, so it is not labelled `%s`. "+
		"%sIt is withheld from contributor offers for up to %d days (new activity on the issue lifts that hold sooner); a maintainer should confirm whether work remains.",
		who, label, checkedNote, int(hold.Hours()/24))
	ok, err := h.server.deps.GHClient.IssueCommentsContain(ctx, repo, number, body)
	if err != nil || ok {
		return false, err
	}
	if err := h.server.deps.GHClient.CreateIssueComment(ctx, repo, number, body); err != nil {
		return false, err
	}
	return true, nil
}

func (h *ContributeWSHub) markAlreadyDoneIssue(ctx context.Context, repo string, number int, claim ghpkg.IssueClaim, reporter string, closeIssue bool) error {
	if h != nil && h.alreadyDoneMarker != nil {
		return h.alreadyDoneMarker(ctx, repo, number, claim, reporter, closeIssue)
	}
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return ghpkg.ErrNoGitHubClient
	}
	if closeIssue {
		client := h.server.deps.GHClient
		item, err := client.WritebackItemForNumber(ctx, repo, number)
		if err != nil {
			return err
		}
		if d := client.WritebackAllowed(repo, item, writeback.KindIssueClose, "close issue already resolved by a merged PR"); !d.Allowed {
			return fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Detail)
		}
	}
	label := config.HubConfig{}.ContributeAlreadyDoneLabelOrDefault()
	if h.server.deps.Config != nil {
		label = h.server.deps.Config.HubView().ContributeAlreadyDoneLabelOrDefault()
	}
	evidence := alreadyDoneEvidenceText(claim)
	action := fmt.Sprintf("added the `%s` label so this is withheld from contributor offers", label)
	if closeIssue {
		action = fmt.Sprintf("added the `%s` label and closing as completed if the issue close gate allows", label)
	}
	body := fmt.Sprintf("Hive: already resolved by %s (found by contributor %s); %s.", evidence, strings.TrimSpace(reporter), action)
	if strings.TrimSpace(reporter) == "" {
		body = fmt.Sprintf("Hive: already resolved by %s; %s.", evidence, action)
	}
	if ok, err := h.server.deps.GHClient.IssueCommentsContain(ctx, repo, number, body); err == nil && !ok {
		if err := h.server.deps.GHClient.CreateIssueComment(ctx, repo, number, body); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := h.server.deps.GHClient.EnsureIssueLabel(ctx, repo, label, "8250df", "Hive contributor found this issue already resolved; remove if work remains"); err != nil {
		return err
	}
	if err := h.server.deps.GHClient.AddLabels(ctx, repo, number, []string{label}); err != nil {
		return err
	}
	// A verified already-done supersedes an earlier hive/verified-open, so
	// the issue never wears both verdicts.
	// Best-effort: the stage sweep settles a pair left behind.
	_ = h.server.deps.GHClient.RemoveLabelsFresh(ctx, repo, number, ghpkg.VerifiedOpenLabel) // writeback:solicited the contributor's verified already-done verdict
	if !closeIssue {
		return nil
	}
	return h.server.deps.GHClient.CloseIssue(ctx, repo, number, ghpkg.IssueCloseOptions{ // writeback:gated
		StateReason: ghpkg.IssueStateReasonCompleted,
	})
}

func alreadyDoneEvidenceText(claim ghpkg.IssueClaim) string {
	if claim.PRNumber > 0 {
		return fmt.Sprintf("#%d", claim.PRNumber)
	}
	if claim.PRURL != "" {
		parts := strings.Split(strings.TrimRight(claim.PRURL, "/"), "/")
		if len(parts) > 0 {
			last := parts[len(parts)-1]
			if len(last) > 12 {
				last = last[:12]
			}
			return last
		}
		return claim.PRURL
	}
	return "the contributor's already-done verdict"
}
