package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/webstatic"
	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/stallfallback"
)

// buildStageTracker assembles the response from status and store at now.
func (s *Server) buildStageTracker(status *StatusPayload, store *stagelabels.Store, now time.Time) StageTrackerResponse {
	overrides := s.stageDwellOverrides()
	resp := StageTrackerResponse{GeneratedAt: now, Stages: stageTrackerStages(overrides), Items: []StageTrackerItem{}}
	// When each fact was observed, and how old each kind may be
	// (stage_tracker_freshness.go): the rows are marked from it once
	// resolved.
	resp.freshness = s.stageTrackerFreshnessOf(status, now)
	qualify := stageTrackerRepoQualifier(status)
	resp.RecentlyMerged = s.stageTrackerRecentlyMerged(now, qualify)
	resp.RecentlyClosed = s.stageTrackerRecentlyClosed(now)
	resp.MergedHoldMS = int(s.stageTrackerMergedHold() / time.Millisecond)
	resp.Merged24h = s.stageTrackerMergedSince(now, stageTrackerMergedDayWindow, qualify)
	resp.Merged = s.mergedSummaryNow(now)
	if status == nil {
		return resp
	}
	if !overviewKPISnapshotComplete(status) {
		resp.OpenCountsStaleReason = "The repository scan has not returned a complete, current list."
	}
	resp.HiveID = status.HiveID
	qualifyRepo := stageTrackerRepoQualifier(status)
	superseded := map[string]github.ReviewQueueSuperseded{}
	entries := append([]AuditEntry(nil), s.supersessionAuditEntries(now)...)
	for i := range entries {
		entries[i].Repo = qualifyRepo(entries[i].Repo)
	}
	for key, info := range supersededGraceStates(entries, "", s.supersessionGracePeriod()) {
		superseded[key] = info
	}
	deferrals := stageTrackerDeferrals(s.prDeferralAuditEntries(now), qualifyRepo)
	var cfg *config.Config
	if s.deps != nil {
		cfg = s.deps.Config
	}
	resp.NeedsHumanLabels = needsHumanPresetLabels(cfg, status.HiveID)
	resp.Workflows = stageTrackerWorkflows(cfg, s.workflowProfileLookup(), qualifyRepo)
	attachWorkflowHandoffsToTracker(resp.Workflows, s.workflowDispatchHandoffs())
	expectedPerspectives := stageTrackerExpectedPerspectives(cfg)
	// A Review track only waits on "the hive reviewer" when this hive's
	// planner dispatches one; with the swarm off it says a person reviews.
	reviewerLane := len(expectedPerspectives) > 0 && stageTrackerReviewDispatched(cfg)
	verifier, verifierErr := s.reviewEvidenceVerifier()
	var evidenceVerifier *github.ReviewEvidenceVerifier
	if verifierErr == nil {
		evidenceVerifier = &verifier
	}
	// The reviewer's decision question for a parked PR comes from the
	// local verdict artifact; a missing or unreadable artifact just means
	// the popover falls back to the reason-derived question.
	var verdictArtifact *review.Artifact
	if art, err := review.LoadArtifact(""); err == nil {
		verdictArtifact = &art
	}
	verdictFor := stageTrackerDecisionVerdictLookup(verdictArtifact)
	// The planner's wait records (review.DispatchState.Waits): a review-
	// pending head the swarm keeps passing over for lack of a reviewer
	// says so in its caption instead of a bare "stalled" pill
	// (hivecommons/hive#15229). Unreadable state just leaves the caption
	// as it was.
	var dispatchState review.DispatchState
	if st, err := review.LoadDispatchState(""); err == nil {
		dispatchState = st
	}
	// The reroute policy's read side, resolved per snapshot so a config
	// reload applies: while it can offer a head an untried fixer agent,
	// the fixer status below reads fixable instead of exhausted.
	reroute := review.RerouteViewFromConfig(cfg)
	sentinelLabel := s.sentinelLabel()
	bctx := s.blockerOptionsContext()
	// Resolve the installation once per snapshot, and only when a workflow
	// blocker is actually visible.
	workflowPermissionChecked, workflowPermissionGranted := false, false
	lookup := func(repo string, number int) (stagelabels.Record, bool) {
		if store == nil {
			return stagelabels.Record{}, false
		}
		rec, ok := store.Get(stagelabels.Key(repo, number))
		if ok && rec.Stage == stagelabels.None {
			// A stage-less record only remembers the blocked sweep's lift
			// (hivecommons/hive#15779): the row is still unstaged, but its
			// since-time starts at the lift rather than at creation.
			return stagelabels.Record{UnblockedAt: rec.UnblockedAt}, false
		}
		return rec, ok
	}
	presence, maintainerPolicy := s.stageTrackerPresence(), s.stageTrackerMaintainerPolicy()
	fixWork := s.stageTrackerFixWorkLookup()
	sweep := s.stageTrackerSweepState()
	soakWindow := s.stageTrackerSoakWindow()
	attempts := s.stageTrackerMergeAttempts()
	workers := stageTrackerWorkersFromStatus(status)
	isClankerOwner := stageTrackerIsClankerOwner()
	churnStash := s.cardStashSnapshot()
	adoptionClock := s.stageTrackerAdoptionClock()
	rerouteCandidates := s.stageTrackerRerouteCandidates()
	pushStaleAfter := s.stageTrackerWaitingPushStale()
	finish := func(it *StageTrackerItem, labels []string, stage stagelabels.Stage, rec stagelabels.Record, hasRec bool, draft bool) {
		// "Needs human decision" is read from the item's current labels, not
		// a store record that outlived them: once the park label is gone
		// (a `/hive decision` the engine has not re-derived yet) the row
		// must stop asking (hivecommons/docs#419).
		if hasRec && stageTrackerStaleDecisionRecord(rec, labels) {
			rec, hasRec = stagelabels.Record{}, false
		}
		// Likewise a 015 record on an issue whose labels already say
		// triage was accepted (the row menu's Accept triage): 010 until the
		// engine re-derives it.
		if hasRec && s.stageTrackerAcceptedTriageRecord(rec, labels) {
			rec, hasRec = stagelabels.Record{}, false
			if stage == stagelabels.None || stage == stagelabels.TriageNeeded {
				stage = stagelabels.Actionable
			}
		}
		if hasRec && rec.Stage != stagelabels.None {
			stage = rec.Stage
			t := rec.StageSinceAt()
			it.StageSince = &t
			it.Reason = rec.Reason
			// The reason describes the head the stage pass last saw
			// (Record.ActivityHead). When the PR has since been pushed, it is
			// about an older commit: the caption may still show it, but the
			// one human-need rule must read it as no reason (human_need.go),
			// as the ownership pass's stageReasonFor already does.
			it.reasonOnOtherHead = stageTrackerReasonOnOtherHead(rec, it.Head)
			it.ReasonHead = strings.TrimSpace(rec.ActivityHead)
			stageTrackerRegression(it, rec)
			it.NudgeCount = rec.NudgeCount
			if !rec.LastNudgeAt.IsZero() {
				t2 := rec.LastNudgeAt
				it.LastNudgeAt = &t2
			}
			it.AdoptedBy = rec.AdoptedBy
			it.AdoptedByState = stageTrackerAdoptedByState(rec)
			it.SupersededBy = stageTrackerSupersededBy(rec)
			it.AdmittedBy = rec.Admission(it.Head)
			if total, unsigned, ok := rec.DCOFor(it.Head); ok {
				it.DCOTotal, it.DCOUnsigned = total, unsigned
			}
			it.hiveSignedCommits, _, _ = rec.DCOHiveCommitsFor(it.Head)
			it.FirstCommitAt = timePtr(rec.FirstCommitAt)
			it.lastPushAt, it.lastProgressAt = rec.LastHeadChange(), rec.LastActivityAt
		}
		if hasRec && rec.LabelsSuppressed && rec.Stage != stagelabels.None {
			it.LabelsSuppressed = nonEmpty(rec.LabelsSuppressedReason, "write-back gate")
		}
		it.Hold = stageTrackerHoldFrom(rec, hasRec, labels)
		var attempt github.MergeAttempt
		var hasAttempt bool
		if it.Kind == "pr" {
			// A merge call in flight (or just back, merged) lights 100
			// "Merging" whatever the record says (hivecommons/hive#15245).
			attempt, hasAttempt = attempts[stageTrackerMergeAttemptKey(it.Repo, it.Number)]
			stage = stageTrackerMergeAttemptStage(stage, attempt, hasAttempt)
			// Defense in depth: whatever the record, label or attempt path
			// produced, a PR only ever reads a PR stage (stagelabels.Stage.For).
			stage = stageTrackerPRStage(stage)
		}
		it.Stage = stage.Number()
		it.StageSlug = stage.Slug()
		it.StageLabel = stage.Label()
		if it.Kind == "pr" {
			it.MergeGate = stageTrackerMergeGateAttempt(stageTrackerMergeGate(it.Repo, it.Number, stage, rec, hasRec, sweep, now), attempt, hasAttempt, it.Head, stage, rec, hasRec)
			it.Soak = stageTrackerSoakFrom(rec, hasRec, it.Head, soakWindow, now)
		}
		if m := trackerPRNumberRE.FindStringSubmatch(it.Reason); m != nil && it.Kind == "issue" {
			it.LinkedPR, _ = strconv.Atoi(m[1])
		}
		// An issue wearing a PR stage (050+) is riding its covering PR; its
		// own parking bay 045 is not a mirror.
		it.Mirrored = it.Kind == "issue" && stage != stagelabels.None && !stage.Applies(stagelabels.IssueItem)
		it.Modifiers, it.DeferredModifiers = stageTrackerModifiers(labels, status.HiveID, rec, hasRec, overrides, now, draft, it.Reason, it.Kind, stage, it.Mirrored)
		// 045/085 have their own chevron word ("Needs human decision"); the
		// chip only adds information when needs-decision modifies another
		// stage — or when the 085 row's chevron is its real stage (CI /
		// Review) and the pill is what carries the ask; that case is
		// re-added once the head's tracks are known
		// (stageTrackerApplyPersonActsOnPRPill).
		if stage == stagelabels.NeedsDecision || stage == stagelabels.IssueNeedsDecision {
			it.Modifiers = slices.DeleteFunc(it.Modifiers, func(m string) bool { return m == modNeedsDecision })
		}
		// Likewise 015 says "Triage needed" itself, and a needs-triage left
		// on a claimed / covered issue is stale, not a signal: 015 is not a
		// gate, the stage word is the truth, and the reconciler removes the
		// label on its next pass (hivecommons/hive#14586). The chip stays
		// only before the claim (010 / 017 / 045). The label is not
		// reported stale on an issue the reporter-trust gate still holds
		// (bucket reporter_triage: an open PR covers it, so it is 040, but
		// it still awaits triage; the sweep takes the label off once and
		// then yields it to the triage bot) or once the hive yielded the
		// label to another writer (hivecommons/hive#18387).
		if stage == stagelabels.TriageNeeded || stage.SettlesTriage() {
			triageLabelKept := it.Bucket == stageengineReporterTriageBucket || (hasRec && rec.TriageClearYielded)
			if stage != stagelabels.TriageNeeded && !triageLabelKept && slices.Contains(it.Modifiers, modNeedsTriage) {
				it.StaleLabels = append(it.StaleLabels, modNeedsTriage)
			}
			it.Modifiers = slices.DeleteFunc(it.Modifiers, func(m string) bool { return m == modNeedsTriage })
		}
		// A trusted author's issue (one of the hive's own accounts, or an
		// author the reporter-trust predicate trusts) is not waiting on
		// triage even when a triage bot such as Prow put needs-triage on it
		// (owner decision hivecommons/hive#13298): no chip, so no "triage
		// needed" pill, no needs-attention count and no Accept triage
		// question (stageTrackerDecisionNeededWith).
		if it.Kind == "issue" && it.authorTrusted {
			notTriage := func(m string) bool { return m == modNeedsTriage }
			it.Modifiers = slices.DeleteFunc(it.Modifiers, notTriage)
			it.DeferredModifiers = slices.DeleteFunc(it.DeferredModifiers, notTriage)
		}
		stageTrackerApplyMergeTrain(it)
		stageTrackerApplyRecordedDuplicate(it, rec, hasRec)
		it.Caption, it.Actor = stageTrackerCaption(stage, it.Reason, it.Author, it.Kind, it.Mirrored, rec, hasRec, it.LinkedPR, it.Head)
		if hasRec && it.Kind == "pr" && rec.Abandoned() {
			// The idle clock's flag: same stage, same recorded reason; the
			// row says how long it has been stuck and on what.
			it.Abandoned = abandonedRowReason(rec, now)
			it.Caption = stageTrackerAbandonedCaption(it.Abandoned)
		}
		stageTrackerApplyTracking(it, stage)
		if c := stageTrackerSoakCaption(rec, now); c != "" {
			it.Caption = c
		}
		if c := stageTrackerClaimConflictCaption(it); c != "" {
			it.Caption, it.Actor = c, StageActorHuman
		}
		if hasRec && rec.Stage != stagelabels.None {
			if at := stageTrackerNoteChangedAt(rec, now); !at.IsZero() {
				it.NoteChangedAt = &at
			}
		}
		if hasAttempt && (attempt.InFlight() || attempt.Merged) {
			it.Caption, it.Actor = stageTrackerMergingCaption(attempt), StageActorHive
		}
		// Do not infer a human takeover request from an author wait. A
		// recorded author-person ownership policy gets neutral ownership
		// wording; explicit adoption actions and provenance stay separate.
		personRefused := hasRec && it.Kind == "pr" && stagelabels.AdoptBlockedOwnersPR(rec.AdoptionBlocked(it.Head))
		if personRefused || (stage == stagelabels.ReturnedToContributor && it.Kind == "pr" && it.AuthorKind != authorKindHuman) {
			if it.Adoption = stageTrackerAdoption(*it, rec, hasRec, presence, maintainerPolicy, adoptionClock, now, s.stageTrackerPoolOffered(*it)); it.Adoption != nil {
				s.stageTrackerApplyLaneNoProgress(it)
				it.Caption = stageTrackerAdoptionCaption(it.Caption, it.Adoption)
			}
		}
		if it.Adoption == nil && stage == stagelabels.Fixing {
			s.stageTrackerApplyLaneNoProgress(it)
		}
		it.Push = stageTrackerPushFor(*it, stage, rec, hasRec, pushStaleAfter, now)
		pushed := it.Push != nil && (it.Push.State == pushStatePushed || it.Push.State == pushStateChecking)
		if pushed {
			// The ball is back with the hive: the row says what the push
			// queued, and its note ages from the push (a new hive line).
			it.Caption = stageTrackerPushCaption(it.Push, now)
			if it.Push.Since == nil {
				it.NoteChangedAt = nil
			}
			if it.Push.Since != nil && (it.NoteChangedAt == nil || it.Push.Since.After(*it.NoteChangedAt)) {
				at := *it.Push.Since
				it.NoteChangedAt = &at
			}
		}
		// A pushed row no longer waits on its author: no presence marker,
		// no rework pickup word, no adoption clock — the pill names the
		// push instead.
		if pushed {
			it.Adoption = nil
		}
		stageTrackerApplyTrainEjection(it, rec, hasRec, now)
		if login := stageTrackerWaitingOn(*it, stage); login != "" && !pushed {
			it.Presence = stageTrackerPresenceFor(*it, login, stage, rec, hasRec, presence, adoptionClock, now)
			it.Rework = stageTrackerReworkFor(*it, login, stage, rec, hasRec, fixWork, now)
		}
		if it.Takeover = stageTrackerTakeover(*it, rec, hasRec, presence, rerouteCandidates, adoptionClock, now); it.Takeover != nil {
			s.stageTrackerTakeoverWorkflowFence(it.Takeover, *it, rec, hasRec)
			it.Caption = stageTrackerTakeoverCaption(it.Caption, it.Takeover)
		}
		if hasRec {
			if _, forced := rec.AdoptionForced(); forced {
				it.AdoptionQueued = true
			}
			if rec.AdoptedHead != "" && (it.Head == "" || rec.Adopted(it.Head) || rec.AdoptedInPlace()) {
				it.Adopted = true
			}
		}
		if stageTrackerAdoptParkStage(it.Stage) {
			it.Adoptable = stageTrackerAdoptable(*it, rec, hasRec, adoptionClock, maintainerPolicy)
			// The activity monitor's Adopt reads item.adoption, not
			// item.adoptable: a parked row whose author lane is dead offers
			// the same takeover the decision park does, so a maintainer can
			// take an item the lane can no longer progress
			// (hivecommons/hive#24311).
			// A 085 row carries no adoption field yet, and a 072 row blocked
			// only by a recorded fork-rehome-refused can now be taken over
			// when the fork allows maintainer edits: replace that block with
			// the operator's offer instead of leaving it saying Adopt now
			// cannot take the head over (hivecommons/hive#24311).
			forkBlocked := it.Adoption != nil && it.Adoption.BlockedBy == stagelabels.AdoptBlockedForkRehomeRefused
			if it.Adoptable && !pushed && !it.AdoptionQueued && !it.Adopted && !personRefused && (it.Adoption == nil || forkBlocked) {
				if offer := stageTrackerAdoptRowOffer(*it, rec, hasRec, presence, adoptionClock, maintainerPolicy, now); offer != nil {
					it.Adoption = offer
					it.Caption = stageTrackerAdoptionCaption(it.Caption, it.Adoption)
				}
			}
		}
		it.PersonTakeover = s.stageTrackerPersonTakeover(*it, rec, hasRec, now)
		base, approver := stagelabels.HumanApprovedReason(it.Reason)
		if approver == "" && hasRec && stage == stagelabels.NeedsDecision {
			// At 085 the reason carries no approver: the stage pass
			// records the head's trusted approval on the record instead.
			approver = rec.HeadApprover(it.Head)
		}
		it.HumanApprover = approver
		it.ManualMerge = stageTrackerManualMergeReason(base)
		if hasRec && stage == stagelabels.NeedsDecision {
			it.TrustedAuthorMerges = rec.TrustedAuthorMergesOn(it.Head, now)
		}
		if stage == stagelabels.ReadyForHumanMerge {
			it.HumanMergeReason, _, it.HumanMergeReasonText = stageTrackerHumanMergeReason(it.Reason)
			// An untrusted author gets the specific why-and-how-to-fix
			// instead of the generic trust sentence (hivecommons/hive#15078).
			if it.HumanMergeReason == stageengineprstage.HumanMergeReasonUntrustedAuthor {
				if why := stageTrackerUntrustedAuthorWhy(base, it.Author); why != "" {
					it.HumanMergeReasonText = "Hive won't merge it alone — " + why
				}
			}
			// A person already took the trust call for this head (#15136) —
			// unless the breaking-change rule holds, which no approval
			// releases (hivecommons/hive#15442).
			if login := stagelabels.AdmissionLogin(it.AdmittedBy); login != "" && it.HumanMergeReason != stageengineprstage.HumanMergeReasonBreakingChange {
				it.HumanMergeReasonText = "@" + login + " approved it; hive merges it on its next pass"
			}
		}
		if slices.Contains(it.Modifiers, modUnauthorized) || slices.Contains(it.DeferredModifiers, modUnauthorized) {
			it.UnauthorizedStep, it.Unauthorized = stageTrackerUnauthorized(it.Reason)
		}
		// A foreign bot's PR the lane filed under 070: nobody in the hive
		// is fixing it, and the caption must not claim so.
		if stage == stagelabels.Fixing && it.Kind == "pr" && stageTrackerBotAuthor(it.Author, it.AuthorKind) {
			it.Caption, it.Actor = stageTrackerBotFixingCaption(*it), StageActorBot
		}
		if c := stageTrackerDuplicateCaption(it); c != "" {
			// Last, so no push or CI wording hides what the row waits for.
			it.Caption, it.Actor = c, StageActorHuman
		}
		it.History = stageTrackerHistory(rec)
		// The reason's stall countdown: how many times this head has
		// re-entered a stage it already visited on the same reason, the
		// budget, and who acts when it is spent (pkg/stallfallback). The 2h
		// age audit reads the same fields the board draws.
		stall := stallfallback.Evaluate(rec, it.Reason, it.Head)
		it.StallCycles, it.StallBudget = stall.Cycles, stall.Budget
		it.StallAction, it.StallActor = string(stall.Action), stall.Actor
	}
	seen := map[string]bool{}
	// Keyed on (repo, kind, number): the cross-kind collision (a PR echoed by
	// the issues feed) is resolved before add, with the PR record winning.
	add := func(it StageTrackerItem) {
		key := it.Repo + "/" + it.Kind + "#" + strconv.Itoa(it.Number)
		if seen[key] {
			return
		}
		seen[key] = true
		resp.Items = append(resp.Items, it)
	}
	prState := s.stageTrackerPRStateResolver(status, resp.RecentlyMerged)
	prOpen := func(repo string, number int) bool { return prState(repo, number) == blockedOnPRStateOpen }
	supersedes := stageTrackerSupersedesIndex(store, status.GitHubBaseURL)
	lineage := stageTrackerLineageIndex(store, status.GitHubBaseURL)
	issueFilter := s.issueFilterConfig()
	addIssue := func(repoName string, decisions map[string]Ownership, issue github.Issue, bucket, bucketReason string, progress *github.IssueChildren, advisoryHint *github.IssueAdvisory) {
		// A closed issue has no stage; a stage label it closed wearing is
		// the closed-issue sweep's to remove, not a row to render
		// (hivecommons/homebrew-hive#127).
		if strings.EqualFold(issue.State, "closed") {
			return
		}
		issue.Repo = nonEmpty(issue.Repo, repoName)
		rec, ok := lookup(repoName, issue.Number)
		it := StageTrackerItem{Repo: repoName, Number: issue.Number, Kind: "issue", Title: issue.Title, Author: issue.Author, Lane: laneIssue,
			Labels: append([]string(nil), issue.Labels...), CreatedAt: timePtr(issue.CreatedAt), UpdatedAt: timePtr(issue.UpdatedAt),
			Bucket: bucket, BucketReason: bucketReason,
			URL: overviewItemURL(issue.URL, issue.Repo, issue.Number, "issue", status.GitHubBaseURL)}
		it.authorTrusted = issue.AuthorTrusted
		it.SHAHold = s.stageTrackerSHAHold(repoName, issue.Number, issue.Labels)
		it.Children = issue.Children
		if it.Children == nil {
			it.Children = progress
		}
		if it.Children == nil {
			it.Children = github.TrackerTaskProgress(issue.Body)
		}
		it.IsTracker = github.RendersAsTracker(issue.IsTracker, it.Children)
		it.Umbrella, it.OwnerOnly = stageTrackerOwnerFlags(cfg, repoName, issue)
		if it.Children != nil && it.Children.AllClosed() {
			it.finishedParentWhy, _ = github.FinishedParentWaits(qualifyRepo(repoName), issue.Number)
		}
		it.ClaimReference = issue.ClaimContext != nil && !issue.ClaimContext.MergedPR && issue.ClaimContext.Reference && issue.ClaimContext.Decision != github.ClaimDecisionReleasedRedStalePR
		if cc := issue.ClaimContext; cc != nil && cc.MergedPR && cc.PRNumber > 0 {
			it.mergedCover = github.BlockedRef{Repo: cc.PRRepo, Number: cc.PRNumber}.From(qualifyRepo(issue.Repo))
		}
		// The verify-once kick's single verification (cmd/hive/verifyonce.go):
		// while no agent claim postdates the covering merge the hive can still
		// verify a likely-done issue, so its row waits instead of asking
		// (hivecommons/hive#27810).
		if cc := issue.ClaimContext; cc != nil && cc.MergedPR && !cc.MergedAt.IsZero() && ownershipLikelyDone(labelSet(issue.Labels)) {
			it.verifyPending, it.verifyUnchecked = s.stageTrackerVerifyPending(qualifyRepo(issue.Repo), issue.Number, cc.MergedAt, now)
		}
		// The enumeration stamps EndUser from the customers store
		// (github.EndUserAuthor); only an issue carries the mark.
		it.EndUserIssue = issue.EndUser
		it.AuthorKind, it.AuthorKindSource = stageTrackerIssueAuthorKind(it.Author, issue.AuthorIsHuman, isClankerOwner)
		it.Origin = stageTrackerIssueOrigin(issue.Labels)
		stage := labelStage(issue.Labels)
		if stage == stagelabels.None && !(ok && rec.Stage != stagelabels.None) {
			stage = bucketStage(bucket)
		}
		// Triage accepted on the labels but no stage anywhere yet: 010, not
		// 000-new, until the engine's next pass (hivecommons/hive#16652).
		stage = s.stageTrackerAcceptedTriageStage(stage, rec, ok, issue.Labels)
		// A held issue is "Open · hold" whatever stage label or store
		// record the hold caught it with; the reconciler drops both on its
		// next cycle (hivecommons/hive#13012). 005-excluded is the one
		// exception: it IS the hold's explicit stage, written by the same
		// reconciler, so the row keeps it and stays in a lane instead of
		// reading as stageless.
		if len(holdLabels(issue.Labels, status.HiveID)) > 0 && stage != stagelabels.Excluded {
			stage, rec, ok = stagelabels.None, stagelabels.Record{}, false
		}
		finish(&it, issue.Labels, stage, rec, ok, false)
		issue = s.dropEndedOwnClaim(repoName, issue, status.HiveID)
		// The claim record outranks a missing stage label: a claim whose
		// label write failed still reads as claimed (hivecommons/hive#24247).
		stageTrackerPromoteLiveClaim(&it, s.stageTrackerLiveIssueClaim(repoName, issue.Number, issue, now))
		stageTrackerSetFinisher(&it, decisions, false)
		it.FiledForHelp = github.ParseFiledForHelpMarker(issue.Body)
		if it.FiledForHelp != "" && s.filedForHelpReleasedSince(qualifyRepo(issue.Repo), issue.Number, issue.UpdatedAt, now) {
			// A maintainer released it from the dashboard after this body
			// was read: the next poll reads the edited body
			// (hivecommons/hive#24141).
			it.FiledForHelp = ""
		}
		it.Credits = github.ParseCreditMarker(issue.Body)
		it.bodyDigest = review.PullRequestBodyDigest(issue.Title, issue.Body)
		it.Pipeline = s.stageTrackerPipelineIssue(issue.Repo, issue.Number, issue.Body)
		stageTrackerBlockedBy(&it, issue.OpenBlockers())
		unread := s.deps != nil && s.deps.GHClient != nil && s.deps.GHClient.BlockedReasonUnread(issue.Repo, issue.Number, now)
		stageTrackerApplyBlockedReason(&it, qualifyRepo(issue.Repo), issue.Body, bucketReason, unread, status.GitHubBaseURL, prState)
		stageTrackerSinceUnblock(&it, rec, ok)
		advisory := stageTrackerAdvisoryFor(issue.Labels, issue.Body, advisoryHint)
		if advisory == nil {
			applyStageTrackerIssueNew(&it, ok, issueFilter, status.Governor, sweep, now)
		}
		if it.Stage == trackerNumberClaimed {
			it.ClaimantKind = s.stageTrackerClaimantKind(repoName, issue.Number)
		}
		if stageTrackerClaimantStage(it.Kind, it.Stage) {
			var worker *stageTrackerWorker
			if w, ok := stageTrackerWorkerOn(workers, repoName, issue.Number); ok {
				worker = &w
			}
			it.Claimant = stageTrackerIssueClaimant(stageTrackerClaimInputs{Ledger: s.stageTrackerLedgerClaim(repoName, issue.Number),
				MarkerKind: issue.ClaimKind, MarkerHolder: issue.ClaimedBy, MarkerHive: issue.ClaimHive, Assignees: issue.Assignees,
				Worker: worker, Since: it.StageSince, HiveID: status.HiveID, IsClankerOwner: isClankerOwner})
		}
		for _, lp := range issue.LinkedPRs {
			// The claims index may still say "open" for a PR the hive closed
			// since (close-first supersession, hivecommons/hive#15135); the
			// snapshot and caches are asked before a closed PR becomes a
			// sub-row.
			if lp.Number > 0 && !lp.Merged && !strings.EqualFold(lp.State, "closed") && !stageTrackerLinkedPRFinished(prState(nonEmpty(lp.Repo, repoName), lp.Number)) {
				it.LinkedPRs = append(it.LinkedPRs, StageTrackerLinkedPR{Number: lp.Number, URL: lp.URL})
			}
		}
		// Why the last contributor relay dropped the issue; an issue with a
		// PR under way has moved on from that.
		if len(it.LinkedPRs) == 0 {
			it.LastIdle = s.stageTrackerLastIdle(qualifyRepo(repoName), issue.Number)
		}
		decided := s.stageTrackerApplyRecordedDecision(&it, rec, ok, qualifyRepo(repoName))
		if slices.Contains(it.Modifiers, modNeedsHuman) || it.Stage == stagelabels.IssueNeedsDecision.Number() {
			it.Blocker = stageTrackerBlockerFor(repoName, issue.Number)
		}
		itemContext := bctx
		if it.Blocker != nil && blocker.Kind(it.Blocker.Kind) == blocker.CapabilityWorkflowsPermission {
			if !workflowPermissionChecked {
				workflowPermissionChecked = true
				if s.deps != nil && s.deps.GHAppAuth != nil {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					info, err := installationPermissionProbe(ctx, s.deps.GHAppAuth)
					cancel()
					workflowPermissionGranted = err == nil && info.Granted("workflows", "write")
				}
			}
			itemContext.WorkflowsGranted = workflowPermissionGranted
			itemContext.ParkingAgent = stageTrackerAgentLane(issue.Labels)
			if workflowPermissionGranted {
				it.Blocker.Short = "Workflow token permission"
			}
			if itemContext.ParkingAgent == "" {
				itemContext.ParkingAgent = issue.Lane
			}
			if workflowPermissionGranted && cfg != nil {
				itemContext.WorkflowsLane = cfg.WorkflowsLaneFor(itemContext.ParkingAgent, qualifyRepo(repoName))
				if agent, ok := cfg.Agents[itemContext.ParkingAgent]; ok && agent.Enabled && agent.ReplicaOf == "" && cfg.AgentServesRepo(itemContext.ParkingAgent, qualifyRepo(repoName)) {
					itemContext.WorkflowsSelfPush = cfg.AgentPushesWorkflows(itemContext.ParkingAgent)
				}
			}
		}
		if advisory == nil {
			stageTrackerApplyFiledForHelp(&it, issue, cfg, status, qualifyRepo)
			if !decided {
				stageTrackerApplyIssueChurn(&it, churnStash, qualifyRepo(repoName))
			}
		}
		if !decided || stageTrackerFiledForHelpStuckReason(it) != "" {
			it.DecisionNeeded = stageTrackerDecisionNeededWith(it, nil, sentinelLabel, now, itemContext)
		}
		it.StageActor = stageTrackerStageActor(it, workers, now)
		applyStageTrackerAdvisory(&it, advisory)
		add(it)
	}
	addPR := func(repoName string, decisions map[string]Ownership, pr github.PullRequest, verdict *github.MergeVerdict, bucket, bucketReason string) {
		// A closed or merged PR has no stage; it is finished work, not a row.
		// The enumeration snapshot may still carry it until the next pass.
		if strings.EqualFold(pr.State, "closed") {
			return
		}
		pr.Repo = nonEmpty(pr.Repo, repoName)
		rec, ok := lookup(repoName, pr.Number)
		if ok && rec.Superseded() {
			// hivecommons/hive#14471: the hive's adoption of this PR merged
			// and the original was told. Closed or not (the App may lack
			// permission on a fork PR), it is finished work, not a row.
			return
		}
		if ok && !rec.Stage.Applies(stagelabels.PRItem) {
			// An issue-only stage has no PR meaning (stagelabels.Stage.For):
			// a record carrying one cannot describe this PR, so the row
			// falls back to the stage its labels/next pass give it instead
			// of reading as triage or another issue bay.
			rec, ok = stagelabels.Record{}, false
		}
		it := StageTrackerItem{Repo: repoName, Number: pr.Number, Kind: "pr", Title: pr.Title, Author: pr.Author, Head: pr.HeadSHA,
			Labels: append([]string(nil), pr.Labels...), CreatedAt: timePtr(pr.CreatedAt), UpdatedAt: timePtr(pr.UpdatedAt),
			Bucket: bucket, BucketReason: bucketReason,
			URL: overviewItemURL(pr.URL, pr.Repo, pr.Number, "pr", status.GitHubBaseURL)}
		it.BaseRef = pr.BaseRef
		it.Credits = append([]string(nil), pr.Credits...)
		it.FromFork, it.MaintainerCanModify = pr.FromFork, pr.MaintainerCanModify
		it.ReviewConversationBlocker = pr.ReviewConversationBlockReason()
		it.ciRed = strings.EqualFold(pr.CIStatus, "failure") || len(pr.FailingChecks) > 0
		it.failingChecks = append([]string(nil), pr.FailingChecks...)
		it.ciChecking = it.Head != "" && !it.ciRed && strings.EqualFold(pr.CIStatus, "pending") && pr.CIChecksRunning
		it.ciUnsettled = it.Head != "" && pr.CIChecksRunning
		it.ciGreen = it.Head != "" && !it.ciRed && !pr.CIChecksRunning && strings.EqualFold(pr.CIStatus, "success")
		it.CIFailingSignatures = stageTrackerFailingSignatures(pr)
		it.baseConflict = prConflictsWithBase(pr)
		it.ConflictsWithBase = it.baseConflict
		it.hiveAuthored = pr.AppAuthored || (s.deps != nil && s.deps.GHClient != nil && s.deps.GHClient.IsHiveAuthorLogin(pr.Author))
		it.workflowOpened = pr.WorkflowOpened
		it.linkedIssueNotPlanned = stageTrackerPRLinkedIssueNotPlanned(pr)
		it.AuthorKind, it.AuthorKindSource = stageTrackerAuthorKind(pr.Labels, pr.Author, pr.AppAuthored, pr.HiveAttributed)
		it.attrAgent, it.attrBackend, it.attrModel = pr.HiveAgent, pr.HiveBackend, pr.HiveModel
		it.AuthorKind, it.AuthorKindSource = stageTrackerRegistryAuthorKind(it.AuthorKind, it.AuthorKindSource, it.Author, isClankerOwner)
		if it.AuthorKindSource == authorKindSrcLabel {
			resp.AuthorKindLabels = true
		}
		it.Tier = stageTrackerTier(pr.Labels)
		if verdict != nil && it.Tier == "" {
			it.Tier = strings.ToLower(strings.TrimSpace(verdict.Tier))
		}
		it.Lane = laneContributor
		if it.AuthorKind == authorKindHive || pr.AppAuthored {
			it.Lane = laneHive
		}
		it.ChangesAddressedBy = stageTrackerChangesAddressedBy(pr)
		it.ChangesRequestedBy = stageTrackerChangesRequestedBy(pr)
		it.changesRequestedOnOlderCommit = prChangeRequestOnOlderCommit(pr)
		if pr.Protection != nil && len(pr.Protection.HumanChangeRequestHeads) != 0 {
			it.changeRequestCommitKnown = !slices.Contains(pr.Protection.HumanChangeRequestHeads, "")
			// One current or unknown review still belongs to the author,
			// even if a different reviewer asked for changes before the push.
			it.changesRequestedOnOlderCommit = pr.HeadSHA != "" && !slices.ContainsFunc(pr.Protection.HumanChangeRequestHeads, func(head string) bool {
				return head == "" || strings.EqualFold(head, pr.HeadSHA)
			})
		}
		if pr.HasOlderChangeRequest() && cfg != nil && s.deps.GHClient != nil && !it.hiveAuthored {
			role, ok := cfg.Dashboard.AuthorizedRole(pr.Author)
			it.authorTrusted = ok && config.RoleAtLeast(role, config.RoleMerger) && s.deps.GHClient.KnownReviewRepoWriter(qualifyRepo(repoName), pr.Author)
		}
		it.authorTrusted = it.authorTrusted || stageTrackerTrustedBotPR(cfg, pr)
		// A stage/* label is written by the hive, but a hand-applied or
		// stale one must not cross kinds either: only PR stages survive.
		liveLabels, rebaseStale := stageTrackerLiveLabels(pr)
		if rebaseStale {
			it.StaleLabels = append(it.StaleLabels, modNeedsRebase)
		}
		finish(&it, liveLabels, stageTrackerPRStage(labelStage(pr.Labels)), rec, ok, pr.Draft)
		it.WorkflowPath = stageTrackerWorkflowPathHeld(it.Reason, rec, ok)
		s.stageTrackerSetNeedsHumanMark(&it)
		stageTrackerSetFinisher(&it, decisions, pr.Draft)
		stageTrackerSetCIReportingStalled(&it, decisions)
		stageTrackerSetHiveFixStalled(&it, decisions)
		if it.Stage == stagelabels.ReturnedToContributor.Number() && it.AuthorKind == authorKindClanker {
			var requesters []string
			if pr.Protection != nil {
				requesters = pr.Protection.ChangesRequestedBy
			}
			it.Caption = stageTrackerReturnedToHiveCaption(it.Caption, it.Author, requesters)
		}
		newState := stageTrackerNewState(it, ok, issueFilter, status.Governor, sweep, now)
		if newState != nil && cfg != nil && !cfg.RepoAutoMergeEnabled(repoName) {
			// No merge lane runs on this repo, so no stage pass will place
			// the PR: say who lands it instead.
			newState = stageTrackerAutoMergeOffNew(newState, verdict, it.AuthorKind)
		}
		applyStageTrackerNew(&it, newState)
		// After the New caption: an unclassified clanker PR whose clanker
		// is offline says what that means for it — not where auto-merge is
		// off, since its "merged without its author" is the lanes' promise.
		if it.New == nil || !it.New.AutoMergeOff {
			it.Caption = stageTrackerOfflineAuthorCaption(it.Caption, it.Presence, it.Stage, adoptionClock, now)
		}
		it.SentinelAlert, it.SentinelFindings, it.SentinelReason, it.SentinelDetails = s.stageTrackerSentinel(evidenceVerifier, repoName, pr.Number, pr.HeadSHA, pr.Labels)
		it.SentinelNotice = it.SentinelAlert && !slices.ContainsFunc(pr.Labels, func(label string) bool {
			return strings.EqualFold(strings.TrimSpace(label), sentinelLabel)
		})
		// The sentinel chip is a merge-gate pill too (the trusted-author
		// notice and the real alert alike): sentinel_alert stays truthful
		// for the gate word and the Decide… preface, but before the gate
		// the chip is held with the other deferred pills.
		if it.SentinelAlert && stageTrackerPillsDeferred(it.Kind, it.Stage, it.Mirrored) {
			it.DeferredModifiers = append([]string{modSentinel}, it.DeferredModifiers...)
		}
		// A PR the blocked sweep holds on its Depends-on targets names the
		// first open one, read from the PR's blocked-on marker comments.
		if reason := github.BlockedOnSeenReason(qualifyRepo(repoName), pr.Number); reason != "" {
			stageTrackerBlockedOnPR(&it, "", reason, status.GitHubBaseURL, prState)
		}
		it.LinkedIssues = stageTrackerPRLinkedIssues(pr, repoName, status.GitHubBaseURL)
		it.Pipeline = s.stageTrackerPipelinePR(pr, it.LinkedIssues)
		if sup, ok := supersedes[stagelabels.Key(repoName, pr.Number)]; ok {
			it.Supersedes = &sup
		}
		it.Lineage = stageTrackerLineageFor(lineage, repoName, pr.Number, pr.HeadRef, status.GitHubBaseURL)
		info, found := superseded[github.ReviewQueueKey(qualifyRepo(repoName), pr.Number)]
		if !found {
			info, found = superseded[github.ReviewQueueKey(repoName, pr.Number)]
		}
		if found && !labelSet(pr.Labels)[github.SupersessionKeepOpenLabel] {
			it.Superseded = &info
			it.Caption = fmt.Sprintf("Superseded by #%d — decide", info.CloserPR)
			if info.KeepReason != "" {
				it.Caption += ": " + info.KeepReason
			}
			it.Actor = "maintainer"
			if it.Stage == trackerNumberFixing && stageTrackerBotAuthor(it.Author, it.AuthorKind) {
				// docs#500: a conflicting bot PR already replaced by a
				// merged one is not a maintainer's decision to make; the
				// bot's next run supersedes it (hivecommons/docs#500).
				it.Caption, it.Actor = stageTrackerBotFixingCaption(it), StageActorBot
			}
		}
		var agg *review.Aggregate
		if a, ok := verdictFor(repoName, pr.Number, pr.HeadSHA, stageTrackerParkedOnDecision(it)); ok {
			agg = &a
		}
		if it.Stage == trackerNumberReviewPending && it.Superseded == nil {
			if clause := stageTrackerReviewWaitClause(agg, dispatchState, qualifyRepo(repoName), repoName, pr.Number, pr.HeadSHA, now); clause != "" {
				it.Caption = joinClause(it.Caption, clause)
			}
		}
		if n, ok := stageTrackerFixerExhaustedAttempts(it.Reason); ok && it.Stage == trackerNumberNeedsDecision {
			it.Caption, it.Actor = stageTrackerFixerExhaustedCaption(n, stageTrackerFixerExhaustedSummary(agg)), "maintainer"
		}
		stageTrackerApplyFiledForHelpPR(&it, qualifyRepo(repoName), func(repo string, issue int) bool {
			return s.filedForHelpReleasedSince(repo, issue, time.Time{}, now)
		})
		it.DecisionNeeded = stageTrackerDecisionNeededWith(it, agg, sentinelLabel, now, bctx)
		it.StageActor = stageTrackerStageActor(it, workers, now)
		stageTrackerApplyFixerStatus(&it, stageTrackerFixerStatus(dispatchState, verdictArtifact, reroute, qualifyRepo(repoName), pr.Number, pr.HeadSHA), workers)
		activityPR := pr
		activityPR.Repo = qualifyRepo(repoName)
		// Checks delivered by webhook since the last listing, laid over it;
		// a head the cycle never listed counts from the deliveries alone
		// (hivecommons/hive#16521).
		activityPR.CIActivity = github.HeadCIActivity(activityPR.Repo, pr.HeadSHA, pr.CIActivity)
		s.stageTrackerRelistStaleCI(activityPR, now)
		it.CIActivity = stageTrackerCIActivity(activityPR, now)
		if it.CIActivity != nil {
			allowed := s.deps != nil && s.deps.GHClient.HeldRunsAllowed(activityPR.Repo, pr.Number, pr.HeadSHA)
			it.CIActivity.HeldRuns = stageTrackerHeldRunsOf(activityPR, it.authorTrusted, allowed)
		}
		stageTrackerSetMergeKinds(&it, pr, activityPR.CIActivity, liveLabels, status.HiveID, rec)
		// The rule's facts cannot read the repository's own level or
		// auto-merge switch, and below the level where the hive merges no
		// merge lane runs to state one: said here, a ready row asks for its
		// merge instead of promising a queue that never takes it
		// (hivecommons/hive#28678).
		it.personMerges = s.stageTrackerHumanMerges(repoName)
		it.laneTakesAuthor = it.laneTakesAuthor || s.mergeLaneTrustsAuthor(activityPR.Repo, pr.Author)
		var bundle *evidence.Bundle
		if evidenceVerifier != nil && pr.HeadSHA != "" {
			bundle, _ = github.LoadVerifiedReviewEvidence(github.ReviewEvidencePath("", activityPR.Repo, pr.Number, pr.HeadSHA), *evidenceVerifier)
		}
		var currentAggregate *review.Aggregate
		if a, found := verdictFor(activityPR.Repo, pr.Number, pr.HeadSHA, false); found {
			currentAggregate = &a
		} else if a, found := verdictFor(repoName, pr.Number, pr.HeadSHA, false); found {
			a.Repo = activityPR.Repo
			currentAggregate = &a
		}
		// A person's recorded approval decision on this head answers the
		// verdict that asked it, so the row must not ask again
		// (hivecommons/hive#25370). recordedReviewAnswer applies the same
		// approval-kind, decision-source filter the ownership pass does, so
		// a changes_requested directive never clears the ask.
		_, it.reviewAnswered = recordedReviewAnswer([]string{activityPR.Repo, repoName}, pr.Number, pr.HeadSHA, currentAggregate)
		// So does a GitHub Approve review on this head, given after that
		// verdict by the person the stage pass accepted as the head's
		// approver: the hive already moved on, and the row must not ask
		// the same question again (hivecommons/hive#28611).
		it.reviewAnswered = it.reviewAnswered || stageTrackerApprovalAnswersReview(it, pr, rec, currentAggregate)
		it.reviewRefusedChecks, it.personReview, it.reviewByPerson = pr.ReviewBlockingChecks(), stageTrackerPersonReview(pr), !reviewerLane
		if currentAggregate != nil && currentAggregate.HeadSHA == pr.HeadSHA && currentAggregate.BodyDigest == pr.BodyDigest {
			it.RequestedChanges = currentAggregate.RequestedChanges
		}
		if currentAggregate != nil && review.SameHeadSHA(currentAggregate.HeadSHA, pr.HeadSHA) {
			headReview := recommendationReviewFacts(*currentAggregate)
			it.headReview = &headReview
		}
		it.ReviewActivity = stageTrackerReviewActivity(activityPR, bundle, currentAggregate, dispatchState, status, now)
		stageTrackerCountPerspectives(it.ReviewActivity, activityPR, bundle, currentAggregate, dispatchState, stageTrackerRepoQualifier(status), expectedPerspectives)
		stageTrackerReviewPresenceState(it.ReviewActivity, status, activityPR.Repo, pr.Number, now)
		stageTrackerReviewPendingState(it.ReviewActivity, it.Stage, it.StageSince, reviewerLane)
		stageTrackerReviewFallbackState(it.ReviewActivity, stageTrackerReviewFallbackInputsFor(&it, pr, reviewerLane))
		// The decision above was derived before the row knew its CI, its
		// recorded answer and its review activity, so neither the answered
		// review question nor the CI-only author park could fire there. Now
		// that they are known, such a row re-derives its decision (the
		// outranking cases still apply) and its person's reason, so the
		// popover, the human reason and the review-question sweep stop
		// asking a question that is answered or that only CI moves
		// (hivecommons/hive#25849 review).
		if it.DecisionNeeded != nil && (stageTrackerReviewDecisionAnsweredHere(it) || stageTrackerAuthorWorkOnly(it)) {
			it.DecisionNeeded = stageTrackerDecisionNeededWith(it, agg, sentinelLabel, now, bctx)
			if it.StageActor != nil && it.StageActor.Kind == StageActorHuman {
				it.StageActor.HumanReason = stageTrackerHumanReason(it, it.StageActor)
			}
		}
		stageTrackerLeadApproveForSignOff(&it)
		if stageTrackerClaimantStage(it.Kind, it.Stage) {
			var worker *stageTrackerWorker
			if w, ok := stageTrackerWorkerOn(workers, repoName, pr.Number); ok {
				worker = &w
			}
			it.Claimant = stageTrackerPRClaimant(stageTrackerClaimInputs{Ledger: s.stageTrackerLedgerClaim(repoName, pr.Number), HiveID: status.HiveID,
				Worker: worker, Since: it.StageSince, Labels: pr.Labels, Author: it.Author, AuthorKind: it.AuthorKind, HiveAgent: pr.HiveAgent})
		}
		// The relay working the row's rework holds it, whoever opened the PR
		// (hivecommons/hive#26249).
		stageTrackerReworkWorkerClaimant(&it)
		add(it)
	}
	for _, repo := range status.Repos {
		repoName := overviewRepoName(repo)
		// The repo's canonical open-items set (open_items.go): the same
		// items, deduplicated the same way, that the Overview tile and its
		// sidebar pill count, so the tracker's unfiltered total is the
		// tile's issues + PRs by construction.
		for _, it := range repoOpenItems(repo) {
			switch {
			case it.Kind == "issue" && !it.Sidelined:
				addIssue(repoName, repo.Ownership, it.Issue, "", "", nil, nil)
			case it.Kind == "pr" && !it.Sidelined:
				addPR(repoName, repo.Ownership, it.PR.pr, it.PR.verdict, "", "")
			case it.Kind == "issue":
				// The enumeration's sidelined issues: parked in a work-detail
				// bucket, the open items the first tracker never showed.
				w := it.WorkIssue
				addIssue(repoName, repo.Ownership, github.Issue{Repo: w.Repo, Number: w.Number, Title: w.Title, Author: w.Author, AuthorIsHuman: w.AuthorIsHuman, AuthorTrusted: w.AuthorTrusted, EndUser: w.EndUser, Labels: w.Labels, Assignees: w.Assignees,
					CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt, URL: w.URL, ClaimKind: w.ClaimKind, ClaimedBy: w.ClaimedBy, ClaimHive: w.ClaimHive, LinkedPRs: w.LinkedPRs, ClaimContext: w.ClaimContext, IsTracker: w.IsTracker, Children: w.Children}, w.Bucket, w.Reason, w.TrackerProgress, w.Advisory)
			default:
				w := it.WorkPR
				addPR(repoName, repo.Ownership, github.PullRequest{Repo: w.Repo, Number: w.Number, Title: w.Title, Author: w.Author, Labels: w.Labels, Draft: w.Draft,
					AppAuthored: w.AppAuthored, HiveAttributed: w.HiveAttributed, WorkflowOpened: w.WorkflowOpened, CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt, URL: w.URL, BaseRef: w.BaseRef, HeadSHA: w.HeadSHA, LinkedIssues: w.LinkedIssues, ReferencedIssues: w.ReferencedIssues, Credits: w.Credits}, nil, w.Bucket, w.Reason)
			}
		}
	}
	resp.OpenIssues, resp.OpenPRs = stageTrackerOpenCounts(resp.Items)
	stageTrackerMergeTrainPostPass(resp.Items, mergeTrainQueueOptionsFrom(cfg, sweep, now), &s.mergeTrains)
	stageTrackerMergeTrainStallWarnings(&s.mergeTrains, resp.Items, now)
	stageTrackerLineageFillAuthors(resp.Items)
	s.applyOperatorActions(resp.Items, now)
	s.applyAutoActions(resp.Items)
	s.applyActionHistory(resp.Items)
	s.applyFixAttemptHistory(resp.Items)
	// A row the operator just closed from the dashboard leaves at once,
	// before GitHub's list catches up (hivecommons/hive#15436).
	resp.Items = stageTrackerDropOperatorClosed(resp.Items, now, operatorActionClosedGrace())
	// So does one the merged ledger knows is merged (hivecommons/hive#27710).
	// Here, before anything is counted or linked, so no header count, waiting
	// list or issue row keeps a trace of it.
	s.stageTrackerDropClosedRows(&resp)
	resp.OpenIssues, resp.OpenPRs = stageTrackerOpenCounts(resp.Items)
	s.applyDecidedProjection(resp.Items, now)
	applyRebaseAttempts(resp.Items, now)
	s.applyRebaseMergeFollowThrough(resp.Items, now)
	deferralSuccessors := stageTrackerDeferralSuccessors(resp.Items, qualifyRepo)
	for i := range resp.Items {
		it := &resp.Items[i]
		if it.Kind != "pr" {
			continue
		}
		activityItem := *it
		activityItem.Repo = qualifyRepo(it.Repo)
		// A push projection can advance the head ahead of the cached PR list.
		// Never leave old-head approval/check verdicts on the projected item.
		if it.CIActivity == nil || !strings.EqualFold(it.CIActivity.Head, it.Head) {
			it.CIActivity = trackerUnknownActivity(it.Head, stageTrackerCINoDataCaption(it.Head))
		}
		if it.ReviewActivity == nil || !strings.EqualFold(it.ReviewActivity.Head, it.Head) {
			it.reviewRefusedChecks, it.personReview = nil, stageTrackerHolder{}
			currentPR := github.PullRequest{Repo: activityItem.Repo, Number: it.Number, HeadSHA: it.Head, Author: it.Author}
			var bundle *evidence.Bundle
			if evidenceVerifier != nil && it.Head != "" {
				bundle, _ = github.LoadVerifiedReviewEvidence(github.ReviewEvidencePath("", currentPR.Repo, it.Number, it.Head), *evidenceVerifier)
			}
			var currentAggregate *review.Aggregate
			if a, found := verdictFor(currentPR.Repo, it.Number, it.Head, false); found {
				currentAggregate = &a
			} else if a, found := verdictFor(it.Repo, it.Number, it.Head, false); found {
				a.Repo = currentPR.Repo
				currentAggregate = &a
			}
			it.ReviewActivity = stageTrackerReviewActivity(currentPR, bundle, currentAggregate, dispatchState, status, now)
			stageTrackerCountPerspectives(it.ReviewActivity, currentPR, bundle, currentAggregate, dispatchState, stageTrackerRepoQualifier(status), expectedPerspectives)
			stageTrackerReviewPresenceState(it.ReviewActivity, status, currentPR.Repo, it.Number, now)
			stageTrackerReviewPendingState(it.ReviewActivity, it.Stage, it.StageSince, reviewerLane)
			stageTrackerReviewFallbackState(it.ReviewActivity, stageTrackerReviewFallbackInputsFor(it, currentPR, reviewerLane))
		}
		// A review an external reviewer has claimed reads as work in flight
		// (assigned to the holder), not as an unassigned queue entry: the
		// claim is the only record of it before the first verdict lands
		// (stage_tracker_review_claim.go).
		if claim, ok := s.reviewClaimOn(activityItem.Repo, it.Number); ok {
			stageTrackerApplyReviewClaim(it.ReviewActivity, claim, now)
		}
		activityItem.CIActivity, activityItem.ReviewActivity = it.CIActivity, it.ReviewActivity
		deferralNote := ""
		activityItem.Deferral, deferralNote = stageTrackerReviewDeferral(stageTrackerDeferralFor(&activityItem, deferrals, status.GitHubBaseURL), activityItem.Repo, deferralSuccessors, adoptionClock.GraceOnline, now)
		stageTrackerApplyCodeActivity(&activityItem, dispatchState, status, now)
		stageTrackerApplyRemediationWithLane(&activityItem, dispatchState, status, stageTrackerFixerAgent(cfg), s.stageTrackerLaneClaim(activityItem.Repo, it.Number), now)
		stageTrackerNoteDeferral(&activityItem, deferralNote)
		it.CodeActivity, it.Remediation, it.Deferral, it.ReviewActivity, it.DisplayColumn, it.Caption = activityItem.CodeActivity, activityItem.Remediation, activityItem.Deferral, activityItem.ReviewActivity, activityItem.DisplayColumn, activityItem.Caption
		stageTrackerApplyReworkOwedBy(it)
		s.stageTrackerApplyRelease(it, activityItem.Repo, now)
		stageTrackerApplyTrainQueuedCaption(it)
		stageTrackerApplyReviewGateCaption(it)
		s.stageTrackerApplyRealBlocker(it, activityItem.Repo)
		stageTrackerApplyPersonActsOnPRPill(it)
	}
	stageTrackerApplyReauthor(resp.Items, store, status.GitHubBaseURL, now)
	// The live-holder rule (hivecommons/hive#25460): an item the role-work
	// lane or a presence heartbeat reports holding reads Remediating and
	// offers no takeover, whatever author-owned wording the earlier passes
	// produced. Before the human counts so a held row is not counted as
	// waiting on a person.
	s.stageTrackerApplyLiveHolderPresentation(resp.Items, status, now)
	s.stageTrackerApplyWorkerFindings(resp.Items, now)
	s.stageTrackerCoverAbandoned(resp.Items, store, now)
	stageTrackerSettleFixOwed(resp.Items)
	resp.NeedsHuman, resp.OnHold, resp.WaitingOnPR = stageTrackerHumanCounts(resp.Items)
	resp.IntegrationQueues = s.stageTrackerNativeQueues(now)
	resp.IntegrationExecution = s.stageTrackerIntegrationExecution()
	resp.MergeTrainStacks = s.stageTrackerMergeTrainStacks(now)
	preparationState := s.stageTrackerPRStateResolver(nil, resp.Merged24h)
	resp.BasePreparation = s.stageTrackerPreparation(resp.Items, now, func(repo string, number int) string {
		for _, merged := range resp.Merged24h {
			if merged.Number == number && strings.EqualFold(merged.Repo, repo) {
				return blockedOnPRStateMerged
			}
		}
		if state := preparationState(repo, number); state != "" {
			return state
		}
		for _, closed := range resp.RecentlyClosed {
			if closed.Number == number && strings.EqualFold(closed.Repo, repo) {
				return blockedOnPRStateClosed
			}
		}
		return ""
	})
	resp.MergeTrainModes = s.stageTrackerMergeTrainModes(resp.Items)
	stageTrackerAttachTrainHistory(resp.MergeTrainModes, resp.BasePreparation, resp.Merged24h, now)
	unclaimedPRs := s.stageTrackerLinkUnclaimedPRs(resp.Items, qualifyRepo)
	stageTrackerResolveLinkedPRs(resp.Items, func(repo string, number int) bool {
		if resp.droppedClosed[stageTrackerItemKey(repo, number)] {
			// The snapshot still lists it as open; the ledger knows better.
			return false
		}
		return prOpen(repo, number) || unclaimedPRs[repo+"#"+strconv.Itoa(number)]
	})
	// The 2026-12-20 role-work incident: an issue the ONE admission ladder
	// withholds must not read as
	// workable on the board. Runs after link resolution so covered rows keep
	// their nested PRs, and before the human counts so a withheld row is not
	// also counted as waiting on a person.
	s.stageTrackerApplyWithheld(resp.Items, status, qualifyRepo)
	// After link resolution (the nested PR's own stage is only known from
	// there on): an issue may not claim coverage by PRs no lane can offer.
	stageTrackerCoveredByUnstagedPR(resp.Items)
	// After link resolution: the block skips a nested PR whose issue is
	// counted, and NestedUnder is only known from here on.
	resp.WaitingOnHuman = stageTrackerWaitingOnHuman(resp.Items)
	yourTurn := resp.WaitingOnHuman
	resp.YourTurn = &yourTurn
	stageTrackerApplyTriagePR(resp.Items)
	stageTrackerMarkClosedBy(resp.Items, s.mergedLedger().ClosedBy)
	stageTrackerResolveActors(resp.Items)
	// Producer labels come from recorded evidence (a relay session's claim, a
	// dashboard action), never from the shared contributor login; see
	// actor_kind.go. Runs after the claimants and operator actions are stamped.
	stageTrackerResolveActivityActors(resp.Items)
	stageTrackerResolveHumanAttention(resp.Items)
	stageTrackerResolveHumanGates(resp.Items, now)
	stageTrackerResolveMergeBlockers(resp.Items)
	s.stageTrackerApplyWork(resp.Items, status, now)
	s.stageTrackerApplyConsistency(&resp)
	// After the one rule settled which rows ask: only those carry the
	// adjudicator's recommendation (hivecommons/hive#28737).
	s.stageTrackerApplyRecommendations(resp.Items)
	// On the settled rows: who is drawn in a train follows what each row says.
	stageTrackerTrainsWithoutAsks(resp.Items, mergeTrainQueueOptionsFrom(cfg, sweep, now), &s.mergeTrains)
	stageTrackerSettleTrains(resp.MergeTrainModes, resp.BasePreparation, resp.Items, s.trainSharedFilesSource(), qualifyRepo)
	s.stageTrackerLogMergeQueueBlockers(resp.Items)
	resp.People = stageTrackerPeople(resp.Items, s.mergedLedger().Since(now.Add(-mergedLedgerRetention), now), isClankerOwner, now)
	// Identity facts (relay id, tier, live role/admission, current load) are
	// filled once here so every avatar hover is a client-side map lookup.
	s.enrichStageTrackerPeople(resp.People)
	s.stageTrackerApplyPriority(resp.Items)
	// After the priority reasons: they rank the members of a merge train.
	s.stageTrackerApplyHeadOverlap(&resp, qualifyRepo)
	s.stageTrackerApplyTrainHandout(&resp, qualifyRepo, now)
	sort.SliceStable(resp.Items, stageTrackerLess(resp.Items))
	resp.Rows = len(stageTrackerRowIndices(resp.Items))
	resp.Flow = s.stageTrackerFlow(&resp, status, now)
	// Last: the adjudicator's lane is the finished board's own list of what
	// asks a person (your_turn_lane.go).
	s.observeYourTurn(&resp, now)
	return resp
}

// Ordering tiers within a stage (stageTrackerAttentionTier; the dashboard's
// STAGE_TRACKER_TIER_* carry the same values).
const (
	stageTrackerTierAttention = 0
	stageTrackerTierNormal    = 1
	stageTrackerTierSunk      = 2
)

// stageTrackerAttentionStages are the stages that park an item on a person
// (dashboard STAGE_TRACKER_ATTENTION_STAGES): issue needs-decision, PR
// needs-author / returned-to-contributor, PR needs-decision and
// ready-for-human-merge.
var stageTrackerAttentionStages = []int{stagelabels.IssueNeedsDecision.Number(), stagelabels.NeedsAuthor.Number(), stagelabels.ReturnedToContributor.Number(), stagelabels.NeedsDecision.Number(), stagelabels.ReadyForHumanMerge.Number()}

// stageTrackerHumanMods are the modifiers that park an item on a person
// (dashboard STAGE_TRACKER_HUMAN_MODS).
var stageTrackerHumanMods = []string{modHold, modUnauthorized, modNeedsHuman, modNeedsDecision, modNeedsRebase, modBlocked, modStalled}

// stageTrackerNeedsHumanStages are the stages where only a person can
// advance the item (dashboard STAGE_TRACKER_NEEDS_HUMAN_STAGES): 015
// triage-needed, 045 issue needs-decision, 085 PR needs-decision, 090
// ready-for-human-merge; 071 needs-author and 072 returned-to-contributor
// count only when the author is a human (stageTrackerNeedsHumanAuthorStages).
var stageTrackerNeedsHumanStages = []int{stagelabels.TriageNeeded.Number(), stagelabels.IssueNeedsDecision.Number(), stagelabels.NeedsDecision.Number(), stagelabels.ReadyForHumanMerge.Number()}

// stageTrackerNeedsHumanAuthorStages park the PR on its author; a human
// author must act, a clanker's or hive's PR is re-kicked by the hive.
var stageTrackerNeedsHumanAuthorStages = []int{stagelabels.NeedsAuthor.Number(), stagelabels.ReturnedToContributor.Number()}

// stageTrackerNeedsHumanMods are the pills that mean "a person must decide
// or act" (dashboard STAGE_TRACKER_NEEDS_HUMAN_MODS). hold is deliberately
// absent (On hold is its own chip); stalled, regressed, blocked,
// needs-rebase and draft are the hive's or nobody's to move.
var stageTrackerNeedsHumanMods = []string{modNeedsHuman, modNeedsDecision, modUnauthorized}

// stageTrackerNeedsHuman is the stage/modifier fallback for "Needs human" —
// the payload's per-item flag and count read it only for rows without an
// ownership decision (stageTrackerHumanCounts), as does the SPA's mirror
// (dashboard stageTrackerItemNeedsHuman): a human decision or action is the
// only thing that advances the item. A hold wins: a held item is paused, not
// waiting on a person (hivecommons/hive#15008). An author-stage row whose only
// named blocker is CI is work for the fix lane rather than a decision
// (stageTrackerAuthorWorkOnly). The SPA fallback
// (static-src/js/tracker-filter.js stageTrackerItemNeedsHuman) is
// intentionally not mirrored here: a row with an ownership decision reads
// your_turn instead, so only ownership-less rows can diverge.
func stageTrackerNeedsHuman(it StageTrackerItem) bool {
	// An advisory waits on nobody: reading and closing it is a courtesy,
	// not a decision the pipeline is parked on (hivecommons/hive#15381).
	if stageTrackerOnHold(it) || it.Advisory != nil {
		return false
	}
	// An issue whose only blocker is the PR covering it is waiting on that
	// PR, not on a person: the PR row is the one human gate
	// (stageTrackerIssueWaitingOnCoveringPR), reported in waiting_on_pr.
	if stageTrackerIssueWaitingOnCoveringPR(it) {
		return false
	}
	// A review question a person already answered on this head is not a
	// decision still owed (stageTrackerReviewDecisionAnsweredHere).
	if stageTrackerReviewDecisionAnsweredHere(it) {
		return false
	}
	if it.BlockedOwnerReason != "" || stageTrackerFiledForHelpStuckReason(it) != "" {
		return true
	}
	if slices.ContainsFunc(it.Modifiers, func(m string) bool { return slices.Contains(stageTrackerNeedsHumanMods, m) }) {
		return true
	}
	if slices.Contains(stageTrackerNeedsHumanStages, it.Stage) {
		return true
	}
	humanOwner := it.AuthorKind == authorKindHuman || (it.Adoption != nil && it.Adoption.BlockedBy == stagelabels.AdoptBlockedAuthorPerson)
	if !slices.Contains(stageTrackerNeedsHumanAuthorStages, it.Stage) || !humanOwner || stageTrackerPushPending(it) {
		return false
	}
	// A row whose only named blocker is the head's own CI is work, not a
	// decision: the fix lane, or the author's own push, moves it
	// (stageTrackerAuthorWorkOnly). A fork the hive can supersede is the
	// ownership pass's call (ownership_fork_takeover.go): a human-authored row
	// never carries the fork-rehome refusal here.
	return !stageTrackerAuthorWorkOnly(it)
}

// stageTrackerReasonOnOtherHead reports that a store record's reason was
// observed on a different head than the row's: the stage pass notes the head
// it saw in Record.ActivityHead, and when both that and the PR's head are
// known and differ, the reason describes an older commit. It is the same gate
// stageReasonFor and prParkReasonFor (ownership_review_refusal.go) apply
// before feeding a reason to the ownership decision.
func stageTrackerReasonOnOtherHead(rec stagelabels.Record, head string) bool {
	seen, current := strings.TrimSpace(rec.ActivityHead), strings.TrimSpace(head)
	return seen != "" && current != "" && !strings.EqualFold(seen, current)
}

// stageTrackerOnHold is the hold-pill fallback, read for rows without an
// ownership decision (stageTrackerHumanCounts); it mirrors the dashboard's
// stageTrackerItemOnHold fallback: the row wears the hold pill.
func stageTrackerOnHold(it StageTrackerItem) bool {
	return slices.Contains(it.Modifiers, modHold)
}

// stageTrackerHumanCounts sets every item's NeedsHuman / OnHold / WaitingOnPR
// flag and returns the three totals for the payload header. One rule decides
// NeedsHuman for every row (stageTrackerHumanNeed, human_need.go) — the same
// rule the server's your-turn decision and the status payload use — and the
// result is the same field the SPA's chip and filter read (dashboard
// stageTrackerItemNeedsHuman / stageTrackerItemOnHold), so the per-item
// flags, the payload totals and the chips cannot disagree. A machine wait in
// flight (CI running, the review gate waiting on a verdict, a fixer lane
// about to pick a red check up) is not NeedsHuman: the row keeps its stage,
// caption and reason and reads as waiting elsewhere. A held row that is not
// the operator's turn counts as on hold whether or not it is waiting on
// someone else: no row wearing the hold pill drops out of both chips. A held
// NeedsHuman row with a stored decision is not OnHold, so a caller that must
// skip every held row (the automated pickers) checks the hold pill itself
// (stageTrackerOnHold), never OnHold alone; a decision-less held row keeps
// its hold pill either way. An advisory is never NeedsHuman, and a row that
// is not NeedsHuman carries no NeedsHumanWhy. Rows without a decision keep
// the stage/modifier predicates below.
func stageTrackerHumanCounts(items []StageTrackerItem) (needsHuman, onHold, waitingOnPR int) {
	for i := range items {
		// One rule decides every row (human_need.go): a machine wait in
		// flight is not Needs human, whether the row carries a stored
		// your-turn decision or falls back to its stage and modifiers.
		items[i].NeedsHuman = stageTrackerHumanNeed(items[i]) == HumanNeedPerson
		items[i].NeedsHumanWhy = stageTrackerNeedsHumanWhyFor(items[i])
		items[i].WaitingOnPR = stageTrackerIssueWaitingOnCoveringPR(items[i])
		// A held row that is not the operator's turn counts as on hold
		// whether or not it waits on someone else, so no held row drops out
		// of both chips. A decision-less held row keeps its hold pill even
		// when the row also needs a person (a hive hold states both).
		if o := items[i].Ownership; o != nil {
			items[i].OnHold = stageTrackerOnHold(items[i]) && !o.YourTurn
		} else {
			items[i].OnHold = stageTrackerOnHold(items[i])
		}
		if !items[i].NeedsHuman {
			// The reason rides only a row that needs a human: the SPA
			// shows it on needs_human rows alone, so a reason on a row
			// the rule says is not a person's wait would claim a need the
			// flag denies.
			items[i].NeedsHumanWhy = nil
		}
		if items[i].NeedsHuman {
			needsHuman++
		}
		if items[i].OnHold {
			onHold++
		}
		if items[i].WaitingOnPR {
			waitingOnPR++
		}
	}
	return needsHuman, onHold, waitingOnPR
}

// stageTrackerSunkMods are the modifiers that sink a row to the bottom of
// its stage (dashboard STAGE_TRACKER_SUNK_MODS): a person parked it, or it
// is a draft nobody should act on yet.
var stageTrackerSunkMods = []string{modHold, modDraft}

// stageTrackerRegressionHandled mirrors the dashboard's
// stageTrackerRegressionHandled: a regressed item with no human-gate
// modifier on a hive-driven stage is the hive's to work through.
func stageTrackerRegressionHandled(it StageTrackerItem) bool {
	if !slices.Contains(it.Modifiers, modRegressed) {
		return false
	}
	if slices.ContainsFunc(it.Modifiers, func(m string) bool { return slices.Contains(stageTrackerHumanMods, m) }) {
		return false
	}
	return !slices.Contains(stageTrackerAttentionStages, it.Stage)
}

// stageTrackerNeedsAttention mirrors the dashboard's
// stageTrackerNeedsAttention: the item shows a pill or sits on a stage
// parked on a person. Only the shown Modifiers count, so a merge-gate pill
// held back until the gate never promotes a row.
func stageTrackerNeedsAttention(it StageTrackerItem) bool {
	if it.Advisory != nil || stageTrackerRegressionHandled(it) {
		return false
	}
	return len(it.Modifiers) > 0 || slices.Contains(stageTrackerAttentionStages, it.Stage)
}

// stageTrackerAttentionTier is the item's ordering tier within its stage
// (the dashboard's stageTrackerAttentionTier agrees): rows parked on a
// person first, then the rest, then rows nobody should act on — hold
// (incl. do-not-merge/*) and draft. The direction toggle never flips it.
func stageTrackerAttentionTier(it StageTrackerItem) int {
	if slices.ContainsFunc(it.Modifiers, func(m string) bool { return slices.Contains(stageTrackerSunkMods, m) }) {
		return stageTrackerTierSunk
	}
	if stageTrackerNeedsAttention(it) {
		return stageTrackerTierAttention
	}
	return stageTrackerTierNormal
}

// stageTrackerLess orders the payload: stage descending, then
// attention-first within the stage (stageTrackerAttentionTier), then the
// item that has waited longest, then repo and number — the dashboard's
// default view, so chat and hub consumers read the same order.
func stageTrackerLess(items []StageTrackerItem) func(i, j int) bool {
	return func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Stage != b.Stage {
			return a.Stage > b.Stage
		}
		if ta, tb := stageTrackerAttentionTier(a), stageTrackerAttentionTier(b); ta != tb {
			return ta < tb
		}
		// Within a stage and tier an end-user customer's issue leads: the
		// person the hive is built for, and the one whose report has no other
		// route in. The attention tier still wins above it (needs-human and
		// the other person-parked rows), and age-first still decides among
		// end-user issues and among everything else.
		if a.EndUserIssue != b.EndUserIssue {
			return a.EndUserIssue
		}
		// Within a tier the item that has waited longest comes first: it is
		// the one most likely to need a human.
		at, bt := trackerSince(a), trackerSince(b)
		if at.IsZero() != bt.IsZero() {
			return !at.IsZero()
		}
		if !at.Equal(bt) {
			return at.Before(bt)
		}
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		return a.Number < b.Number
	}
}

func trackerSince(it StageTrackerItem) time.Time {
	if it.StageSince != nil {
		return *it.StageSince
	}
	return time.Time{}
}

// stageTrackerClaimantKind maps the live claim holder's ledger kind onto
// the tracker's author kinds: a person is human, one of the hive's own
// agents is hive, a relay contributor or outside bot is clanker. Empty when
// the ledger is off or holds no claim.
func (s *Server) stageTrackerClaimantKind(repo string, number int) string {
	l := s.claimsLedger()
	if l == nil {
		return ""
	}
	c, ok := l.Lookup(repo, number)
	if !ok {
		return ""
	}
	switch c.Kind {
	case claims.KindHuman:
		return authorKindHuman
	case claims.KindAgent:
		return authorKindHive
	case claims.KindContributor, claims.KindExternal:
		return authorKindClanker
	}
	return ""
}

// stageTrackerOpenCounts counts the tracker's items by kind.
func stageTrackerOpenCounts(items []StageTrackerItem) (issues, prs int) {
	for _, it := range items {
		if it.Kind == "pr" {
			prs++
		} else {
			issues++
		}
	}
	return issues, prs
}

func repoWorkIssue(raw any) (github.RepoWorkIssue, bool) {
	switch v := raw.(type) {
	case github.RepoWorkIssue:
		return v, true
	case *github.RepoWorkIssue:
		if v != nil {
			return *v, true
		}
	}
	return github.RepoWorkIssue{}, false
}

func repoWorkPR(raw any) (github.RepoWorkPR, bool) {
	switch v := raw.(type) {
	case github.RepoWorkPR:
		return v, true
	case *github.RepoWorkPR:
		if v != nil {
			return *v, true
		}
	// A served copy wraps sidelined drafts with their Overview card fields
	// (overview_status.go).
	case overviewStatusNonActionablePR:
		return v.RepoWorkPR, true
	case *overviewStatusNonActionablePR:
		if v != nil {
			return v.RepoWorkPR, true
		}
	}
	return github.RepoWorkPR{}, false
}

// stageTrackerRESTCaller tags the endpoint's requests in the REST
// accounting (/api/gh-rate-limits). Serving the tracker is Charged 0; the
// only GitHub reads are the memoised issues GETs that title untitled links
// (stageTrackerEnrichSoftLinks).
const stageTrackerRESTCaller = "dashboard:stage-tracker"

// stageTrackerCache is the memoised payload: the encoded body, its ETag and
// when it was built.
type stageTrackerCache struct {
	body        []byte
	etag        string
	generatedAt time.Time
	// items are the rows this process built, before the previous process's
	// saved board is drawn onto the served body (stage_tracker_saved_board.go):
	// the readers that act on a row (delegatedTrackerItems,
	// stageTrackerCachedPR, stageTrackerCachedItem) read them, never a saved
	// row. They are shared: a reader copies what it changes.
	items []StageTrackerItem
	// stale is set by invalidateStageTrackerCache: the body is still served
	// while the next request rebuilds, so an invalidation never blocks and a
	// reader never waits behind a build it did not start.
	stale bool
}

// stageTrackerBuild is the single in-flight /api/stage-tracker rebuild. done
// is closed when the cache has been updated (or the build failed).
type stageTrackerBuild struct {
	done chan struct{}
}

// stageTrackerSource values for the X-Hive-Stage-Tracker-Source header and
// the payload's source field.
const (
	stageTrackerSourceFreshName = "fresh"
	stageTrackerSourceCacheName = "cache"
	// stageTrackerSourceStaleName marks a body served from the cache while a
	// rebuild is in flight or after an invalidation: still the last complete
	// tracker, just older than the status it will be rebuilt from.
	stageTrackerSourceStaleName = "stale"
)

func (s *Server) stageTrackerCacheTTL() time.Duration {
	if s != nil && s.deps != nil && s.deps.Config != nil {
		return s.deps.Config.StageTrackerCacheTTL()
	}
	return (*config.Config)(nil).StageTrackerCacheTTL()
}

// stageTrackerPayload returns the cached body when it is younger than the
// TTL and not invalidated, else builds, encodes and caches a new one. fresh
// reports a rebuild by this call.
//
// The build runs OUTSIDE stageTrackerCacheMu and at most one runs at a time:
// the mutex only guards the cached fields, so invalidateStageTrackerCache
// (every webhook, every status publish) returns at once instead of queueing
// behind a build that walks the evidence tree on NFS. Requests that arrive
// while a build is in flight are served the previous body as "stale"; only a
// request with no body to fall back on waits, and only until the in-flight
// build finishes or its own context ends. Before this, the mutex was held
// across the build, so every webhook handler, the governor's publish and
// every tracker poll queued behind it in FIFO order — and because each
// publish and webhook re-invalidated the cache, the queue never drained
// (hivecommons/hive#14681: unbounded blocked handlers, connections and
// threads).
func (s *Server) stageTrackerPayload(status *StatusPayload, now time.Time) (body []byte, etag string, generatedAt time.Time, fresh bool) {
	var source string
	body, etag, generatedAt, source = s.stageTrackerPayloadSource(context.Background(), status, now)
	return body, etag, generatedAt, source == stageTrackerSourceFreshName
}

// stageTrackerPayloadSource is stageTrackerPayload reporting where the body
// came from (stageTrackerSource*Name; "" with a nil body when the build
// failed or ctx ended while waiting on an in-flight build).
func (s *Server) stageTrackerPayloadSource(ctx context.Context, status *StatusPayload, now time.Time) (body []byte, etag string, generatedAt time.Time, source string) {
	return s.stageTrackerPayloadFrom(ctx, status, now, true, false)
}

// stageTrackerPayloadFrom is stageTrackerPayloadSource; markServed false
// reads the tracker without counting as a client that asked for it, so an
// in-process reader (the hub activity digest) adds no SSE nudges. preferStale
// serves a stale body at once when no build is in flight and rebuilds in the
// background, so a latency-bound reader is never the synchronous builder
// (hivecommons/hive#17776); with no body at all it still builds in place.
func (s *Server) stageTrackerPayloadFrom(ctx context.Context, status *StatusPayload, now time.Time, markServed, preferStale bool) (body []byte, etag string, generatedAt time.Time, source string) {
	ttl := s.stageTrackerCacheTTL()
	s.stageTrackerCacheMu.Lock()
	if markServed {
		s.stageTrackerServed = true
	}
	c := s.stageTrackerCache
	if len(c.body) > 0 && !c.stale && now.Sub(c.generatedAt) < ttl {
		s.stageTrackerCacheMu.Unlock()
		return c.body, c.etag, c.generatedAt, stageTrackerSourceCacheName
	}
	if inflight := s.stageTrackerBuild; inflight != nil {
		s.stageTrackerCacheMu.Unlock()
		if len(c.body) > 0 {
			return c.body, c.etag, c.generatedAt, stageTrackerSourceStaleName
		}
		select {
		case <-inflight.done:
		case <-ctx.Done():
			return nil, "", now, ""
		}
		s.stageTrackerCacheMu.Lock()
		c = s.stageTrackerCache
		s.stageTrackerCacheMu.Unlock()
		if len(c.body) == 0 {
			return nil, "", now, ""
		}
		return c.body, c.etag, c.generatedAt, stageTrackerSourceCacheName
	}
	inflight := &stageTrackerBuild{done: make(chan struct{})}
	s.stageTrackerBuild = inflight
	gen := s.stageTrackerGen
	s.stageTrackerCacheMu.Unlock()

	if preferStale && len(c.body) > 0 {
		go s.finishStageTrackerBuild(inflight, status, now, ttl, gen)
		return c.body, c.etag, c.generatedAt, stageTrackerSourceStaleName
	}
	built, ok := s.finishStageTrackerBuild(inflight, status, now, ttl, gen)
	if !ok {
		return nil, "", now, ""
	}
	return built.body, built.etag, built.generatedAt, stageTrackerSourceFreshName
}

// finishStageTrackerBuild runs the claimed in-flight build, stores the
// result and releases waiters.
func (s *Server) finishStageTrackerBuild(inflight *stageTrackerBuild, status *StatusPayload, now time.Time, ttl time.Duration, gen uint64) (stageTrackerCache, bool) {
	built, ok := s.encodeStageTracker(status, now, ttl)

	s.stageTrackerCacheMu.Lock()
	if ok {
		// An invalidation that landed during the build means newer status
		// exists; keep serving this body but let the next request rebuild.
		built.stale = s.stageTrackerGen != gen
		s.stageTrackerCache = built
	}
	s.stageTrackerBuild = nil
	close(inflight.done)
	s.stageTrackerCacheMu.Unlock()
	return built, ok
}

// encodeStageTracker builds and encodes the tracker for status. It holds no
// server lock: this is the slow part (one evidence read per PR, on NFS in
// hosted hives).
func (s *Server) encodeStageTracker(status *StatusPayload, now time.Time, ttl time.Duration) (stageTrackerCache, bool) {
	build := s.buildStageTracker
	if s.stageTrackerBuildFn != nil {
		build = s.stageTrackerBuildFn
	}
	resp := build(stageTrackerStatusWithPresence(s, status, now), s.stageStoreOrShared(), now)
	s.stageTrackerEnrichSoftLinks(resp.Items, stageTrackerRepoQualifier(status), now)
	// The page also gets the rows of the previous process that are still
	// current; the readers of the cached items act on them and do not.
	built := resp.Items
	s.stageTrackerShowSavedBoard(&resp)
	// Every row — fresh or restored from the saved board — knows whether its
	// repository is private (hivecommons/hive#28749): the same public set the
	// hub activity digest trusts, so the row's "Report this row" form can
	// leave a private repository's title and text out.
	public := s.publicRepos()
	for i := range resp.Items {
		private := !public.allows(resp.Items[i].Repo)
		resp.Items[i].Private = private
		// The nested entries carry the same flag, and the parent's is the
		// one that governs their text: a linked issue is kept only when it
		// lives in the PR's own repository (stageTrackerPRLinkedIssues
		// drops the rest), and a covering PR that claims the issue from
		// another repository (the claim's PRRepo may differ from Repo,
		// pkg/github/prclaims.go) never brings its content along — its
		// sub-row is built as a bare number and URL, and
		// stageTrackerResolveLinkedPRs fills every content-bearing field
		// from a PR row keyed to the issue's own repository alone. So
		// whatever text a sub-row holds came from the parent's repository,
		// and "Report this row" on it leaves a private repository's text
		// out exactly as the top-level row's does (hivecommons/hive#28749).
		for j := range resp.Items[i].LinkedPRs {
			resp.Items[i].LinkedPRs[j].Private = private
		}
		for j := range resp.Items[i].LinkedIssues {
			resp.Items[i].LinkedIssues[j].Private = private
		}
	}
	s.saveStageTrackerBoard(&resp, now)
	resp.CacheTTLSeconds = int64(ttl / time.Second)
	resp.Settings = s.stageTrackerSettings()
	// The encoded body carries source=cache: that is what every later hit
	// serves verbatim, and what the ETag validates. The building request
	// alone rewrites the marker to fresh on its way out (handleStageTracker).
	resp.Source = stageTrackerSourceCacheName
	// The ETag hashes the body with generated_at zeroed: the timestamp moves
	// on every rebuild, so including it would turn an unchanged tracker into
	// a 200 each time (the client revalidates with this ETag and gets a 304).
	var hashBuf bytes.Buffer
	hashResp := resp
	hashResp.GeneratedAt = time.Time{}
	hashResp.BasePreparation = slices.Clone(resp.BasePreparation)
	for i := range hashResp.BasePreparation {
		hashResp.BasePreparation[i].ObservedAt = time.Time{}
	}
	// Slots is a slice inside each row: cloning the outer slice alone would
	// leave the hash pass zeroing BuiltAt through the shared backing array
	// into the body this request serves, so every slots[].built_at would
	// read as the zero time. Clone each row's Slots too.
	hashResp.MergeTrainStacks = slices.Clone(resp.MergeTrainStacks)
	for i := range hashResp.MergeTrainStacks {
		hashResp.MergeTrainStacks[i].Slots = slices.Clone(resp.MergeTrainStacks[i].Slots)
		for j := range hashResp.MergeTrainStacks[i].Slots {
			hashResp.MergeTrainStacks[i].Slots[j].BuiltAt = time.Time{}
		}
	}
	// The merge train's estimate is recomputed from now on every rebuild
	// (eta_s sums the soaks left and the wait for the next sweep), a
	// soaking head's head_reason carries the same countdown in words and a
	// stalled train's stalled_s grows with the clock — zero them in the
	// hash copy too, or any board carrying a train would still pull the
	// full payload on every rebuild (hivecommons/hive#28840). The served
	// body keeps them; HeadState, Position and the roster still move the
	// ETag when the train really changes. Items and their LinkedPRs are
	// cloned for the same reason as Slots above: MergeTrain is a pointer
	// shared with the served rows.
	hashResp.Items = slices.Clone(resp.Items)
	for i := range hashResp.Items {
		hashResp.Items[i].MergeTrain = mergeTrainCopyForHash(resp.Items[i].MergeTrain)
		hashResp.Items[i].LinkedPRs = slices.Clone(resp.Items[i].LinkedPRs)
		for j := range hashResp.Items[i].LinkedPRs {
			hashResp.Items[i].LinkedPRs[j].MergeTrain = mergeTrainCopyForHash(resp.Items[i].LinkedPRs[j].MergeTrain)
		}
	}
	if err := json.NewEncoder(&hashBuf).Encode(hashResp); err != nil {
		logOverviewEncodeFailure(err)
		return stageTrackerCache{}, false
	}
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(resp); err != nil {
		logOverviewEncodeFailure(err)
		return stageTrackerCache{}, false
	}
	return stageTrackerCache{body: buf.Bytes(), etag: webstatic.ETagFor(hashBuf.Bytes()), generatedAt: now, items: built}, true
}

// mergeTrainCopyForHash returns mt with the fields a rebuild recomputes
// from now zeroed, for the ETag hash only (encodeStageTracker): the
// estimate (eta_s, eta_at, eta_basis), the head reason's countdown words
// and a stalled train's stalled_s. The served body keeps every one of
// them — the SPA counts down from eta_at — so only the hash ignores the
// copies that move with the clock while nothing happened.
func mergeTrainCopyForHash(mt *StageTrackerMergeTrain) *StageTrackerMergeTrain {
	if mt == nil {
		return nil
	}
	cp := *mt
	cp.EtaS = 0
	cp.EtaAt = nil
	cp.EtaBasis = ""
	cp.HeadReason = ""
	cp.StalledS = 0
	return &cp
}

// invalidateStageTrackerCache marks the memoised payload stale.
// UpdateStatusIfFresh calls it on every status publish, and every webhook
// re-read that changed a row calls it too, so tracker freshness follows the
// eval cycle and the webhook stream rather than the cache TTL alone. It only
// flips a flag under the cache mutex — it never waits for a build in
// progress — so callers on the webhook and publish paths return at once. It
// reports whether the tracker has ever been served: only then is an SSE
// nudge worth sending, which also keeps the /api/events stream free of extra
// frames for clients that never asked for the tracker.
func (s *Server) invalidateStageTrackerCache() (served bool) {
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache.stale = true
	s.stageTrackerGen++
	served = s.stageTrackerServed
	s.stageTrackerCacheMu.Unlock()
	s.notifyStageTrackerPublish()
	return served
}

// stageTrackerSSEFrame is the `stage-tracker` event /api/events sends after
// each status publish; the SPA refetches /api/stage-tracker on it instead of
// waiting for its poll. seq is the status sequence the tracker now reflects.
func stageTrackerSSEFrame(seq uint64) string {
	return "event: stage-tracker\ndata: {\"seq\":" + strconv.FormatUint(seq, 10) + "}\n\n"
}

var stageTrackerSourceCache = []byte(`"source":"cache"`)
var stageTrackerSourceFresh = []byte(`"source":"fresh"`)
var stageTrackerSourceStale = []byte(`"source":"stale"`)

// handleStageTracker serves GET /api/stage-tracker from the memoised payload.
func (s *Server) handleStageTracker(w http.ResponseWriter, r *http.Request) {
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	if status == nil {
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "initializing"})
		return
	}
	now := mergedLedgerNow().UTC()
	body, etag, generatedAt, source := s.stageTrackerPayloadSource(r.Context(), status, now)
	if body == nil {
		if r.Context().Err() != nil {
			jsonError(w, "stage tracker build still in progress", http.StatusServiceUnavailable)
			return
		}
		jsonError(w, "stage tracker unavailable", http.StatusInternalServerError)
		return
	}
	remaining := s.stageTrackerCacheTTL() - now.Sub(generatedAt)
	if remaining < 0 || source == stageTrackerSourceStaleName {
		remaining = 0
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age="+strconv.FormatInt(int64(remaining/time.Second), 10))
	w.Header().Set("X-Hive-Stage-Tracker-Source", source)
	w.Header().Set("X-Hive-Stage-Tracker-Generated-At", generatedAt.UTC().Format(time.RFC3339Nano))
	w.Header().Set("Last-Modified", generatedAt.UTC().Format(http.TimeFormat))
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, etag) {
		github.RecordLocalServe(stageTrackerRESTCaller, r.URL.Path, http.StatusNotModified)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	github.RecordLocalServe(stageTrackerRESTCaller, r.URL.Path, http.StatusOK)
	switch source {
	case stageTrackerSourceFreshName:
		body = bytes.Replace(body, stageTrackerSourceCache, stageTrackerSourceFresh, 1)
	case stageTrackerSourceStaleName:
		body = bytes.Replace(body, stageTrackerSourceCache, stageTrackerSourceStale, 1)
	}
	if _, err := w.Write(body); err != nil {
		logOverviewEncodeFailure(err)
	}
}

// stageTrackerParkedOnDecision reports whether a PR row waits at 085 on a
// reviewer's decision, so the popover may quote the question from the
// newest decision-requested verdict on any head (hivecommons/hive#15499).
func stageTrackerParkedOnDecision(it StageTrackerItem) bool {
	if it.Kind != "pr" || (it.Stage != stagelabels.NeedsDecision.Number() && !slices.Contains(it.Modifiers, modNeedsDecision)) {
		return false
	}
	base, _ := stagelabels.HumanApprovedReason(it.Reason)
	lower := strings.ToLower(strings.TrimSpace(base))
	return lower == stageengine.StageReasonVerdictRequiresHuman || lower == stageengine.StageReasonDecisionRequested
}

// stageTrackerSinceUnblock ages an unstaged, no-longer-blocked issue from
// the blocked sweep's lift rather than from creation
// (hivecommons/hive#15779). A row blocked again keeps its own age.
func stageTrackerSinceUnblock(it *StageTrackerItem, rec stagelabels.Record, hasRec bool) {
	if hasRec || rec.UnblockedAt.IsZero() || it.BlockedOnPR != nil || len(it.BlockedOn) > 0 || slices.Contains(it.Modifiers, modBlocked) {
		return
	}
	t := rec.UnblockedAt
	it.StageSince = &t
}

// stageTrackerRelistStaleCI asks for one fresh check-run listing of a head
// whose CI snapshot still claims a check running or queued after
// dashboard.stage_tracker.ci_activity_stale_m (default 10). The cycle's
// listing can outlive the checks it describes — the GraphQL batch skips a
// clean repository, an ETag replays — and nothing else re-reads a head
// whose PR has not changed; promptargs#467 rendered `CI 2/3 · running` for
// eight hours after every check had passed (hivecommons/hive#17508). The
// listing is coalesced and budget-aware; it lands in the webhook CI
// evidence store for the next build.
func (s *Server) stageTrackerRelistStaleCI(pr github.PullRequest, now time.Time) bool {
	if s == nil || s.deps == nil || s.deps.GHClient == nil || pr.HeadSHA == "" {
		return false
	}
	maxAge := s.deps.Config.StageTrackerCIActivityStale()
	if !github.CIActivityStale(pr.CIActivity, now, maxAge) {
		return false
	}
	return s.deps.GHClient.RequestHeadCIRelist(pr.Repo, pr.Number, pr.HeadSHA, pr.BaseRef, maxAge)
}

// stageTrackerApplyIssueChurn rewrites an actionable issue row the
// contributor queue withholds for issue_churn (#7995). Several pull requests
// already merged or closed on it, so a maintainer moves it next, not the
// scanner: they close it, or give it back to agents from the row's own
// decision (hivecommons/hive#25797, #26501). stash is the published card
// stash; nil, before the first publish, changes nothing. It lives in this
// file because only the card's serving files may read the card stash
// (TestOverviewCardSourceGuard).
func stageTrackerApplyIssueChurn(it *StageTrackerItem, stash *cardStash, repoFull string) {
	if it == nil || stash == nil || it.Kind != "issue" || it.Stage != stagelabels.Actionable.Number() {
		return
	}
	if it.OpenChildren > 0 || it.Mirrored || stageTrackerFiledForHelpStuckReason(*it) != "" {
		return
	}
	item, ok := stash.withheld[cardStashKey(repoFull, it.Number)]
	if !ok || item.Reason != contributorAdmissionReasonIssueChurn {
		return
	}
	detail := strings.TrimSpace(item.Detail)
	if detail == "" {
		detail = "Several PRs already merged or closed on it"
	}
	it.issueChurnReason = detail
	it.Caption = detail + " — close it if it is done, or give it back to agents"
	it.Actor = "maintainer"
}
