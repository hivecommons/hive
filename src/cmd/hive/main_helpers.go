package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/holdguard"
	"github.com/hivecommons/hive/pkg/intent"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

var (
	holdGuardStoreOnce sync.Once
	holdGuardStore     *holdguard.Store
)

// getHoldGuardStore lazily loads the hold-gate snapshot ledger (#5589) — a
// sidecar to (never a tenant of) the escalation store, so the formally
// verified escalation Entry lifecycle is untouched by this concern.
func getHoldGuardStore() *holdguard.Store {
	holdGuardStoreOnce.Do(func() {
		holdGuardStore = holdguard.DefaultStore()
	})
	return holdGuardStore
}

// holdGuardHumanChangeRequests resolves the decision ledger the hold guard
// reads operator approvals from; tests swap in a memory-only store.
var holdGuardHumanChangeRequests = func() review.HumanChangeRequestStore {
	return review.DefaultHumanChangeRequests()
}

// holdGuardOperatorApproval reports the trusted merger whose recorded
// approval (dashboard Approve or `/hive decision approve`,
// pr_decision_operator.go) stands against exactly headSHA on repo#number.
// The record is head-scoped — a newer head supersedes it — so it is proof
// the person reviewed the tree on the branch now, which the gate-lift
// timeline cannot show when the hive removed the label for them. Fails
// closed: no record, a change request, a carried approval, an unknown or
// untrusted actor, or an empty head never cover the head. The one head change that does not
// supersede the record is the hive's own base refresh — a merge of the base
// branch by the App that leaves the PR's diff as the person saw it — which
// carries the approval onto the new head first (hivecommons/hive#15649).
func holdGuardOperatorApproval(ctx context.Context, cfg *config.Config, ghClient *github.Client, repo string, number int, headSHA string) (string, bool) {
	headSHA = strings.TrimSpace(headSHA)
	if cfg == nil || headSHA == "" {
		return "", false
	}
	store := holdGuardHumanChangeRequests()
	if store == nil {
		return "", false
	}
	req, ok := ghClient.RecordedDecisionFor(ctx, store, repo, number, headSHA)
	if !ok || !req.IsApproval() || !strings.EqualFold(strings.TrimSpace(req.HeadSHA), headSHA) {
		return "", false
	}
	// Adoption carries admission onto the copy's initial head, not proof
	// that the approver reviewed that head. It cannot lift a drifted hold.
	if strings.HasPrefix(req.Body, "approve (carried") {
		return "", false
	}
	login := strings.TrimSpace(req.Actor)
	if !trustedMergerFunc(cfg)(login) {
		return "", false
	}
	return login, true
}

// enforceHoldGuard closes #5589: a hold-gated PR that accumulates commits —
// from ANY author, but especially from other agents via contaminated worktree
// bases — must not sail into the merge lanes when the hold lifts, because the
// diff the human approved under the hold is no longer the diff that merges.
//
// Per eval tick it (1) snapshots the head SHA + commit/author sets of every
// newly-held PR (first-held snapshot wins), (2) on lift compares the current
// head against the snapshot — an unchanged head pins the entire history, so
// the entry simply clears — and (3) on drift posts a one-time evidence
// comment naming the unreviewed commits and authors (plain text, no
// @-mentions), re-applies the hold label so every merge lane re-gates, and
// re-arms the snapshot at the drifted head so the NEXT human lift is the
// fresh approval. Side-effect ordering fails safe: the comment must land
// before the label (a bare re-hold with no explanation is exactly the silent
// state this guard exists to prevent), and the snapshot only re-arms after
// the label sticks (re-arming first would make the next tick read the drifted
// head as clean and merge it).
//
// Returns the drifted PR keys ("repo/number", matching writeMergeEligible's
// hold-set keying) so the SAME tick's merge-eligible artifact already
// excludes them — no one-tick window between detection and the re-applied
// label reaching enumeration.
func enforceHoldGuard(
	ctx context.Context,
	cfg *config.Config,
	ghClient *github.Client,
	writer forge.IssueWriter,
	actionable *github.ActionableResult,
	logger *slog.Logger,
	selfAuthHoldEnabledOverride ...func(string) bool,
) map[string]bool {
	reReview := map[string]bool{}
	if actionable == nil {
		return reReview
	}
	store := getHoldGuardStore()
	org := ""
	selfAuthHoldEnabledForRepo := func(string) bool { return true }
	if cfg != nil {
		selfAuthHoldEnabledForRepo = cfg.SelfAuthorizationHoldEnabledForRepo
		org = cfg.Project.Org
	}
	if len(selfAuthHoldEnabledOverride) > 0 && selfAuthHoldEnabledOverride[0] != nil {
		selfAuthHoldEnabledForRepo = selfAuthHoldEnabledOverride[0]
	}

	// GitHub reads for one PR. On a mixed hive a PR on another forge gets
	// none: a same-named GitHub repo's commits or timeline must never pin
	// or accept its head (hivecommons/hive#19709). Without them the guard
	// fails closed into the drift path, and its comment and label still go
	// through the forge-aware writer.
	ghReads := func(repo string) *github.Client { return githubClientForRepo(cfg, ghClient, repo) }

	fetchCommits := func(repo string, number int) []holdguard.Commit {
		client := ghReads(repo)
		if client == nil {
			return nil
		}
		got, err := client.ListPRCommits(ctx, repo, number)
		if err != nil {
			// The head SHA alone still pins the tree; a missing commit list
			// only degrades the drift comment's evidence, never the gate.
			logger.Warn("hold guard: commit list unavailable", "repo", repo, "pr", number, "error", err)
			return nil
		}
		commits := make([]holdguard.Commit, 0, len(got))
		for _, c := range got {
			commits = append(commits, holdguard.Commit{SHA: c.SHA, Author: c.Author, Title: c.Title, Parents: c.Parents})
		}
		return commits
	}

	// (1) Snapshot newly-held PRs; keep long-standing holds out of retention's
	// reach. The FIRST held observation is the baseline — later pushes while
	// still held must show up as drift at lift time, not become the baseline.
	for _, h := range actionable.Hold.Items {
		if h.Type != "pr" {
			continue
		}
		repo := fullRepoName(h.Repo, org)
		if _, ok := store.Recorded(repo, h.Number); ok {
			// Still held: remember the head seen under the gate, the
			// hive's own proof that it predates any later lift (#13603).
			store.Touch(repo, h.Number, h.HeadSHA)
			continue
		}
		if h.HeadSHA == "" {
			// Enumeration carried no head for this hold (sparse response);
			// nothing to pin yet — retry next tick.
			continue
		}
		if store.Snapshot(repo, h.Number, h.HeadSHA, fetchCommits(h.Repo, h.Number)) {
			logger.Info("hold guard: snapshot recorded for hold-gated PR",
				"repo", repo, "pr", h.Number, "head_sha", h.HeadSHA)
		}
	}

	// A standing GitHub approval can resolve only the guard's own re-hold.
	// Keep the ledger at the approved head so a later push still detects drift.
	if ghClient != nil && writer != nil {
		if remover, ok := writer.(interface {
			RemoveLabel(context.Context, string, int, string) error
		}); ok {
			for _, pr := range actionable.PRs.Held {
				if pr.HeadSHA == "" {
					continue
				}
				hasLabel := false
				for _, label := range pr.Labels {
					if strings.EqualFold(label, github.DecisionNeededLabelName()) {
						hasLabel = true
						break
					}
				}
				if !hasLabel {
					continue
				}
				repo := fullRepoName(pr.Repo, org)
				rec, ok := store.Recorded(repo, pr.Number)
				if !ok || !rec.ApprovalReleasable() {
					continue
				}
				if d := ghClient.WritebackAllowed(repo, ghClient.WritebackItemForPR(pr), writeback.KindHoldGateNotice, ""); !d.Allowed {
					continue
				}
				approved, err := ghClient.HoldGuardApproved(ctx, pr.Repo, pr.Number, pr.HeadSHA, rec.ReHoldEventID, trustedMergerFunc(cfg))
				if err != nil {
					logger.Warn("hold guard: approval provenance unavailable", "repo", repo, "pr", pr.Number, "error", err)
					continue
				}
				if !approved {
					continue
				}
				current, err := ghClient.HoldGuardHeadStillHeld(ctx, pr.Repo, pr.Number, pr.HeadSHA)
				if err != nil || !current {
					if err != nil {
						logger.Warn("hold guard: could not verify current head", "repo", repo, "pr", pr.Number, "error", err)
					}
					continue
				}
				if rec.ReHoldEventID > 0 {
					eventID, labeled, own, err := ghClient.HoldGuardLabelEvent(ctx, pr.Repo, pr.Number)
					if err != nil || !labeled || !own || eventID != rec.ReHoldEventID {
						continue
					}
				}
				if err := remover.RemoveLabel(ctx, pr.Repo, pr.Number, github.DecisionNeededLabelName()); err != nil { // writeback:gated
					logger.Warn("hold guard: approved re-hold release failed", "repo", repo, "pr", pr.Number, "error", err)
					continue
				}
				store.ReArm(repo, pr.Number, pr.HeadSHA, fetchCommits(pr.Repo, pr.Number))
				logger.Info("hold guard: trusted approval released re-hold", "repo", repo, "pr", pr.Number, "head_sha", pr.HeadSHA)
			}
		}
	}

	// (1.5) Keep already-tracked held PRs mergeable (#10437): "held" must gate
	// the MERGE, not the branch. Runs after the snapshot step above so a PR
	// held for the first time this tick is pinned before this ever touches
	// its branch.
	// A promotion branch is never updated (promotionBranchPR). Its branch
	// updates are GitHub writes: only the GitHub share of the held list
	// reaches it.
	// CI pressure (#22650): enforce parks the refresh for the cycle on each
	// repo whose queue is busy or worse: every update-branch is a new head
	// and a full CI run. The snapshots and lift checks around it are
	// unaffected; a parked repo's refresh resumes when its level drops.
	maintainHeldPRMergeability(ctx, ghClient, writer, store, org, heldOutsideCIPressure(cfg, withoutPromotionBranches(cfg, githubPRView(cfg, actionable).PRs.Held), logger), fetchCommits, heldPRConflictReturnsToAuthor(cfg), logger)

	// (2) Check every open PR that WAS hold-gated (has a snapshot) and no
	// longer is (it enumerated as actionable): the hold lifted this window.
	for _, pr := range actionable.PRs.Items {
		repo := fullRepoName(pr.Repo, org)
		rec, ok := store.Recorded(repo, pr.Number)
		if !ok {
			continue
		}
		if pr.HeadSHA != "" && pr.HeadSHA == rec.HeadSHA {
			// Head unchanged ⇒ identical history ⇒ the tree the human
			// approved under the hold is the tree that merges. Clear and go.
			store.Clear(repo, pr.Number)
			logger.Info("hold guard: hold lifted with head unchanged; merge lanes reopened",
				"repo", repo, "pr", pr.Number, "head_sha", pr.HeadSHA)
			continue
		}
		prReads := ghReads(pr.Repo)
		if !selfAuthHoldEnabledForRepo(pr.Repo) && prReads != nil {
			selfAuthHold, err := prReads.LiftedHoldWasSelfAuthorization(ctx, pr.Repo, pr.Number)
			if err != nil {
				logger.Warn("hold guard: could not check #5117 self-authorization hold provenance before config-disabled skip",
					"repo", repo, "pr", pr.Number, "error", err)
			} else if selfAuthHold {
				store.Clear(repo, pr.Number)
				logger.Info("self-authorization hold disabled by config",
					"repo", repo, "pr", pr.Number)
				continue
			}
		}
		// A dashboard release is not a general approval: it only resolves
		// this hold episode, and only for the head the operator selected.
		if cfg != nil && pr.HeadSHA != "" && strings.EqualFold(rec.ReleasedHead, pr.HeadSHA) &&
			trustedMergerFunc(cfg)(rec.ReleasedBy) {
			store.Clear(repo, pr.Number)
			logger.Info("hold guard: current head released by a trusted merger",
				"repo", repo, "pr", pr.Number, "head_sha", pr.HeadSHA, "actor", rec.ReleasedBy)
			continue
		}
		// A dashboard Approve (or `/hive decision approve`) is recorded
		// against the exact head the person saw; the hive then removes the
		// gate label on their behalf, so the timeline below shows a hive
		// lift that can never cover the head. The head-keyed approval by a
		// trusted merger is the review the guard asks for: accept it.
		if login, ok := holdGuardOperatorApproval(ctx, cfg, prReads, repo, pr.Number, pr.HeadSHA); ok {
			store.Clear(repo, pr.Number)
			logger.Info("hold guard: current head approved by a trusted merger through the hive's decision record; head accepted",
				"repo", repo, "pr", pr.Number,
				"recorded_head", rec.HeadSHA, "current_head", pr.HeadSHA, "approver", login)
			continue
		}
		// A trusted merger's standing GitHub Approve of the exact current
		// head is the review the guard asks for (#25725). It is read straight
		// from the PR's reviews, so it needs no guard notice or gate-lift
		// provenance: a moved head they approved is not drift. Bot, hive and
		// untrusted approvals, other heads and unreadable reviews never
		// count and fall through to the lift-provenance check below.
		if prReads != nil && cfg != nil && pr.HeadSHA != "" {
			login, ok, err := prReads.HoldGuardHeadApproval(ctx, pr.Repo, pr.Number, pr.HeadSHA, trustedMergerFunc(cfg))
			if err != nil {
				logger.Warn("hold guard: could not read approvals; treating moved head as drift",
					"repo", repo, "pr", pr.Number, "error", err)
			} else if ok {
				store.Clear(repo, pr.Number)
				logger.Info("hold guard: current head approved on GitHub by a trusted merger; head accepted",
					"repo", repo, "pr", pr.Number,
					"recorded_head", rec.HeadSHA, "current_head", pr.HeadSHA, "approver", login)
				continue
			}
		}
		if prReads != nil {
			// A trusted human who removed the gate label AFTER the current
			// head arrived reviewed the head that is on the branch now; an
			// earlier rebase during the hold is not drift to them (#13603).
			// The head predates the lift only by unforgeable evidence: the
			// server-stamped force-push event that produced it, or the hive
			// having seen this exact head while the gate was still on —
			// never commit dates or SHA-keyed check suites / statuses.
			// Lookup failures and missing evidence fail closed into the
			// drift path below.
			lift, found, err := prReads.LatestHoldGateLift(ctx, pr.Repo, pr.Number, pr.HeadSHA)
			if err == nil && found {
				// A dashboard release is written by the App; the note it
				// leaves names the person, who counts only while a trusted
				// merger (#20450).
				lift = lift.WithTrustedDashboardActor(trustedMergerFunc(cfg))
			}
			if err != nil {
				logger.Warn("hold guard: could not read gate-lift provenance; treating moved head as drift",
					"repo", repo, "pr", pr.Number, "error", err)
			} else if found && holdguard.LiftCoversCurrentHead(lift) {
				store.Clear(repo, pr.Number)
				logger.Info("hold guard: gate lifted by a human after the current head arrived; head accepted",
					"repo", repo, "pr", pr.Number,
					"recorded_head", rec.HeadSHA, "current_head", pr.HeadSHA,
					"lifted_at", lift.LiftedAt, "head_arrived_at", lift.LatestPushAt, "push_evidence", lift.PushEvidence)
				continue
			} else if found && holdguard.LiftCoversObservedHead(lift, rec, pr.HeadSHA) {
				store.Clear(repo, pr.Number)
				logger.Info("hold guard: gate lifted by a human on the head the hive observed while held; head accepted",
					"repo", repo, "pr", pr.Number,
					"recorded_head", rec.HeadSHA, "current_head", pr.HeadSHA,
					"lifted_at", lift.LiftedAt)
				continue
			}
		}

		// Drift: keep it out of this tick's merge-eligible artifact
		// unconditionally, keyed the way writeMergeEligible keys its hold set.
		key := fmt.Sprintf("%s/%d", pr.Repo, pr.Number)
		reReview[key] = true

		current := fetchCommits(pr.Repo, pr.Number)
		drift := holdguard.Diff(rec, pr.HeadSHA, current)
		logger.Warn("hold guard: branch moved while hold-gated — blocking auto-merge, requiring fresh review",
			"repo", repo, "pr", pr.Number,
			"recorded_head", rec.HeadSHA, "current_head", pr.HeadSHA,
			"new_commits", len(drift.NewCommits), "new_authors", strings.Join(drift.NewAuthors, ","))

		if writer == nil {
			// No forge writer (booted without credentials): the reReview
			// exclusion above still holds every tick; side effects wait.
			continue
		}
		// Hold-gate upkeep is own-only (writeback.KindHoldGateNotice): the
		// reReview exclusion above already blocks the merge internally; a
		// drift comment and re-hold label on a human's PR the hive never
		// opened is the torch-spyre spam. The gate records the suppression
		// for the dashboard.
		if d := ghClient.WritebackAllowed(repo, ghClient.WritebackItemForPR(pr), writeback.KindHoldGateNotice, holdguard.CommentBody(drift)); !d.Allowed {
			logger.Info("hold guard: drift notice kept off GitHub by write-back gate", "repo", repo, "pr", pr.Number, "reason", d.Reason)
			continue
		}
		if !rec.Commented {
			if err := writer.CreateIssueComment(ctx, pr.Repo, pr.Number, holdguard.CommentBody(drift)); err != nil { // writeback:gated
				// Retry the whole episode next tick rather than re-holding
				// with no explanation — the evidence reaching a human is the
				// point, and the exclusion above already blocks the merge.
				logger.Warn("hold guard: drift comment failed; will retry next pass",
					"repo", repo, "pr", pr.Number, "error", err)
				continue
			}
			store.MarkCommented(repo, pr.Number)
		}
		// Capture the transition surrounding our write. If the label was
		// already present, or either history read fails, its ownership is
		// ambiguous and no release provenance is recorded.
		beforeEvent, alreadyLabeled, _, beforeErr := ghClient.HoldGuardLabelEvent(ctx, pr.Repo, pr.Number)
		if err := writer.AddLabels(ctx, pr.Repo, pr.Number, []string{github.DecisionNeededLabelName()}); err != nil { // writeback:gated
			// Commented but not re-held: the snapshot stays on the OLD head,
			// so next tick re-detects the drift (comment deduped) and retries
			// the label. Never re-arm before the label sticks.
			logger.Warn("hold guard: re-applying hold label failed; will retry next pass",
				"repo", repo, "pr", pr.Number, "error", err)
			continue
		}
		// Hive's local record of hold sources (#11564): the re-hold leaves no
		// marker on GitHub, so the status snapshot learns its source here.
		if err := github.RecordHoldSource(github.HoldKindPR, repo, pr.Number, github.HoldSourceHoldguard); err != nil {
			logger.Debug("hold guard: hold source not recorded", "repo", repo, "pr", pr.Number, "error", err)
		}
		var eventID int64
		if beforeErr == nil && !alreadyLabeled {
			afterEvent, labeled, own, err := ghClient.HoldGuardLabelEvent(ctx, pr.Repo, pr.Number)
			if err == nil && labeled && own && afterEvent > beforeEvent {
				eventID = afterEvent
			}
		}
		store.ReArm(repo, pr.Number, pr.HeadSHA, current)
		store.RecordReHoldEvent(repo, pr.Number, pr.HeadSHA, eventID)
	}

	// (3) Age out entries with no clearing event (PR merged or closed while
	// held). See holdguard.Retention for why absence-pruning would be unsafe.
	store.Prune(holdguard.Retention)
	return reReview
}

// heldOutsideCIPressure is held without the PRs on repos where CI pressure
// (#22650) parks the held-PR mergeability refresh this cycle.
func heldOutsideCIPressure(cfg *config.Config, held []github.PullRequest, logger *slog.Logger) []github.PullRequest {
	gate := newCIPressureGate(cfg, "held_pr_mergeability_refresh", logger)
	org := ""
	if cfg != nil {
		org = cfg.Project.Org
	}
	var out []github.PullRequest
	for _, pr := range held {
		// A held duplicate is not kept up to date: every update is a CI run
		// for a PR that yields to another one (hivecommons/hive#26367).
		if github.HasDuplicatePRLabel(pr.Labels) {
			continue
		}
		if !gate.parked(fullRepoName(pr.Repo, org)) {
			out = append(out, pr)
		}
	}
	return out
}

// maintainHeldPRMergeability closes the second half of #10437: a hold-gated
// PR must stay mergeable while it waits on a human, not merely frozen. GitHub
// still computes mergeable_state for a held PR, so a held PR can silently go
// "behind" (a sibling PR merged first) or "dirty" (that sibling's merge now
// conflicts) and sit that way for the entire review wait.
//
// For each PR the guard is already tracking, a "behind" or "dirty" state gets
// one merge-from-base attempt per (head, base) via UpdateBranchExpectedHead,
// using the hive's own identity. The head and base are the attempt's
// identity in the mutation journal: an identity of the PR alone made the
// first successful update replay as "already applied" for every later one,
// so the guard never asked GitHub again and logged an unconfirmed head every
// pass (projectbluefin/fsdk-containers#474).
//
// On success the result is hygiene, not reviewable content, so the guard's
// baseline is advanced to the new head (holdguard.AdvanceHygiene) — this is
// what keeps the next lift check from reading the hive's own upkeep push as
// drift. The advance requires proof that the new head IS that merge
// (holdguard.IsHygieneMerge: first parent is the requested head, second is a
// commit on the base branch — the enumerated BaseSHA, or one the live base
// contains when the base moved before the update ran); a head that moved any
// other way stays unadopted and reads as drift. GitHub answers 202 and merges
// later, so a head not visible yet is
// recorded as requested and waited on, not re-sent; when the head later
// moves the request settles without advancing the baseline (between ticks
// it is not provably the hive's merge, and the head was observed while held
// for the lift check). A request still unmoved after
// holdguard.UpdateConfirmWindow stops.
//
// A refusal the same token would get again stops attempts for that head and
// base until either moves, recorded with its reason: the base changed
// .github/workflows/ and the App lacks the workflows permission, a fork the
// App cannot write to (also known up front when "allow edits by maintainers"
// is off), a real conflict, or GitHub calling the branch current. A person
// gets one note naming the reason, so a maintainer knows to update the
// branch; a conflict keeps its own notice (ConflictNoted) and a stale
// "behind" no note at all.
//
// A PR returned to its contributor (stage 072) is left alone: its author's
// hive is expected to push to that branch, and a merge from base underneath
// it only makes that push fail until they pull.
//
// So is a contributor's held PR that GitHub reports "dirty"
// (conflictToAuthor, heldPRConflictReturnsToAuthor): a sentinel alert or a
// hold label is a gate on the PR's real stage, and the stage route sends a
// gated conflicting head back to its contributor (072, the nudge and the
// fix queue) like any other conflict. The guard runs in the eval cycle,
// before the sweep's stage pass writes 072 for a newly dirty head, so it
// decides from the author kind the stage engine already stamped instead of
// waiting for the 072 label, and posts no second "rebase it by hand" note.
// The conflict notice stays for the hive's own held PRs, a person's own PR,
// and a PR parked with needs-human or do-not-merge; the fork and
// workflow-permission notes are unchanged.
//
// PRs the guard has not snapshotted yet are skipped — the snapshot step (1)
// runs first every tick, so this only ever sees a PR after its baseline is
// pinned, and advancing a baseline that was never pinned would plant a wrong
// one.
//
// Branches a dependency bot owns (github.DependencyBotBranch) are skipped too: the
// bot rebases them itself, and a hive commit on the branch makes Renovate stop
// rebasing it for good.
func maintainHeldPRMergeability(
	ctx context.Context,
	ghClient *github.Client,
	writer forge.IssueWriter,
	store *holdguard.Store,
	org string,
	held []github.PullRequest,
	fetchCommits func(repo string, number int) []holdguard.Commit,
	conflictToAuthor func(github.PullRequest) bool,
	logger *slog.Logger,
) {
	if ghClient == nil || store == nil {
		return
	}
	returned := stagelabels.ReturnedToContributor.Label()
	for _, pr := range held {
		repo := fullRepoName(pr.Repo, org)
		if _, ok := store.Recorded(repo, pr.Number); !ok {
			continue
		}
		head, base := pr.HeadSHA, pr.BaseSHA
		if store.SettleUpdateRequest(repo, pr.Number, head) {
			logger.Info("hold guard: requested branch update settled; the head moved",
				"repo", repo, "pr", pr.Number, "head", head)
		}
		state := strings.ToLower(pr.MergeableState)
		if state != "behind" && state != "dirty" {
			continue
		}
		if github.DependencyBotBranch(pr.HeadRef, pr.Author) {
			logger.Debug("hold guard: held PR branch belongs to a dependency bot; leaving the base sync to the bot",
				"repo", repo, "pr", pr.Number, "head_ref", pr.HeadRef, "author", pr.Author, "mergeable_state", state)
			continue
		}
		// Queue-aware base sync (hivecommons/hive#22646): on a queue-gated
		// base the merge queue re-tests on the current base, so the
		// merge-from-base would only restart the PR's CI; enforce leaves the
		// branch behind. Like the push relay's guard (#22648) the writer
		// consults the verdict only in enforce, the only mode that refuses a
		// base sync. A dirty PR is never skipped (its conflict still needs
		// the notice paths below).
		if ghClient.QueueAwareBaseSyncEnforced() {
			if d := ghClient.ShouldSkipBaseSync(ctx, github.BaseSyncCandidate{
				Repo: repo, Base: pr.BaseRef, Number: pr.Number, MergeState: state,
			}); d.Skip {
				logger.Debug("hold guard: held PR base refresh skipped; "+d.Reason,
					"repo", repo, "pr", pr.Number, "mergeable_state", state)
				continue
			}
		}
		if state == "dirty" && conflictToAuthor != nil && conflictToAuthor(pr) {
			logger.Debug("hold guard: held contributor PR conflicts with its base; the stage route returns it to its author",
				"repo", repo, "pr", pr.Number, "head", head, "author", pr.Author)
			continue
		}
		// Own-only (writeback.KindHoldGateNotice): the merge-from-base push
		// and the conflict notice are upkeep on the hive's OWN held PRs. A
		// human's prow-held PR is not the hive's branch to push to or
		// comment on (torch-spyre, 2026-10-28: 13 "Hold-gate mergeability"
		// comments on maintainers' PRs).
		if d := ghClient.WritebackAllowed(repo, ghClient.WritebackItemForPR(pr), writeback.KindHoldGateNotice, holdguard.ConflictCommentBody()); !d.Allowed {
			logger.Debug("hold guard: held-PR mergeability upkeep kept off GitHub by write-back gate", "repo", repo, "pr", pr.Number, "reason", d.Reason)
			continue
		}
		if hasLabel(pr.Labels, returned) {
			continue
		}
		rec, _ := store.Recorded(repo, pr.Number)
		if reason, stopped := rec.UpdateStoppedFor(head, base); stopped {
			noteHeldPRUpdateStopped(ctx, writer, store, repo, pr, reason, logger)
			continue
		}
		if pending, expired := store.UpdatePending(repo, pr.Number, head, base); pending {
			if expired {
				stopHeldPRUpdate(ctx, writer, store, repo, pr, holdguard.UpdateStopNotLanded, nil, logger)
			}
			continue
		}
		if pr.FromFork && !pr.MaintainerCanModify {
			stopHeldPRUpdate(ctx, writer, store, repo, pr, holdguard.UpdateStopForkNotEditable, nil, logger)
			continue
		}
		// The update is pinned to the enumerated head: GitHub then refuses it
		// if a contributor push landed after enumeration, so the hive never
		// stacks its merge on commits the guard has not evaluated. The
		// post-hoc IsHygieneMerge check below still covers a push landing
		// after the 202 (hivecommons/hive#14537).
		if err := ghClient.UpdateBranchExpectedHead(ctx, pr.Repo, pr.Number, head, base); err != nil { // writeback:gated
			if github.IsUpdateBranchStaleHead(err) {
				// The head moved since enumeration: not a conflict, and not
				// ours to merge onto. The next tick re-reads the head and the
				// lift check sees the move as drift.
				logger.Info("hold guard: held PR head moved since enumeration; skipped keeping it mergeable",
					"repo", repo, "pr", pr.Number, "expected_head", head, "error", err)
				continue
			}
			if github.IsBaseRefreshAwaitingAdmission(err) {
				if state == "dirty" {
					// The preparation front does not tell the human about
					// held PRs; a dirty held PR is a real conflict and still
					// gets its notice.
					stopHeldPRUpdate(ctx, writer, store, repo, pr, holdguard.UpdateStopConflict, err, logger)
					continue
				}
				// Policy deferral, not a failure: it recurs every tick by design.
				logger.Debug("hold guard: held PR base refresh deferred to the automerge preparation front",
					"repo", repo, "pr", pr.Number, "mergeable_state", state)
				continue
			}
			switch github.ClassifyBranchUpdateError(err, pr.FromFork) {
			case github.BranchUpdateWorkflowPermission:
				stopHeldPRUpdate(ctx, writer, store, repo, pr, holdguard.UpdateStopWorkflowPermission, err, logger)
			case github.BranchUpdateForkWorkflowUpdate:
				stopHeldPRUpdate(ctx, writer, store, repo, pr, holdguard.UpdateStopForkWorkflowUpdate, err, logger)
			case github.BranchUpdateForkNotEditable:
				stopHeldPRUpdate(ctx, writer, store, repo, pr, holdguard.UpdateStopForkNotEditable, err, logger)
			case github.BranchUpdateUpToDate:
				stopHeldPRUpdate(ctx, writer, store, repo, pr, holdguard.UpdateStopUpToDate, err, logger)
			case github.BranchUpdateConflict:
				stopHeldPRUpdate(ctx, writer, store, repo, pr, holdguard.UpdateStopConflict, err, logger)
			default:
				// A transient failure (rate limit, 5xx, a fenced or
				// unreconciled journal entry) says nothing about the next
				// attempt; try again next pass.
				logger.Warn("hold guard: keeping held PR mergeable failed",
					"repo", repo, "pr", pr.Number, "mergeable_state", state, "error", err)
			}
			continue
		}
		commits := fetchCommits(pr.Repo, pr.Number)
		newHead := ""
		if len(commits) > 0 {
			newHead = commits[len(commits)-1].SHA
		}
		if newHead == "" || newHead == head {
			// Accepted, but GitHub merges after answering 202 (or the
			// commit list refresh failed): wait for the head to move
			// rather than ask again on the next pass.
			store.MarkUpdateRequested(repo, pr.Number, head, base)
			logger.Info("hold guard: GitHub accepted the branch update for held PR; waiting for the head to move",
				"repo", repo, "pr", pr.Number, "head", head, "base", base, "mergeable_state", state)
			continue
		}
		onBase := func(sha string) bool {
			if sha == base {
				return true
			}
			// update-branch merges the base tip at call time, which may be
			// newer than the enumerated BaseSHA (or BaseSHA may be unknown):
			// ask GitHub whether the base branch contains the merged parent.
			if pr.BaseRef == "" {
				return false
			}
			on, err := ghClient.CommitOnBranch(ctx, pr.Repo, pr.BaseRef, sha)
			if err != nil {
				logger.Warn("hold guard: could not confirm merged parent is on the base branch",
					"repo", repo, "pr", pr.Number, "base_ref", pr.BaseRef, "parent", sha, "error", err)
				return false
			}
			return on
		}
		if !holdguard.IsHygieneMerge(commits[len(commits)-1], head, onBase) {
			// The head moved, but not provably to the hive's own merge of the
			// base into the head it asked to update: a contributor push may
			// have landed between the 202 and the refetch. Advancing would
			// adopt unreviewed commits as the baseline, so leave it pinned and
			// let the lift check read the move as drift (hivecommons/hive#14534).
			logger.Warn("hold guard: new head after keeping held PR mergeable is not a merge of the base into the held head; baseline left pinned",
				"repo", repo, "pr", pr.Number, "requested_head", head, "base_ref", pr.BaseRef, "base", base, "new_head", newHead)
			continue
		}
		store.AdvanceHygiene(repo, pr.Number, newHead, commits)
		logger.Info("hold guard: merged base into held PR to keep it mergeable",
			"repo", repo, "pr", pr.Number, "mergeable_state", state, "new_head", newHead)
	}
}

// heldPRUpdateStopAnnounced remembers, for the life of the process, the
// held-PR update stop the guard last announced and the person-facing note
// it last posted, per PR. The ledger carries both across restarts, but its
// entry can be dropped and re-snapshotted between passes (a hold that lifts
// and returns), losing the stop and the note together — without this the
// guard re-announced, and could re-post the note, every pass
// (hivecommons/hive#16103). Keyed on repo#pr with the last announced tuple as
// the value, so each held PR holds exactly one entry however often its head or
// base moves (hivecommons/hive#16106).
var heldPRUpdateStopAnnounced sync.Map

type heldPRUpdateStopState struct {
	warnHead, warnBase, warnReason string
	noteHead, noteReason           string
}

func heldPRUpdateStopKey(repo string, pr github.PullRequest) string {
	return fmt.Sprintf("%s#%d", repo, pr.Number)
}

func loadHeldPRUpdateStopState(key string) heldPRUpdateStopState {
	v, _ := heldPRUpdateStopAnnounced.Load(key)
	st, _ := v.(heldPRUpdateStopState)
	return st
}

// stopHeldPRUpdate records that the guard stops updating pr's head on its
// base for reason and tells a person once. err is GitHub's refusal, nil when
// the guard stopped without asking.
func stopHeldPRUpdate(ctx context.Context, writer forge.IssueWriter, store *holdguard.Store, repo string, pr github.PullRequest, reason string, err error, logger *slog.Logger) {
	store.MarkUpdateStopped(repo, pr.Number, pr.HeadSHA, pr.BaseSHA, reason)
	args := []any{"repo", repo, "pr", pr.Number, "head", pr.HeadSHA, "base", pr.BaseSHA,
		"mergeable_state", strings.ToLower(pr.MergeableState), "reason", reason}
	if err != nil {
		args = append(args, "error", err)
	}
	// The ledger entry can be dropped and re-snapshotted between passes (a
	// hold that lifts and returns), losing the stop; the process remembers
	// each (PR, head, base, reason) it already announced.
	stopKey := heldPRUpdateStopKey(repo, pr)
	st := loadHeldPRUpdateStopState(stopKey)
	if st.warnHead == pr.HeadSHA && st.warnBase == pr.BaseSHA && st.warnReason == reason {
		logger.Debug("hold guard: held PR update still stopped until its head or base moves", args...)
	} else {
		st.warnHead, st.warnBase, st.warnReason = pr.HeadSHA, pr.BaseSHA, reason
		heldPRUpdateStopAnnounced.Store(stopKey, st)
		logger.Info("hold guard: stopped keeping held PR mergeable until its head or base moves", args...)
	}
	noteHeldPRUpdateStopped(ctx, writer, store, repo, pr, reason, logger)
}

// noteHeldPRUpdateStopped posts the person-facing note for a stopped update
// once per head and reason (ledger and process memory), retrying a failed
// post on later passes. A
// conflict keeps the conflict notice (dirty only, as before); GitHub calling
// a "behind" branch current is a stale state, not something to act on.
// maintainHeldPRMergeability checks KindHoldGateNotice before reaching here.
func noteHeldPRUpdateStopped(ctx context.Context, writer forge.IssueWriter, store *holdguard.Store, repo string, pr github.PullRequest, reason string, logger *slog.Logger) {
	if writer == nil {
		return
	}
	rec, ok := store.Recorded(repo, pr.Number)
	if !ok {
		return
	}
	switch reason {
	case holdguard.UpdateStopUpToDate:
		return
	case holdguard.UpdateStopConflict:
		if rec.ConflictNoted || strings.ToLower(pr.MergeableState) != "dirty" {
			return
		}
		if err := writer.CreateIssueComment(ctx, pr.Repo, pr.Number, holdguard.ConflictCommentBody()); err != nil { // writeback:gated
			logger.Warn("hold guard: posting held-PR conflict notice failed; will retry next pass",
				"repo", repo, "pr", pr.Number, "error", err)
			return
		}
		store.MarkConflictNoted(repo, pr.Number)
		return
	}
	// Dedupe on the ledger first, then on process memory: the same ledger
	// loss that repeats the WARN above would otherwise repeat this note.
	stopKey := heldPRUpdateStopKey(repo, pr)
	recordNoted := func() {
		st := loadHeldPRUpdateStopState(stopKey)
		st.noteHead, st.noteReason = pr.HeadSHA, reason
		heldPRUpdateStopAnnounced.Store(stopKey, st)
	}
	if rec.UpdateStopNoted(pr.HeadSHA, reason) {
		recordNoted()
		return
	}
	if st := loadHeldPRUpdateStopState(stopKey); st.noteHead == pr.HeadSHA && st.noteReason == reason {
		return
	}
	if err := writer.CreateIssueComment(ctx, pr.Repo, pr.Number, holdguard.UpdateStoppedCommentBody(reason)); err != nil { // writeback:gated
		logger.Warn("hold guard: posting held-PR update notice failed; will retry next pass",
			"repo", repo, "pr", pr.Number, "reason", reason, "error", err)
		return
	}
	store.MarkUpdateStopNoted(repo, pr.Number, pr.HeadSHA, reason)
	recordNoted()
}

// intentConfigFromCfg maps config.IntentConfig onto the intent package's
// classification config. Shared by writeIntentVerdicts (human merge lane) and
// the App self-merge sweep's IntentGate (#6258) so both lanes classify with
// identical patterns.
func intentConfigFromCfg(cfg *config.Config) intent.Config {
	if cfg == nil {
		return intent.Config{}
	}
	return intent.Config{
		TestPathPatterns:      cfg.Intent.TestPathPatterns,
		DocsPathPatterns:      cfg.Intent.DocsPathPatterns,
		GuardrailPathPatterns: cfg.Intent.GuardrailPathPatterns,
		FeatureSignals:        cfg.Intent.FeatureSignals,
	}
}

// humanMergePathsFor returns auto_merge.human_merge_paths for repo
// (owner/repo). Every automerge sweep lane consults it on each evaluation
// (#11038); nil cfg means no paths.
func humanMergePathsFor(cfg *config.Config, repo string) []string {
	if cfg == nil {
		return nil
	}
	return cfg.AutoMerge.HumanMergePathsFor(repo)
}

// humanMergePinOnlyFor returns the enabled auto_merge.human_merge_pin_only
// exception for repo (owner/repo), read through cfg on every evaluation so a
// reload applies without a restart (#16266). nil cfg means no exception.
func humanMergePinOnlyFor(cfg *config.Config, repo string) (config.PinOnlyException, bool) {
	if cfg == nil {
		return config.PinOnlyException{}, false
	}
	return cfg.AutoMerge.HumanMergePinOnlyFor(repo)
}

// decisionGateFor returns auto_merge.decision_gate as the automerge engine's
// policy, read through cfg on every evaluation so a reload applies without a
// restart. A nil cfg gets the safe default (on, the default paths, sentinel
// on), never an open gate. repo is the owner/repo being evaluated; the policy
// is hive-wide today.
func decisionGateFor(cfg *config.Config, _ string) automerge.DecisionGatePolicy {
	var gate config.DecisionGateConfig
	if cfg != nil {
		gate = cfg.AutoMerge.DecisionGate
	}
	return automerge.DecisionGatePolicy{
		Enabled:  gate.IsEnabled(),
		Paths:    gate.EffectivePaths(),
		Sentinel: gate.SentinelNeedsDecision(),
	}
}

// humanMergeRuleFor reads auto_merge.human_merge_title_prefixes /
// human_merge_labels through cfg on every call so a reload applies
// (hivecommons/hive#15442). A nil config means the defaults.
func humanMergeRuleFor(cfg *config.Config) prstage.HumanMergeRule {
	if cfg == nil {
		return prstage.HumanMergeRule{}
	}
	return cfg.AutoMerge.HumanMergeRule()
}

// selfMergeIntentGate builds the intent-tier gate the App self-merge sweep
// enforces (#6258) from the same config and bead evidence the human merge
// lane uses. Enforce is read through cfg on every call so a reload applies.
func selfMergeIntentGate(cfg *config.Config, beadStores map[string]*beads.Store) *automerge.IntentGate {
	return &automerge.IntentGate{
		Config:     intentConfigFromCfg(cfg),
		Enforce:    func() bool { return cfg != nil && cfg.Intent.Enforce },
		BeadStores: beadStores,
		Shadow:     func() bool { return intentShadowEnabled(cfg) },
		RecordShadow: func(fullRepo string, number int, head string, gate evidence.ShadowGate) {
			writeIntentShadow(cfg, slog.Default(), "self-merge", fullRepo, number, head, &gate)
		},
	}
}
