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
// shown on a row where neither applies; the handler re-checks the gate's
// in-flight leg server-side, so a row rendered before a dispatch started, a
// second operator or a direct POST cannot recall mid-run work.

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
	// The offering gate's in-flight leg, re-checked server-side: the row's
	// surfaces hold the release while a lane holds the rework, but the
	// handler must not take a stale row's word for it. A dispatch already
	// in flight keeps its claim — recalling mid-run work would hand the
	// same PR to a second lane.
	if s.contributeHub.FixInFlight(repoFull, number) {
		jsonError(w, "its lane holds the rework (a fix dispatch is in flight on it): nothing may take it over mid-work", http.StatusConflict)
		return
	}
	reason, check := rerouteReason(rec, comment)
	// The note goes before anything is cleared: the clears below are not
	// undoable, and a failed post must leave every claim standing so a
	// retried click starts from the state it saw.
	if err := gh.CreateIssueComment(ctx, repoFull, number, renderRepoItemReleaseQueueComment(facts.Author, user, comment)); err != nil { // writeback:solicited operator pressed Release to the fix queue on this row
		jsonError(w, "posting release note: "+err.Error(), http.StatusBadGateway)
		return
	}
	cleared, err := s.releaseQueueClearClaims(ctx, store, key, repoFull, number, facts, rec, time.Now())
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	// A person released it: a worker's earlier "nothing to push" on this head
	// must not keep the queue from offering it (hivecommons/hive#26488).
	s.liftNoWorkForRelease(repoFull, number)
	// The holder-less enqueue: whatever claim any lane held on the PR goes,
	// and the fresh item addresses nobody.
	s.contributeHub.ReleaseToQueue(RerouteRequest{
		Repo: repoFull, Number: number, HeadSHA: facts.HeadSHA, Title: facts.Title, URL: facts.URL, OpenedAt: facts.OpenedAt,
		Author: facts.Author, By: user, Reason: reason, Check: check,
		HumanChangesRequested: reasonNamesChangesRequested(rec.Reason),
	})
	s.audit.LogRecord(user, auditRepoItemDecisionReleaseQueue, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "type", "pr", "author", facts.Author, "label_cleared", strconv.FormatBool(cleared.label), "forced_cleared", strconv.FormatBool(cleared.forced), "reroute_cleared", strconv.FormatBool(cleared.reroute)), "", repoFull, number)
	result := repoItemDecisionResult(repoFull, number, "pr", repoItemDecisionReleaseQueue, comment, "", "", nil)
	result.Posted = append(result.Posted, cleared.posted()...)
	jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionReleaseQueue, Status: "released-to-queue",
		Result: result})
}

// repoItemReleaseQueueClears is what a release tore down: which of the adopt
// family's bookings were standing, for the audit line and the result's
// posted list.
type repoItemReleaseQueueClears struct {
	label, forced, reroute bool
}

func (c repoItemReleaseQueueClears) posted() []string {
	var out []string
	if c.label {
		out = append(out, "`"+delegatedecision.LabelAdoptSupersede+"` label removed")
	}
	if c.forced {
		out = append(out, "queued Adopt now cleared")
	}
	if c.reroute {
		out = append(out, "pending reroute cancelled")
	}
	return out
}

// releaseQueueClearClaims tears down the adopt family's booking so the
// engine cannot take the head over after the item was handed to the queue:
// the `adoption/supersede` label the engine consumes on its next pass, a
// queued Adopt now's forced mark, and a standing reroute (its queued copy
// leaves with the caller's enqueue, and its pickup timer finds nothing to
// fall back from). It runs only after the release note has landed, so a
// GitHub failure here leaves a retryable state rather than a limbo.
func (s *Server) releaseQueueClearClaims(ctx context.Context, store *stagelabels.Store, key, repoFull string, number int, facts repoItemPRFacts, rec stagelabels.Record, now time.Time) (repoItemReleaseQueueClears, error) {
	var out repoItemReleaseQueueClears
	// The adoption request goes first: the label the engine consumes on its
	// next pass, and a queued Adopt now's forced mark with it. Without this
	// the engine would take the head over after the item was already handed
	// to the queue.
	if slices.Contains(facts.Labels, delegatedecision.LabelAdoptSupersede) {
		if err := s.deps.GHClient.RemoveLabel(ctx, repoFull, number, delegatedecision.LabelAdoptSupersede); err != nil { // writeback:solicited operator pressed Release to the fix queue on this row
			return out, fmt.Errorf("removing the adoption request label: %w", err)
		}
		out.label = true
	}
	if _, forced := rec.AdoptionForced(); forced {
		store.ClearAdoptionForced(key)
		out.forced = true
	}
	// The release answers a maintainer_policy: ask question: its clock must
	// not take the head over from the queue (hivecommons/hive#27329).
	store.AnswerAdoptionAsk(key)
	// A standing reroute is cancelled: its queued copy leaves with the
	// caller's enqueue, and its pickup timer finds nothing to fall back
	// from.
	if to := rec.Rerouted(facts.HeadSHA); to != "" {
		s.contributeHub.CancelReroute(to, repoFull, number)
		store.ClearReroute(key, false, now)
		out.reroute = true
	}
	return out, nil
}

// renderRepoItemReleaseQueueComment is the attributed note a release leaves
// on the PR before the queue hands the follow-up work to whoever is free.
func renderRepoItemReleaseQueueComment(author, user, comment string) string {
	who := strings.TrimSpace(user)
	by := "an operator"
	marker := repoItemReleaseQueueMarker
	if who != "" {
		marker += " by=" + who
		by = "@" + who
	}
	var b strings.Builder
	b.WriteString(marker + " -->\n")
	fmt.Fprintf(&b, "@%s: %s has released the follow-up work on this pull request to the hive's unclaimed fix queue rather than have the hive take it over: any relay, hive lane or person may pick it up.", author, by)
	b.WriteString(" The PR stays yours, and so do your commits: whoever takes it pushes to this branch if they can (same-repo head, or maintainer_can_modify), else opens a replacement PR that carries them unchanged and supersedes this one.")
	b.WriteString(" Push a new head yourself at any time and the queue yields the work back to you.")
	if c := strings.TrimSpace(comment); c != "" {
		fmt.Fprintf(&b, "\n\n> %s", strings.ReplaceAll(c, "\n", "\n> "))
	}
	return b.String()
}
