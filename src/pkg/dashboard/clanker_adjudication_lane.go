package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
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
//     label, which removes the row from the lane for everyone. The work file
//     shows that label only minutes later, so the ruling is also recorded
//     against its head (clanker_adjudication_ruling.go).
//   - Closing: a farm outcome never closes a pull request, at any level.
//     RECOMMEND-CLOSE records the recommendation and its label; closing stays
//     with the in-pod adjudicator at level 6 or a person.
//   - Lifting needs-human: off unless the operator turns it on
//     (hub.clanker_adjudicator_lifts_needs_human). Permitting and granting the
//     role lets a ClankeR work the lane and record verdicts; it does not, by
//     itself, let that ClankeR release a hold a person is waiting behind. With
//     the setting off a REPAIR or DE-ESCALATE is recorded and handed to a
//     maintainer, whose `/hive approve` lifts the hold. With it on the hive
//     lifts only a needs-human it applied itself, never a person's.

// clankerLaneAdjudication is the lane of escalated hive pull requests awaiting
// an adjudicator's verdict.
const clankerLaneAdjudication clankerLaneKind = "adjudication_queue"

// clankerAdjudicatorAgentName is the shipped adjudicator agent's name.
const clankerAdjudicatorAgentName = "adjudicator"

const adjudicationLaneSource = "hive-authored pull requests escalated to needs-human that no adjudicator has ruled on yet (the in-pod adjudicator's own work list)"

// Withheld reasons specific to this lane.
const (
	// withheldReasonInPodAdjudicator: a kick handed the row to the in-pod
	// adjudicator within its hold window. Its label, tag and short phrase are
	// beside the rest of the vocabulary (contribute_withheld.go,
	// contribute_offerability.go).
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

// Why a REPAIR or DE-ESCALATE verdict left needs-human in place. The release
// answer carries the code as needs_human_kept, and the comment says the same
// in words.
const (
	// adjudicationKeptSettingOff: hub.clanker_adjudicator_lifts_needs_human
	// is off, the default.
	adjudicationKeptSettingOff = "setting_off"
	// adjudicationKeptPersonApplied: a person applied the label.
	adjudicationKeptPersonApplied = "person_applied"
	// adjudicationKeptApplierUnknown: who applied the label could not be
	// read, so it is not treated as the hive's own.
	adjudicationKeptApplierUnknown = "applier_unknown"
)

// adjudicationConfirmSetting names the setting in the comment and the answer.
const adjudicationConfirmSetting = "hub.clanker_adjudicator_lifts_needs_human"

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

// adjudicationLaneNotWrittenReason is what the listing and a refused claim say
// between a hive's start and the first eval cycle that writes the work file.
const adjudicationLaneNotWrittenReason = "the hive has not built the adjudication work list since it started: the first eval cycle writes it, and the lane fills on its own then"

// adjudicationLane splits the lane into the rows a farm worker may claim and
// the rows withheld from it, oldest first. A dormant lane is empty. The error
// is scheduler.ErrReviewerLaneNotWritten while the hive has not written the
// work file since it started, which callers answer as an empty lane
// (hivecommons/hive#26530). Any other error is a real failure, logged here so
// that the callers that only count (the demand, the claim sweep) leave a trace
// of it too.
func (s *Server) adjudicationLane(now time.Time) (offerable []scheduler.ReviewerLaneRow, withheld []clankerRoleWorkWithheld, err error) {
	if s.adjudicationLaneDormantReason() != "" {
		return nil, nil, nil
	}
	rows, err := adjudicationRowsFunc()
	if err != nil {
		if !errors.Is(err, scheduler.ErrReviewerLaneNotWritten) && s.logger != nil {
			s.logger.Error("[clanker-lane] adjudication work list unreadable",
				"lane", string(clankerLaneAdjudication), "error", err)
		}
		return nil, nil, err
	}
	offerable, withheld = s.adjudicationLaneSplit(rows, func(repo string, number int) bool {
		return scheduler.ReviewerLaneInPodOffered(repo, number, now)
	})
	return offerable, withheld, nil
}

// adjudicationLaneSplit divides the lane's rows by whether the in-pod
// adjudicator currently has them (inPod), keeping the lane's order.
//
// A pull request known to be closed is left out altogether, and one whose
// listed head already has a verdict is withheld (hivecommons/hive#26540).
func (s *Server) adjudicationLaneSplit(rows []scheduler.ReviewerLaneRow, inPod func(repo string, number int) bool) (offerable []scheduler.ReviewerLaneRow, withheld []clankerRoleWorkWithheld) {
	for _, row := range rows {
		if s.adjudicationPRClosed(row.Repo, row.Number, time.Now()) {
			continue
		}
		if rec, ruled := s.adjudicationRuled(row.Repo, row.Number, row.HeadSHA); ruled {
			withheld = append(withheld, clankerRoleWorkWithheld{
				Repo: row.Repo, Number: row.Number, Title: row.Title,
				Reason:   withheldReasonAdjudicated,
				Filtered: withheldFilteredKey(withheldReasonAdjudicated),
				Short:    withheldShortPhrase(AdmissionWithheldItem{Reason: withheldReasonAdjudicated}),
				Detail:   adjudicationRuledSentence(rec),
			})
			continue
		}
		if inPod(row.Repo, row.Number) {
			withheld = append(withheld, clankerRoleWorkWithheld{
				Repo: row.Repo, Number: row.Number, Title: row.Title,
				Reason:   withheldReasonInPodAdjudicator,
				Filtered: withheldFilteredKey(withheldReasonInPodAdjudicator),
				Short:    withheldShortPhrase(AdmissionWithheldItem{Reason: withheldReasonInPodAdjudicator}),
				Detail:   "the hive's own adjudicator was handed this pull request on its last kick; it is offered here if that adjudicator has not ruled on it within " + scheduler.ReviewerLaneInPodHoldWindow.String(),
			})
			continue
		}
		offerable = append(offerable, row)
	}
	return offerable, withheld
}

// adjudicationLaneItems builds the lane's role-work page. pending is true
// when the page is empty because the work file has not been written yet.
func (s *Server) adjudicationLaneItems(role string, limit int, now time.Time) (items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld, offerableTotal int, pending bool, err error) {
	offerable, withheld, err := s.adjudicationLane(now)
	if errors.Is(err, scheduler.ErrReviewerLaneNotWritten) {
		return []clankerRoleWorkItem{}, []clankerRoleWorkWithheld{}, 0, true, nil
	}
	if err != nil {
		return nil, nil, 0, false, err
	}
	offerable, withheld = s.adjudicationClaimable(offerable, withheld)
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
			item.ClaimedSince = laneClaimWireTime(claim.ClaimedAt)
			item.ClaimExpiresAt = laneClaimWireTime(claim.ExpiresAt)
		}
		items = append(items, item)
	}
	if withheld == nil {
		withheld = []clankerRoleWorkWithheld{}
	}
	return items, withheld, len(offerable), false, nil
}

// adjudicationLaneDemand is the lane's demand: the number of pull requests
// waiting for a farm adjudicator, including those another adjudicator holds
// (a held item still needs the worker that holds it) but not those a fixing
// lane, a relay, the hive's own fixer or a reviewer holds — adjudicationClaimable
// withholds those from the offer. It is the count an autoscaler sizes
// the pool on, and it is what role-work reports as offerable_total.
func (s *Server) adjudicationLaneDemand(now time.Time) int {
	offerable, _, err := s.adjudicationLane(now)
	if err != nil {
		return 0
	}
	offerable, _ = s.adjudicationClaimable(offerable, nil)
	return len(offerable)
}

// claimInAdjudicationLane resolves a claim's item against the lane. known is
// false (with err set) when the work list could not be read, so the gone
// decision never releases a claim on a failed read. A list not written yet is
// known=false with no err: a new claim is refused as not in the lane, and a
// claim that outlived the restart is kept.
func (s *Server) claimInAdjudicationLane(repo string, number int, now time.Time) (canonicalRepo, withheld string, inLane, known bool, err error) {
	offerable, withheldRows, err := s.adjudicationLane(now)
	if errors.Is(err, scheduler.ErrReviewerLaneNotWritten) {
		return "", "", false, false, nil
	}
	if err != nil {
		return "", "", false, false, fmt.Errorf("adjudication work list unreadable: %w", err)
	}
	want := normalizeClankerLaneRepo(repo)
	for _, row := range offerable {
		if row.Number == number && laneRepoMatches(row.Repo, want) {
			return s.canonicalLaneRepo(row.Repo), "", true, true, nil
		}
	}
	for _, row := range withheldRows {
		if row.Number == number && laneRepoMatches(row.Repo, want) {
			return s.canonicalLaneRepo(row.Repo), row.Reason, false, true, nil
		}
	}
	return "", "", false, true, nil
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
// does a farm adjudicator hold repo#number right now. A pull request a farm
// verdict already settled, or one that closed, is left out of the in-pod list
// the same way: that list is read from the same lagging work file.
func (s *Server) adjudicationFarmClaimed(repo string, number int) bool {
	claims := s.clankerLaneClaims()
	if claims == nil {
		return false
	}
	if _, held := claims.liveAdjudicationClaimOn(repo, number); held {
		return true
	}
	if s.adjudicationPRClosed(repo, number, time.Now()) {
		return true
	}
	if _, recorded := claims.ruling(s.canonicalLaneRepo(repo), number); !recorded {
		return false
	}
	_, ruled := s.adjudicationRuled(repo, number, s.adjudicationListedHead(repo, number))
	return ruled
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

// claimRelayReview takes the review claim a relay's review offer needs, and
// refuses it while an adjudicator works the pull request. The check and the
// take are one step under fixerExclusionMu, as in the lane claim handler.
func (s *Server) claimRelayReview(repo string, number int, login string) bool {
	claims := s.clankerLaneClaims()
	if claims == nil {
		return false
	}
	claims.fixerExclusionMu.Lock()
	defer claims.fixerExclusionMu.Unlock()
	if blocker, _ := s.reviewAdjudicationConflict(clankerLaneReviewQueue, repo, number); blocker != nil {
		return false
	}
	_, status, _ := claims.Claim(clankerReviewRole, repo, number, string(clankerLaneReviewQueue), login)
	return status == "claimed"
}

// adjudicationVerdict is one validated verdict ready for delivery.
type adjudicationVerdict struct {
	Outcome      string
	Comment      string
	AddLabels    []string
	RemoveLabels []string
	// NeedsHumanKept is why a REPAIR or DE-ESCALATE left needs-human in
	// place (an adjudicationKept* code); empty when the verdict lifted it or
	// never would have (recommend-close, hand-off).
	NeedsHumanKept string
}

// adjudicationNeedsHumanByHiveFunc replaces the forge read of who applied
// needs-human in tests; nil in production.
var adjudicationNeedsHumanByHiveFunc func(ctx context.Context, repo string, number int) (byHive bool, actor string, err error)

// adjudicationNeedsHumanKept decides whether a REPAIR or DE-ESCALATE from a
// ClankeR adjudicator may lift needs-human on repo#number. It returns "" when
// it may, else the adjudicationKept* code. The setting is read from the live
// config; the forge is asked who applied the label only when the setting is
// on, so the default costs no forge call.
func (s *Server) adjudicationNeedsHumanKept(ctx context.Context, repo string, number int) string {
	cfg := s.laneConfig()
	if cfg == nil || !cfg.HubView().ClankerAdjudicatorLiftsNeedsHuman {
		return adjudicationKeptSettingOff
	}
	read := adjudicationNeedsHumanByHiveFunc
	if read == nil {
		if s.deps == nil || s.deps.GHClient == nil {
			return adjudicationKeptApplierUnknown
		}
		read = s.deps.GHClient.NeedsHumanAppliedByHive
	}
	byHive, actor, err := read(ctx, repo, number)
	switch {
	case err != nil:
		return adjudicationKeptApplierUnknown
	case byHive:
		return ""
	case actor != "":
		return adjudicationKeptPersonApplied
	}
	return adjudicationKeptApplierUnknown
}

// adjudicationKeptSentence is the comment's plain statement of why the hold
// stays, for each adjudicationKept* code.
func adjudicationKeptSentence(kept string) string {
	switch kept {
	case adjudicationKeptPersonApplied:
		return "A person applied needs-human on this pull request, and a ClankeR adjudicator never lifts a person's hold."
	case adjudicationKeptApplierUnknown:
		return "Hive could not read who applied needs-human on this pull request, so it is not treated as Hive's own."
	}
	return "This hive does not let a ClankeR adjudicator lift needs-human (" + adjudicationConfirmSetting + " is off)."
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
//   - repair, de-escalate with needsHumanKept empty: needs-human comes off
//     and reviewer-passed goes on, which returns the pull request to the
//     automated lane. This is the outcome that releases a human gate, and it
//     is reached only with hub.clanker_adjudicator_lifts_needs_human on and a
//     needs-human the hive itself applied (adjudicationNeedsHumanKept).
//   - repair, de-escalate otherwise: the verdict and its evidence are
//     recorded, needs-human stays, and the hand-off label goes on with the
//     maintainer's one step: confirm with `/hive approve`, the existing
//     release for a hand-off (github.releaseHiveNeedsHumanOnPR).
//   - recommend-close: the recommendation label goes on; needs-human stays;
//     nothing is closed.
//   - hand-off: the hand-off label goes on; needs-human stays.
func buildAdjudicationVerdict(holder string, req clankerRoleClaimRequest, needsHumanKept string) (adjudicationVerdict, error) {
	outcome := strings.ToLower(strings.TrimSpace(req.Outcome))
	evidence := strings.TrimSpace(req.Reason)
	if evidence == "" {
		return adjudicationVerdict{}, fmt.Errorf("an adjudication outcome needs its evidence in reason")
	}
	// The evidence is worker-supplied text the hive posts under its own
	// identity, where it is trusted: a smuggled `/hive approve` line matches
	// IsReviewHoldReleaseCommand on any line, and a hidden marker such as
	// <!-- hive:unpark-reply: ... --> is honoured because the hive's own
	// comment author wrote it. Neutralise both, as the external-verdict
	// route does, before the evidence is composed into the comment.
	evidence = github.SanitizeWorkerSuppliedText(evidence)
	by := "\n\nDelivered for ClankeR adjudicator `" + holder + "`."
	switch outcome {
	case adjudicationOutcomeRepair, adjudicationOutcomeDeEscalate:
		if needsHumanKept != "" {
			// The first line is the maintainer's step, as for a hand-off, so
			// the dashboard and the `/hive approve` release read it the same
			// way. It never starts with a command, so it is not one.
			return adjudicationVerdict{
				Outcome: outcome,
				Comment: scheduler.ReviewerHandoffNextStepPrefix + " confirm the adjudicator's " + strings.ToUpper(outcome) +
					" below, then reply /hive approve to return this pull request to the automated lane." +
					"\n\nReviewer adjudication: " + strings.ToUpper(outcome) + " (awaiting a maintainer's confirmation) — evidence: " + evidence +
					"\n\n" + adjudicationKeptSentence(needsHumanKept) +
					" When a trusted merger replies /hive approve, Hive lifts its own needs-human, removes " +
					scheduler.ReviewerHandoffLabel + " and adds " + scheduler.ReviewerPassedLabel + "; a needs-human a person added is removed by hand." + by,
				AddLabels:      []string{scheduler.ReviewerHandoffLabel},
				NeedsHumanKept: needsHumanKept,
			}, nil
		}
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
		// The step leads the comment, so it gets the same neutralisation as
		// the evidence: one line, but a hidden marker or the
		// dashboard-approval suffix must not survive from worker text.
		step = github.SanitizeWorkerSuppliedText(step)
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
	// An empty comment is a verdict whose comment is already posted and whose
	// labels are being finished.
	if v.Comment != "" {
		if err := gh.CreateIssueComment(ctx, repo, number, v.Comment); err != nil {
			return fmt.Errorf("recording the verdict comment: %w", err)
		}
	}
	if len(v.AddLabels) > 0 {
		// The adjudicator has ruled, so the hand-off to it is spent too: a
		// ruling that still leaves the item to a person is the stuck state
		// (hivecommons/hive#27691).
		tried := askpolicy.StepsSpent()
		tried[askpolicy.StepEscalate] = askpolicy.DefaultEscalateLimit
		ctx = github.WithParkIntent(ctx, github.ParkIntent{
			Producer: "adjudication-ruling",
			Facts:    askpolicy.Facts{Kind: askpolicy.KindIssue, WorkerFailed: true},
			Tried:    tried,
		})
		if err := gh.AddLabels(ctx, repo, number, v.AddLabels); err != nil {
			return fmt.Errorf("%w: adding %s: %w", errAdjudicationLabelsFailed, strings.Join(v.AddLabels, ", "), err)
		}
	}
	for _, label := range v.RemoveLabels {
		if err := gh.RemoveLabel(ctx, repo, number, label); err != nil {
			return fmt.Errorf("%w: removing %s: %w", errAdjudicationLabelsFailed, label, err)
		}
	}
	return nil
}

// beginAdjudicationDelivery marks a verdict on one lane item as being
// delivered. alone is false while another release is already delivering one
// for the same item: the claim is freed only after the forge writes, so
// without this two concurrent releases from one holder would both find the
// claim live and both post. done ends the delivery and must run after the
// claim is freed.
func (st *clankerLaneClaimStore) beginAdjudicationDelivery(role, repo string, number int) (done func(), alone bool) {
	key := clankerLaneClaimKey(role, repo, number)
	if _, busy := st.adjudicationDeliveries.LoadOrStore(key, struct{}{}); busy {
		return func() {}, false
	}
	return func() { st.adjudicationDeliveries.Delete(key) }, true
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
	if !held {
		// A worker whose claim lapsed learns that the head is settled, not
		// that it should claim it again.
		if rec, ruled := s.adjudicationRuled(repo, req.Number, s.adjudicationListedHead(repo, req.Number)); ruled {
			s.refuseAdjudicationVerdict(w, r, role, repo, holder, req, adjudicationStatusRuled, withheldReasonAdjudicated, adjudicationRuledSentence(rec))
			return nil, true
		}
	}
	if !held || !strings.EqualFold(claim.Holder, holder) || claim.Source != string(clankerLaneAdjudication) {
		jsonError(w, "an adjudication outcome is accepted only from the worker holding the live adjudication claim on this pull request; claim it first", http.StatusConflict)
		return nil, true
	}
	// The pull request as it is now, before anything is written: a closed one
	// gets no verdict, and a head gets exactly one (hivecommons/hive#26540).
	open, head, err := s.adjudicationPullState(r.Context(), repo, req.Number)
	if err != nil {
		writeWorkerRouteFailure(w, r, http.StatusBadGateway, workerRouteReasonPullRequestUnreadable,
			"the pull request could not be read from the forge, so no verdict was recorded and the claim is kept", err.Error(), 0)
		return nil, true
	}
	if !open {
		s.refuseAdjudicationVerdict(w, r, role, repo, holder, req, clankerLaneStatusItemGone, adjudicationRefusalClosed, adjudicationClosedSentence)
		return nil, true
	}
	if rec, ruled := s.adjudicationRuled(repo, req.Number, head); ruled {
		s.refuseAdjudicationVerdict(w, r, role, repo, holder, req, adjudicationStatusRuled, withheldReasonAdjudicated, adjudicationRuledSentence(rec))
		return nil, true
	}
	// Whether this verdict may lift needs-human is decided here, at delivery,
	// from the live setting: only REPAIR and DE-ESCALATE ever would.
	kept := ""
	switch strings.ToLower(strings.TrimSpace(req.Outcome)) {
	case adjudicationOutcomeRepair, adjudicationOutcomeDeEscalate:
		kept = s.adjudicationNeedsHumanKept(r.Context(), repo, req.Number)
	}
	verdict, err := buildAdjudicationVerdict(holder, req, kept)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return nil, true
	}
	ruling := clankerLaneRuling{HeadSHA: head, ListedHead: s.adjudicationListedHead(repo, req.Number), Outcome: verdict.Outcome, Holder: holder}
	pending, unfinished, resumed := s.pendingAdjudicationVerdict(repo, req.Number, head)
	if resumed {
		// An earlier verdict on this head has its comment on the pull request
		// and lacks its labels. That verdict stands; only the labels are left.
		ruling, verdict = pending, unfinished
	}
	if err := s.deliverAdjudicationVerdict(r.Context(), repo, req.Number, verdict); err != nil {
		if errors.Is(err, errAdjudicationLabelsFailed) {
			s.recordAdjudicationRuling(repo, req.Number, ruling, verdict, true)
		}
		s.logger.Warn("[clanker-lane] adjudication verdict not delivered; claim kept",
			"repo", repo, "number", req.Number, "holder", holder, "outcome", verdict.Outcome, "error", err)
		jsonError(w, "the verdict was not fully recorded, so the claim is kept; when only the labels failed its comment is already on the pull request: "+err.Error(), http.StatusBadGateway)
		return nil, true
	}
	s.recordAdjudicationRuling(repo, req.Number, ruling, verdict, false)
	lifted := false
	for _, label := range verdict.RemoveLabels {
		if label == escalation.NeedsHumanLabel {
			lifted = true
		}
	}
	if lifted {
		s.holdAdjudicatedStall(repo, req.Number, head, time.Now())
	}
	s.logger.Info("[clanker-lane] adjudication verdict delivered",
		"repo", repo, "number", req.Number, "holder", holder, "outcome", verdict.Outcome,
		"needs_human_lifted", lifted, "needs_human_kept", verdict.NeedsHumanKept)
	answer := map[string]any{
		"outcome":            verdict.Outcome,
		"labels_added":       verdict.AddLabels,
		"labels_removed":     verdict.RemoveLabels,
		"closed":             false,
		"needs_human_lifted": lifted,
		"head_sha":           head,
	}
	if resumed {
		answer["finished_earlier_verdict"] = true
	}
	if verdict.NeedsHumanKept != "" {
		// Why the hold stayed, and what lifts it: a maintainer's
		// `/hive approve`, or the setting for the next verdict.
		answer["needs_human_kept"] = verdict.NeedsHumanKept
		answer["awaiting"] = "maintainer_confirmation"
		answer["setting"] = adjudicationConfirmSetting
	}
	return map[string]any{"adjudication": answer}, false
}
