package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/writeback"
)

// The adjudication lane for ClankeR farm workers (hivecommons/hive#26216).
//
// The in-pod adjudicator works the hive-authored pull requests the hive
// escalated to needs-human, one verdict each: REPAIR, DE-ESCALATE,
// RECOMMEND-CLOSE or HAND-OFF (pkg/policies/defaults/reviewer-lane.md). A
// ClankeR holding the adjudicator role used to resolve to the review queue
// instead, because the agent's role is "reviewer": it ran review turns beside
// the reviewer pool and could claim heads reviewers held. This file gives the
// role its own lane over the same rows the in-pod adjudicator reads
// (scheduler.ReviewerLaneRows), with the same level gate, and a delivery
// route for the verdict.
//
// Choices a farm forces, stated once:
//
//   - Level gate: kept as is. Below scheduler.ReviewerLaneMinACMMLevel the
//     lane lists nothing, refuses claims and refuses outcomes.
//   - Per-kick cap: the in-pod cap (three rows per kick) bounds one agent's
//     turn. A farm worker holds ONE claim and delivers ONE verdict per turn,
//     so its bound is the claim itself; the pool's size is the grant's
//     max_runners. The cap is not applied to the farm listing.
//   - One pass per pull request: unchanged. A delivered verdict adds its
//     label, which removes the row from the lane for everyone.
//   - Closing: a farm outcome never closes a pull request, at any level.
//     RECOMMEND-CLOSE records the recommendation and its label; closing stays
//     with the in-pod adjudicator at level 6 or a person.

// clankerLaneAdjudication is the lane of escalated hive pull requests awaiting
// an adjudicator's verdict.
const clankerLaneAdjudication clankerLaneKind = "adjudication_queue"

// clankerAdjudicatorAgentName is the shipped adjudicator agent's name.
const clankerAdjudicatorAgentName = "adjudicator"

const adjudicationLaneSource = "hive-authored pull requests escalated to needs-human that no adjudicator has ruled on yet (the in-pod adjudicator's own work list)"

// Withheld reasons specific to this lane.
const (
	// withheldReasonInPodAdjudicator: a kick handed the row to the in-pod
	// adjudicator within its hold window.
	withheldReasonInPodAdjudicator = "in_pod_adjudicator"
)

// The four verdicts of the adjudication contract, as release outcomes.
const (
	adjudicationOutcomeRepair         = "repair"
	adjudicationOutcomeDeEscalate     = "de-escalate"
	adjudicationOutcomeRecommendClose = "recommend-close"
	adjudicationOutcomeHandOff        = "hand-off"
)

// adjudicationDeliveryTimeout bounds the forge writes of one verdict.
const adjudicationDeliveryTimeout = 30 * time.Second

// agentAdjudicates reports whether the configured agent name works the
// adjudication lane: the shipped adjudicator by name, or any agent whose role
// is the scheduler's reviewer (adjudication) role and whose queue effect is
// `resolves`. The second arm is what lets a renamed or user-added adjudicator
// get the lane; an agent that merely carries the reviewer role with the
// default `gates` effect (the review swarm's reviewer) keeps the review queue.
func agentAdjudicates(cfg *config.Config, name string, agent config.AgentConfig) bool {
	if normalizeAgentRole(name) == clankerAdjudicatorAgentName {
		return true
	}
	return normalizeAgentRole(agent.Role) == scheduler.RoleReviewer &&
		cfg.AgentQueueEffect(name) == config.QueueEffectResolves
}

// adjudicationLaneDormantReason is non-empty while the hive's level keeps the
// lane dormant.
func (s *Server) adjudicationLaneDormantReason() string {
	// A hive with no config has no level to speak of: dormant, like level 1.
	level := 1
	if cfg := s.laneConfig(); cfg != nil {
		level = detectACMMLevel(cfg)
	}
	if level >= scheduler.ReviewerLaneMinACMMLevel {
		return ""
	}
	return fmt.Sprintf("the adjudication lane is dormant: this hive runs at ACMM level %d and the lane requires level %d or above, so the needs-human queue belongs to people",
		level, scheduler.ReviewerLaneMinACMMLevel)
}

// adjudicationRowsFunc reads the lane's rows; a test seam over the scheduler's
// work file.
var adjudicationRowsFunc = scheduler.ReviewerLaneRows

// adjudicationLane splits the lane into the rows a farm worker may claim and
// the rows withheld from it, oldest first. ok is false when the work file
// cannot be read. A dormant lane is empty.
func (s *Server) adjudicationLane(now time.Time) (offerable []scheduler.ReviewerLaneRow, withheld []clankerRoleWorkWithheld, ok bool) {
	if s.adjudicationLaneDormantReason() != "" {
		return nil, nil, true
	}
	rows, ok := adjudicationRowsFunc()
	if !ok {
		return nil, nil, false
	}
	return s.adjudicationLaneSplit(rows, func(repo string, number int) bool {
		return scheduler.ReviewerLaneInPodOffered(repo, number, now)
	})
}

// adjudicationLaneSplit divides the lane's rows by whether the in-pod
// adjudicator currently has them (inPod), keeping the lane's order.
func (s *Server) adjudicationLaneSplit(rows []scheduler.ReviewerLaneRow, inPod func(repo string, number int) bool) (offerable []scheduler.ReviewerLaneRow, withheld []clankerRoleWorkWithheld, ok bool) {
	for _, row := range rows {
		if inPod(row.Repo, row.Number) {
			withheld = append(withheld, clankerRoleWorkWithheld{
				Repo: row.Repo, Number: row.Number, Title: row.Title,
				Reason: withheldReasonInPodAdjudicator,
				Short:  "in-pod adjudicator",
				Detail: "the hive's own adjudicator was handed this pull request on its last kick; it is offered here if that adjudicator has not ruled on it within " + scheduler.ReviewerLaneInPodHoldWindow.String(),
			})
			continue
		}
		offerable = append(offerable, row)
	}
	return offerable, withheld, true
}

// adjudicationLaneItems builds the lane's role-work page.
func (s *Server) adjudicationLaneItems(role string, limit int, now time.Time) (items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld, offerableTotal int, ok bool) {
	offerable, withheld, ok := s.adjudicationLane(now)
	if !ok {
		return nil, nil, 0, false
	}
	claimRecords := s.clankerLaneClaims().claimRecords(role)
	items = []clankerRoleWorkItem{}
	for _, row := range offerable {
		if limit > 0 && len(items) >= limit {
			break
		}
		repo := s.canonicalLaneRepo(row.Repo)
		item := clankerRoleWorkItem{
			Source:        string(clankerLaneAdjudication),
			Role:          role,
			Repo:          repo,
			Number:        row.Number,
			Title:         row.Title,
			Labels:        row.Labels,
			FailingChecks: row.FailingChecks,
			CIState:       row.CIStatus,
			ClaimKey:      clankerLaneClaimKey(role, repo, row.Number),
		}
		if claim, held := claimRecords[item.ClaimKey]; held {
			item.ClaimedBy = claim.Holder
			item.ClaimExpiresAt = claim.ExpiresAt
		}
		items = append(items, item)
	}
	if withheld == nil {
		withheld = []clankerRoleWorkWithheld{}
	}
	return items, withheld, len(offerable), true
}

// adjudicationLaneDemand is the lane's demand: the number of pull requests a
// farm adjudicator may claim right now. It is the count an autoscaler sizes
// the pool on, and it is what role-work reports as offerable_total.
func (s *Server) adjudicationLaneDemand(now time.Time) int {
	offerable, _, ok := s.adjudicationLane(now)
	if !ok {
		return 0
	}
	return len(offerable)
}

// claimInAdjudicationLane resolves a claim's item against the lane.
func (s *Server) claimInAdjudicationLane(repo string, number int, now time.Time) (canonicalRepo, withheld string, inLane bool, err error) {
	offerable, withheldRows, ok := s.adjudicationLane(now)
	if !ok {
		return "", "", false, fmt.Errorf("the adjudication work list could not be read")
	}
	want := normalizeClankerLaneRepo(repo)
	for _, row := range offerable {
		if row.Number == number && laneRepoMatches(row.Repo, want) {
			return s.canonicalLaneRepo(row.Repo), "", true, nil
		}
	}
	for _, row := range withheldRows {
		if row.Number == number && laneRepoMatches(row.Repo, want) {
			return s.canonicalLaneRepo(row.Repo), row.Reason, false, nil
		}
	}
	return "", "", false, nil
}

// liveAdjudicationClaimOn returns the live adjudication-lane claim on
// repo#number, whichever role name holds it.
func (st *clankerLaneClaimStore) liveAdjudicationClaimOn(repo string, number int) (clankerLaneClaim, bool) {
	var adjudicating []clankerLaneClaim
	for _, claim := range st.liveFixClaims() {
		if claim.Source == string(clankerLaneAdjudication) {
			adjudicating = append(adjudicating, claim)
		}
	}
	return laneFixClaimOn(adjudicating, repo, number)
}

// adjudicationFarmClaimed is the predicate the scheduler's in-pod lane asks:
// does a farm adjudicator hold repo#number right now.
func (s *Server) adjudicationFarmClaimed(repo string, number int) bool {
	claims := s.clankerLaneClaims()
	if claims == nil {
		return false
	}
	_, held := claims.liveAdjudicationClaimOn(repo, number)
	return held
}

// reviewAdjudicationConflict enforces that a pull request is never under
// review by a reviewer worker and under adjudication at the same time. For a
// review-queue claim it returns the adjudication claim in the way; for an
// adjudication claim, a live review claim. The caller holds
// fixerExclusionMu, so two such claims cannot pass each other.
func (s *Server) reviewAdjudicationConflict(kind clankerLaneKind, repo string, number int) (*clankerLaneClaim, string) {
	claims := s.clankerLaneClaims()
	switch kind {
	case clankerLaneReviewQueue:
		if claim, held := claims.liveAdjudicationClaimOn(repo, number); held {
			return &claim, "an adjudicator is working this pull request: held by " + claim.Holder + " until " + claim.ExpiresAt.UTC().Format(time.RFC3339)
		}
	case clankerLaneAdjudication:
		if reviews := claims.liveReviewClaims(repo, number); len(reviews) > 0 {
			claim := reviews[0]
			return &claim, "a reviewer is reviewing this pull request: held by " + claim.Holder + " until " + claim.ExpiresAt.UTC().Format(time.RFC3339)
		}
	}
	return nil, ""
}

// adjudicationVerdict is one validated verdict ready for delivery.
type adjudicationVerdict struct {
	Outcome      string
	Comment      string
	AddLabels    []string
	RemoveLabels []string
}

// isAdjudicationOutcome reports whether outcome is one of the four verdicts.
func isAdjudicationOutcome(outcome string) bool {
	switch strings.ToLower(strings.TrimSpace(outcome)) {
	case adjudicationOutcomeRepair, adjudicationOutcomeDeEscalate, adjudicationOutcomeRecommendClose, adjudicationOutcomeHandOff:
		return true
	}
	return false
}

// buildAdjudicationVerdict turns a release request into the comment and the
// label changes the contract prescribes for its outcome. Evidence is always
// required; HAND-OFF also needs the one concrete step for the maintainer.
//
//   - repair, de-escalate: needs-human comes off and reviewer-passed goes on,
//     which returns the pull request to the automated lane. This is the
//     outcome that releases a human gate.
//   - recommend-close: the recommendation label goes on; needs-human stays;
//     nothing is closed.
//   - hand-off: the hand-off label goes on; needs-human stays.
func buildAdjudicationVerdict(holder string, req clankerRoleClaimRequest) (adjudicationVerdict, error) {
	outcome := strings.ToLower(strings.TrimSpace(req.Outcome))
	evidence := strings.TrimSpace(req.Reason)
	if evidence == "" {
		return adjudicationVerdict{}, fmt.Errorf("an adjudication outcome needs its evidence in reason")
	}
	by := "\n\nDelivered for ClankeR adjudicator `" + holder + "`."
	switch outcome {
	case adjudicationOutcomeRepair, adjudicationOutcomeDeEscalate:
		return adjudicationVerdict{
			Outcome:      outcome,
			Comment:      "Reviewer adjudication: " + strings.ToUpper(outcome) + " — evidence: " + evidence + by,
			AddLabels:    []string{scheduler.ReviewerPassedLabel},
			RemoveLabels: []string{escalation.NeedsHumanLabel},
		}, nil
	case adjudicationOutcomeRecommendClose:
		return adjudicationVerdict{
			Outcome:   outcome,
			Comment:   "[reviewer] recommend close: " + evidence + by,
			AddLabels: []string{scheduler.ReviewerRecommendCloseLabel},
		}, nil
	case adjudicationOutcomeHandOff:
		step := strings.TrimSpace(req.NextStep)
		if step == "" || strings.ContainsAny(step, "\r\n") {
			return adjudicationVerdict{}, fmt.Errorf("a hand-off needs next_step: one line naming the single action a maintainer must take")
		}
		return adjudicationVerdict{
			Outcome: outcome,
			Comment: scheduler.ReviewerHandoffNextStepPrefix + " " + step +
				"\n\nReviewer adjudication: HAND-OFF — evidence: " + evidence +
				"\n\nWhen the step is done, a trusted merger replies /hive approve: Hive lifts its own needs-human, removes " +
				scheduler.ReviewerHandoffLabel + " and adds " + scheduler.ReviewerPassedLabel + "; a needs-human a person added is removed by hand." + by,
			AddLabels: []string{scheduler.ReviewerHandoffLabel},
		}, nil
	}
	return adjudicationVerdict{}, fmt.Errorf("unknown adjudication outcome %q: use %s, %s, %s or %s", req.Outcome,
		adjudicationOutcomeRepair, adjudicationOutcomeDeEscalate, adjudicationOutcomeRecommendClose, adjudicationOutcomeHandOff)
}

// adjudicationDeliverFunc replaces the forge writes of an adjudication
// verdict in tests; nil in production.
var adjudicationDeliverFunc func(ctx context.Context, repo string, number int, v adjudicationVerdict) error

// deliverAdjudicationVerdict writes the verdict to the pull request with the
// hive's own identity: the comment first (the audit record), then the labels.
// A failed comment leaves the labels untouched, so a verdict is never visible
// to the hive without its record; the contract's rule.
func (s *Server) deliverAdjudicationVerdict(ctx context.Context, repo string, number int, v adjudicationVerdict) error {
	if adjudicationDeliverFunc != nil {
		return adjudicationDeliverFunc(ctx, repo, number, v)
	}
	if s == nil || s.deps == nil || s.deps.GHClient == nil {
		return fmt.Errorf("the hive has no forge client to record the verdict with")
	}
	ctx, cancel := context.WithTimeout(ctx, adjudicationDeliveryTimeout)
	defer cancel()
	gh := s.deps.GHClient
	// The write-back gate decides whether the hive may write to this pull
	// request at all (the repository's write-back mode). One decision covers
	// the verdict: its comment and its labels are one record.
	item, err := gh.WritebackItemForNumber(ctx, repo, number)
	if err != nil {
		return fmt.Errorf("reading the pull request for the write-back gate: %w", err)
	}
	if d := gh.WritebackAllowed(repo, item, writeback.KindVerdictLabel, "adjudication verdict: "+v.Outcome); !d.Allowed {
		return fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Detail)
	}
	if err := gh.CreateIssueComment(ctx, repo, number, v.Comment); err != nil {
		return fmt.Errorf("recording the verdict comment: %w", err)
	}
	if len(v.AddLabels) > 0 {
		if err := gh.AddLabels(ctx, repo, number, v.AddLabels); err != nil {
			return fmt.Errorf("adding %s: %w", strings.Join(v.AddLabels, ", "), err)
		}
	}
	for _, label := range v.RemoveLabels {
		if err := gh.RemoveLabel(ctx, repo, number, label); err != nil {
			return fmt.Errorf("removing %s: %w", label, err)
		}
	}
	return nil
}

// deliverAdjudicationOnRelease handles a release that carries an adjudication
// outcome. It runs BEFORE the claim is released: the caller must hold the
// live claim, the lane must be awake, and the verdict must be recorded on the
// forge. It reports handled=true when it has written the response (a refusal
// or a delivery failure), in which case the claim is kept so the worker can
// retry; on success the release proceeds and extra carries what was done.
func (s *Server) deliverAdjudicationOnRelease(w http.ResponseWriter, r *http.Request, role, repo, holder string, req clankerRoleClaimRequest) (extra map[string]any, handled bool) {
	if dormant := s.adjudicationLaneDormantReason(); dormant != "" {
		jsonError(w, dormant, http.StatusConflict)
		return nil, true
	}
	claim, held := s.clankerLaneClaims().liveClaim(role, repo, req.Number)
	if !held || !strings.EqualFold(claim.Holder, holder) || claim.Source != string(clankerLaneAdjudication) {
		jsonError(w, "an adjudication outcome is accepted only from the worker holding the live adjudication claim on this pull request; claim it first", http.StatusConflict)
		return nil, true
	}
	verdict, err := buildAdjudicationVerdict(holder, req)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return nil, true
	}
	if err := s.deliverAdjudicationVerdict(r.Context(), repo, req.Number, verdict); err != nil {
		s.logger.Warn("[clanker-lane] adjudication verdict not delivered; claim kept",
			"repo", repo, "number", req.Number, "holder", holder, "outcome", verdict.Outcome, "error", err)
		jsonError(w, "the verdict was not recorded, so the claim is kept and the pull request is unchanged as far as this hive knows: "+err.Error(), http.StatusBadGateway)
		return nil, true
	}
	s.logger.Info("[clanker-lane] adjudication verdict delivered",
		"repo", repo, "number", req.Number, "holder", holder, "outcome", verdict.Outcome)
	return map[string]any{
		"adjudication": map[string]any{
			"outcome":        verdict.Outcome,
			"labels_added":   verdict.AddLabels,
			"labels_removed": verdict.RemoveLabels,
			"closed":         false,
		},
	}, false
}
