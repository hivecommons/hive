package dashboard

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// The hive's own adjudicator's half of the recommendation record
// (hivecommons/hive#28818).
//
// The worker route (clanker_adjudication_recommendation.go) takes a
// recommendation only from an external worker with a verified login. The
// in-pod adjudicator has none, so without this file a hive with no external
// adjudicator would get no recommendations at all. Its recommendations arrive
// the way its reviews do: a request file in the review-request drop box
// (hive-review --recommendation-file, pkg/github/review_request_recommendation.go),
// whose owning UID is its identity. The relay installed here runs the SAME
// fact check and the SAME store the worker route uses
// (adjudicationRecordRecommendation); there is no second path.
//
// The kick side is here too: the scheduler's seam
// (scheduler.SetReviewerLaneYourTurn) is fed from the same board build
// observeYourTurn serves, minus the items a farm worker holds a claim on, so
// an item is given to one adjudicator at a time wherever it runs.

// registerInPodAdjudicator wires the in-pod adjudicator's two halves into the
// processes that serve them: the github client's recommendation relay and the
// scheduler's your-turn seam. Called from registerContributeRoutes, where the
// dashboard's routes and seams are installed, and again from
// UpdateGitHubClient, so a client adopted after an App credential rebuild
// keeps the relay; the seam setters re-install the same bound methods, so the
// second call is idempotent.
func (s *Server) registerInPodAdjudicator() {
	if s.deps != nil && s.deps.GHClient != nil {
		s.deps.GHClient.SetRecommendationRelay(s.recordInPodRecommendation)
	}
	scheduler.SetReviewerLaneYourTurn(s.inPodYourTurnItems)
	scheduler.SetReviewerLaneYourTurnHandOut(s.noteInPodYourTurnHandOut)
	// The self-tuning sections the kick carries after its whole contract
	// (hivecommons/hive#28821, #28823): kind advice and past cases, ""
	// until the owner turns self-tuning on and something moves or goes
	// live, so the kick a hive always sent stays byte-identical.
	scheduler.SetReviewerLaneSelfTuning(s.reviewerLaneSelfTuningSections)
}

// recordInPodRecommendation is the relay the review-request watcher calls for
// event "recommendation". agent is the identity the request file's owning UID
// proved (or the sandbox manifest named); the payload never says who
// recommended, and neither does anything here read an identity out of the
// text.
func (s *Server) recordInPodRecommendation(ctx context.Context, agent string, req github.ReviewRequest) (github.RecommendationReceipt, error) {
	role := normalizeAgentRole(agent)
	if lane := resolveClankerLane(s.laneConfig(), role); lane.Kind != clankerLaneAdjudication {
		return inPodRefused("only an adjudicator records a recommendation: " + agent + " does not work the adjudication lane"), nil
	}
	if dormant := s.adjudicationLaneDormantReason(); dormant != "" {
		return inPodRefused(dormant), nil
	}
	p := req.Recommendation
	if p == nil {
		return inPodRefused("a recommendation request requires its payload"), nil
	}
	rec := adjudication.Record{
		Repo: req.Repo, ID: strconv.Itoa(req.Number), Type: p.Type, Revision: p.Revision,
		Recommendation: adjudication.Recommendation(p.Recommendation),
		Reason:         github.SanitizeWorkerSuppliedText(p.Reason),
		Note:           github.SanitizeWorkerSuppliedText(p.Note),
	}
	for _, c := range p.Checked {
		rec.Checked = append(rec.Checked, github.SanitizeWorkerSuppliedText(c))
	}
	rec.Normalize()
	if err := rec.Validate(); err != nil {
		return inPodRefused(err.Error()), nil
	}
	rec.Repo = s.canonicalLaneRepo(rec.Repo)
	// The identity is the file's owner, never the text: By names the agent
	// the relay authenticated, and no verified login stands behind it, so
	// Login stays empty — the record says the hive's own adjudicator
	// recommended, not that a person did.
	rec.By, rec.Login = role, ""
	// The reads behind one check outlive a caller that hangs up, exactly as
	// the worker route's do.
	status, err := s.adjudicationRecordRecommendation(context.WithoutCancel(ctx), &rec)
	if err != nil {
		return github.RecommendationReceipt{}, err
	}
	if status == recommendationStatusNotAsking {
		return inPodRefused("this item does not ask a person right now, so there is nothing to recommend and nothing was recorded"), nil
	}
	return github.RecommendationReceipt{Recorded: true, Recommendation: string(rec.Recommendation), Note: s.inPodRecommendationNote(rec)}, nil
}

// inPodRefused is a final refusal: nothing was recorded, and the same request
// again will not help.
func inPodRefused(reason string) github.RecommendationReceipt {
	return github.RecommendationReceipt{Recorded: false, Note: reason}
}

// inPodRecommendationNote is what the adjudicator reads in its result file:
// what was stored, and — when the hive refused an approval — every fact that
// refused it.
func (s *Server) inPodRecommendationNote(rec adjudication.Record) string {
	note := rec.Show(s.adjudicatorShadow()).Says
	if rec.Recommendation == adjudication.NeedsOwner && len(rec.Refusals) > 0 {
		why := make([]string, 0, len(rec.Refusals))
		for _, r := range rec.Refusals {
			why = append(why, r.Detail)
		}
		note += " The hive refused the approval: " + strings.Join(why, " ")
	}
	return note
}

// inPodYourTurnItems is the scheduler's seam: the items the in-pod
// adjudicator's kick lists, from the same board build the external lane
// serves (observeYourTurn), minus the items a farm worker holds a live
// your-turn claim on. The offer's order (longest asking first) and its
// withholds (already recommended, checks or review running, no answer left)
// are the lane's own; the scheduler caps the list per kick.
func (s *Server) inPodYourTurnItems() []scheduler.ReviewerLaneYourTurnItem {
	claims := s.clankerLaneClaims()
	if claims == nil {
		return nil
	}
	offer, _ := s.yourTurnOfferCtx(context.Background())
	out := make([]scheduler.ReviewerLaneYourTurnItem, 0, len(offer))
	for _, row := range offer {
		if _, held := claims.liveYourTurnClaimOn(row.Repo, row.Number); held {
			continue
		}
		out = append(out, scheduler.ReviewerLaneYourTurnItem{
			Repo: row.Repo, Number: row.Number, ID: row.ID, Type: row.Type, Revision: row.Revision,
			Title: row.Title, URL: row.URL, Ask: row.Ask, State: row.State,
		})
	}
	return out
}

// noteInPodYourTurnHandOut counts a turn given on each item the kick handed
// the in-pod adjudicator, the same count a farm worker's claim takes
// (noteYourTurnHandOut): the no-answer rule and the wait clock count every
// adjudicator's turn alike.
func (s *Server) noteInPodYourTurnHandOut(items []scheduler.ReviewerLaneYourTurnItem, at time.Time) {
	track := s.adjudicatorTrack()
	if track == nil {
		return
	}
	for _, it := range items {
		s.logTrackWrite(track.HandOut(it.Repo, it.ID, at))
	}
}

// liveYourTurnClaimOn returns the live your-turn claim on repo#number,
// whichever role and worker holds it. It is the your-turn lane's counterpart
// of liveAdjudicationClaimOn: the item is held by one adjudicator at a time,
// wherever it runs.
func (st *clankerLaneClaimStore) liveYourTurnClaimOn(repo string, number int) (clankerLaneClaim, bool) {
	if st == nil {
		return clankerLaneClaim{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	st.pruneLocked(st.now())
	var best clankerLaneClaim
	found := false
	for _, claim := range st.claims {
		if claim.Source != string(clankerLaneYourTurn) || claim.Number != number || !sameLaneRepo(claim.Repo, repo) {
			continue
		}
		if !found || lastActivity(claim).After(lastActivity(best)) {
			best, found = claim, true
		}
	}
	return best, found
}
