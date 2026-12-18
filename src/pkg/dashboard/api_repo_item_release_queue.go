package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Operator "Release to the fix queue" (hivecommons/hive#25040): the
// alternative to a forced takeover the operator asked for from the adopt-gate
// work. An item parked on a dead or claimed lane offered exactly one way
// forward, Adopt (hive takes it over); this action lets it go unclaimed
// instead, so any relay, hive lane or person may pick it up.
//
// It rides POST /api/repos/{o}/{r}/items/{n}/decision:
//
//	{"decision":"release-queue","type":"pr"}
//
// and does the opposite of the adopt family's booking: the adoption request
// (the `adoption/supersede` label and the stage record's forced mark) is
// cleared, a standing reroute is cancelled, and the PR is enqueued on the
// global fix queue as a holder-less item (contribute_reroute.go), which the
// scheduler may hand to any lane. The author keeps the PR and their commits:
// the taking lane pushes to the branch when it can, else opens a replacement
// PR carrying them, the same carrying rule a reroute teaches. It is offered
// on the same surfaces as Adopt, under the same eligibility gate
// (stageTrackerAdoptOfferHeld), so the two are never both hidden or both
// shown on a row where neither applies.

const (
	// repoItemDecisionReleaseQueue is the decision verb.
	repoItemDecisionReleaseQueue = "release-queue"
	// auditRepoItemDecisionReleaseQueue is the release's audit action.
	auditRepoItemDecisionReleaseQueue = "repo_item_decision_release_queue"
	// repoItemReleaseQueueMarker opens the attributed note a release leaves
	// on the PR.
	repoItemReleaseQueueMarker = "<!-- hive:released-to-queue"
)

// handleRepoItemReleaseQueue is {"decision":"release-queue"}.
func (s *Server) handleRepoItemReleaseQueue(ctx context.Context, w http.ResponseWriter, repoFull string, number int, user, comment string) {
	if s.contributeHub == nil {
		jsonError(w, "the fix queue is not available on this hive", http.StatusConflict)
		return
	}
	gh := s.deps.GHClient
	facts, err := s.repoItemPRFacts(ctx, repoFull, number)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	if gh.IsHiveAuthorLogin(facts.Author) {
		jsonError(w, "this PR is the hive's own; its own lanes carry it, so there is nothing to release to the queue", http.StatusBadRequest)
		return
	}
	store := s.stageStoreOrShared()
	key := stagelabels.Key(repoFull, number)
	rec := ensureStageRecord(store, key)
	if rec.AdoptedBy > 0 && (facts.HeadSHA == "" || rec.Adopted(facts.HeadSHA) || rec.AdoptedInPlace()) {
		jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionReleaseQueue, Status: "already-adopted",
			Result: &RowActionResult{Target: rowActionTarget(repoFull, "pr", number), Action: rowActionNoop,
				Outcome: fmt.Sprintf("No change: already adopted → #%d (hive's copy).", rec.AdoptedBy), Next: "The hive's own lanes carry it; release the copy's work there instead."}})
		return
	}
	now := time.Now()
	numStr := strconv.Itoa(number)
	// The adoption request goes: the label the engine consumes on its next
	// pass, and a queued Adopt now's forced mark with it. Without this the
	// engine would take the head over after the item was already handed to
	// the queue.
	labelCleared := false
	if slices.Contains(facts.Labels, delegatedecision.LabelAdoptSupersede) {
		if err := gh.RemoveLabel(ctx, repoFull, number, delegatedecision.LabelAdoptSupersede); err != nil { // writeback:solicited operator pressed Release to the fix queue on this row
			jsonError(w, "removing the adoption request label: "+err.Error(), http.StatusBadGateway)
			return
		}
		labelCleared = true
	}
	forcedCleared := false
	if _, forced := rec.AdoptionForced(); forced {
		store.ClearAdoptionForced(key)
		forcedCleared = true
	}
	// A standing reroute is cancelled: its queued copy leaves with the
	// enqueue below, and its pickup timer finds nothing to fall back from.
	rerouteCleared := false
	if to := rec.Rerouted(facts.HeadSHA); to != "" {
		s.contributeHub.CancelReroute(to, repoFull, number)
		store.ClearReroute(key, false, now)
		rerouteCleared = true
	}
	reason, check := rerouteReason(rec, comment)
	if err := gh.CreateIssueComment(ctx, repoFull, number, renderRepoItemReleaseQueueComment(facts.Author, user, comment)); err != nil { // writeback:solicited operator pressed Release to the fix queue on this row
		jsonError(w, "posting release note: "+err.Error(), http.StatusBadGateway)
		return
	}
	// The holder-less enqueue: whatever claim any lane held on the PR goes,
	// and the fresh item addresses nobody.
	s.contributeHub.ReleaseToQueue(RerouteRequest{
		Repo: repoFull, Number: number, HeadSHA: facts.HeadSHA, Title: facts.Title, URL: facts.URL, OpenedAt: facts.OpenedAt,
		Author: facts.Author, By: user, Reason: reason, Check: check,
		HumanChangesRequested: strings.Contains(rec.Reason, "changes_requested") || strings.Contains(rec.Reason, "changes-requested"),
	})
	s.audit.LogRecord(user, auditRepoItemDecisionReleaseQueue, auditDetail("repo", repoFull, "number", numStr, "type", "pr", "author", facts.Author, "label_cleared", strconv.FormatBool(labelCleared), "forced_cleared", strconv.FormatBool(forcedCleared), "reroute_cleared", strconv.FormatBool(rerouteCleared)), "", repoFull, number)
	result := repoItemDecisionResult(repoFull, number, "pr", repoItemDecisionReleaseQueue, comment, "", "", nil)
	if labelCleared {
		result.Posted = append(result.Posted, "`"+delegatedecision.LabelAdoptSupersede+"` label removed")
	}
	if forcedCleared {
		result.Posted = append(result.Posted, "queued Adopt now cleared")
	}
	if rerouteCleared {
		result.Posted = append(result.Posted, "pending reroute cancelled")
	}
	jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionReleaseQueue, Status: "released-to-queue",
		Result: result})
}

// renderRepoItemReleaseQueueComment is the attributed note a release leaves
// on the PR before the queue hands the follow-up work to whoever is free.
func renderRepoItemReleaseQueueComment(author, user, comment string) string {
	by := "an operator"
	if strings.TrimSpace(user) != "" {
		by = "@" + strings.TrimSpace(user)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s by=%s -->\n@%s: %s has released the follow-up work on this pull request to the hive's unclaimed fix queue rather than have the hive take it over: any relay, hive lane or person may pick it up.", repoItemReleaseQueueMarker, user, author, by)
	fmt.Fprintf(&b, " The PR stays yours, and so do your commits: whoever takes it pushes to this branch if they can (same-repo head, or maintainer_can_modify), else opens a replacement PR that carries them unchanged and supersedes this one.")
	fmt.Fprintf(&b, " Push a new head yourself at any time and the queue yields the work back to you.")
	if c := strings.TrimSpace(comment); c != "" {
		fmt.Fprintf(&b, "\n\n> %s", strings.ReplaceAll(c, "\n", "\n> "))
	}
	return b.String()
}
