package dashboard

import (
	"context"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// The "Your turn" half of the adjudicator's lane (hivecommons/hive#28793).
//
// Its items are the rows the finished board says ask a person: issues and
// change requests, whoever opened them, with or without needs-human. The board
// build hands them over itself (observeYourTurn), so there is no second rule.
// A turn on one ends in a recommendation (clanker_adjudication_recommendation.go)
// and in nothing else: its claim is not a fix or a review, so it holds no other
// lane back, and no verdict is accepted for it.
//
// A worker sees these items only when it names the source `your_turn`. An older
// worker, which could not answer them, keeps getting the lane it knows.

// clankerLaneYourTurn is the source of these items and of the claims on them.
const clankerLaneYourTurn clankerLaneKind = "your_turn"

// clankerItemKindRecommendation is how a worker's heartbeat names an item it
// only reads for a recommendation. Such a worker is listed as busy, and is no
// holder of the item: nothing about the row changes while it reads, so the row
// keeps asking and "Let hive decide" keeps working (hivecommons/hive#28793).
const clankerItemKindRecommendation = "recommendation"

// onlyReads reports a heartbeat item that nobody works on.
func onlyReads(kind string) bool {
	return strings.EqualFold(strings.TrimSpace(kind), clankerItemKindRecommendation)
}

// adjudicatorTrackFile is the track record's file, beside the claim ledger.
const adjudicatorTrackFile = "adjudicator-track-record.json"

const (
	// yourTurnMaxWait bounds how long an empty listing is held open for the
	// next item. It is under the 30 seconds a worker gives one request.
	yourTurnMaxWait = 25 * time.Second
	// yourTurnRecheck is how often a held listing asks for a newer board.
	yourTurnRecheck = 5 * time.Second
)

// Why an item that asks is not handed out now. Each is wired into the shared
// lane-reason vocabulary — withheldReasonLabels, withheldReasonTags,
// withheldFilteredKey, withheldShortPhrase and the Overview card's band — the
// way every sibling lane's reasons are, so the relay's filtered keys, the
// Withheld panel and the card all speak it; the completeness rules over
// withheldReasonLabels hold each surface to it.
const (
	withheldReasonRecommended   = "recommended_at_revision"
	withheldReasonChecksRunning = "checks_running"
	withheldReasonReviewRunning = "review_running"
	withheldReasonNoAnswer      = "no_answer_at_revision"
)

// yourTurnWithheldReasons is every withheld code the your-turn lane can emit,
// listed so a test can hold the shared registry and this lane together.
var yourTurnWithheldReasons = []string{
	withheldReasonRecommended, withheldReasonChecksRunning, withheldReasonReviewRunning, withheldReasonNoAnswer, withheldReasonInPodAdjudicator,
}

// yourTurnRow is one item that asks, as the finished board has it.
type yourTurnRow struct {
	Repo, ID, Type, Revision string
	Number                   int
	Title, URL, Author       string
	Labels                   []string
	Ask                      string
	// Busy is the withheld reason while the board shows checks or the review
	// at work on this revision.
	Busy string
	// State is the hive's facts for the item as of the board build — its
	// checks and its review, in one line. The in-pod adjudicator's kick
	// carries it, so the adjudicator reads the check state from the hive's
	// facts instead of guessing or trusting the item's own text
	// (hivecommons/hive#28818).
	State string
}

// adjudicatorTrack is the track record, nil when it could not be read: a
// record that cannot be read is never written over.
func (s *Server) adjudicatorTrack() *adjudication.Track {
	claims := s.clankerLaneClaims()
	if claims == nil {
		return nil
	}
	claims.trackOnce.Do(func() {
		file := ""
		if claims.path != "" {
			file = filepath.Join(filepath.Dir(claims.path), adjudicatorTrackFile)
		}
		track, err := adjudication.OpenTrack(file)
		if err != nil && s.logger != nil {
			s.logger.Error("[adjudicator] track record unreadable; nothing is measured until it is repaired or removed", "path", file, "error", err)
		}
		claims.track = track
	})
	return claims.track
}

func (s *Server) logTrackWrite(err error) {
	if err != nil && s.logger != nil {
		s.logger.Warn("[adjudicator] track record not saved", "error", err)
	}
}

// adjudicatorTuningMode is adjudicator_self_tuning, under hub — spelled
// without the dotted leaf so the settings parity corpus does not read this
// comment as a Settings UI reference (the switch is yaml-only, #28821): off,
// observe (the default) or on.
func (s *Server) adjudicatorTuningMode() string {
	cfg := s.laneConfig()
	if cfg == nil {
		return adjudication.TuningObserve
	}
	return cfg.HubView().AdjudicatorSelfTuningMode()
}

// adjudicatorStance is a kind's tuned threshold, but only while
// adjudicator_self_tuning (under hub) is on: observe and off freeze every
// threshold, so nothing a stance would change is changed.
func (s *Server) adjudicatorStance(k adjudication.Kind) adjudication.Stance {
	if s.adjudicatorTuningMode() != adjudication.TuningOn {
		return adjudication.StanceNeutral
	}
	track := s.adjudicatorTrack()
	if track == nil {
		return adjudication.StanceNeutral
	}
	return track.Stance(k)
}

// tuneAdjudicator is the self-tuning pass (hivecommons/hive#28821), run at
// the end of a board build: each kind's threshold moves one step towards what
// the track record supports, at most once in 7 days per kind. observe (the
// default) logs the steps the record supports and changes nothing; off
// computes nothing. The pass itself runs at most once an hour — a step is
// bounded in days, not minutes — so observe's log says each step once, not
// once per build.
func (s *Server) tuneAdjudicator(claims *clankerLaneClaimStore, track *adjudication.Track, now time.Time) {
	if claims == nil || track == nil {
		return
	}
	mode := s.adjudicatorTuningMode()
	if mode == adjudication.TuningOff {
		return
	}
	if last, ok := claims.tuneAt.Load().(time.Time); ok && !last.IsZero() && now.Sub(last) < time.Hour {
		return
	}
	claims.tuneAt.Store(now)
	// Only a person's decision teaches: the owner's, or one the merge lanes'
	// own trust rule answers for in that repository. An item, a comment or a
	// label never does.
	steps := track.Tune(now, mode, func(repo, login string) bool {
		return login != "" && (s.isOwnerLogin(login) || s.mergeLaneTrustsAuthor(repo, login))
	})
	if len(steps) == 0 || s.logger == nil {
		return
	}
	for _, step := range steps {
		s.logger.Info("[adjudicator] self-tuning step",
			"repo", step.Kind.Repo, "type", step.Kind.Type, "ask", step.Kind.Ask,
			"author", step.Kind.Author, "size", step.Kind.Size, "area", step.Kind.Area,
			"from", string(step.From), "to", string(step.To),
			"cases", step.Evidence.Cases, "accepted", step.Evidence.Accepted, "overridden", step.Evidence.Overridden,
			"reversed", step.Evidence.Reversed, "low_end", step.Evidence.LowEnd, "fell_back", step.Evidence.FellBack,
			"applied", mode == adjudication.TuningOn)
	}
}

// yourTurnRowsOf are the board's rows that ask a person, oldest item first.
func (s *Server) yourTurnRowsOf(items []StageTrackerItem) []yourTurnRow {
	var out []yourTurnRow
	seen := map[string]bool{}
	for _, it := range items {
		if it.Simple == nil || !it.Simple.NeedsDecision {
			continue
		}
		row := yourTurnRow{Repo: s.canonicalLaneRepo(it.Repo), ID: strconv.Itoa(it.Number), Type: recommendationType(it.Kind), Revision: recommendationRevision(it),
			Number: it.Number, Title: it.Title, URL: it.URL, Author: it.Author, Labels: it.Labels, Ask: it.Simple.Why, State: yourTurnStateOf(it)}
		key := recommendationKey(row.Repo, row.ID)
		if seen[key] {
			continue
		}
		seen[key] = true
		if row.Type == adjudication.TypeChange {
			switch ci := it.CIActivity; {
			case ci != nil && strings.EqualFold(ci.Head, it.Head) && slices.ContainsFunc(ci.ChecksPending, func(n string) bool { return !github.IsPolicyVerdictCheck(n) }):
				row.Busy = withheldReasonChecksRunning
			case it.ReviewActivity != nil && it.ReviewActivity.Active:
				row.Busy = withheldReasonReviewRunning
			}
		}
		out = append(out, row)
	}
	return out
}

// yourTurnStateOf is the hive's facts for one asking row, as of the board
// build: its checks and its review, in one line. The same board fields the
// recommendation re-check reads (recommendationRowFacts) feed it, so the
// in-pod adjudicator's kick and the record's own fact check never disagree
// about where they each looked.
func yourTurnStateOf(it StageTrackerItem) string {
	var parts []string
	if ci := it.CIActivity; ci != nil && strings.EqualFold(ci.Head, it.Head) {
		switch {
		case len(ci.ChecksFailing) > 0:
			parts = append(parts, "checks failing: "+strings.Join(ci.ChecksFailing, ", "))
		case len(ci.ChecksPending) > 0:
			parts = append(parts, "checks waiting: "+strings.Join(ci.ChecksPending, ", "))
		default:
			parts = append(parts, "no check failing")
		}
	}
	if it.headReview != nil {
		switch {
		case !it.headReview.Finished:
			parts = append(parts, "review unfinished")
		case it.headReview.Approved && len(it.headReview.Blocking) == 0:
			parts = append(parts, "review approved")
		default:
			parts = append(parts, "review blocked by "+strings.Join(it.headReview.Blocking, ", "))
		}
	} else if it.ReviewActivity != nil && it.ReviewActivity.Active {
		parts = append(parts, "review running")
	}
	if len(it.ChangesRequestedBy) > 0 {
		parts = append(parts, "changes requested by "+strings.Join(it.ChangesRequestedBy, ", "))
	}
	return strings.Join(parts, "; ")
}

// observeYourTurn runs at the end of every board build: it keeps the rows that
// ask for the lane, starts the clock of the ones that are new, and ends the
// case of the ones that are gone.
func (s *Server) observeYourTurn(resp *StageTrackerResponse, now time.Time) {
	claims, track := s.clankerLaneClaims(), s.adjudicatorTrack()
	if claims == nil || track == nil {
		return
	}
	rows := s.yourTurnRowsOf(resp.Items)
	claims.yourTurn.Store(&rows)
	asks := make([]adjudication.Ask, 0, len(rows))
	for _, r := range rows {
		asks = append(asks, adjudication.Ask{Repo: r.Repo, ID: r.ID, Revision: r.Revision})
	}
	s.logTrackWrite(track.Observe(asks, now, func(repo, id string) string {
		number, _ := strconv.Atoi(id)
		if s.mergedLedger().Has(repo, number) {
			return adjudication.DecisionMerged
		}
		for _, c := range resp.RecentlyClosed {
			if c.Number == number && laneRepoMatches(c.Repo, normalizeClankerLaneRepo(repo)) {
				return adjudication.DecisionClosed
			}
		}
		return ""
	}))
	s.tuneAdjudicator(claims, track, now)
}

// yourTurnRowsCtx reads the rows of the latest board for a caller with no
// request: the in-pod adjudicator's kick seam reads the same board a worker's
// listing does. It asks for a newer board, but does not wait for one that is
// being built.
func (s *Server) yourTurnRowsCtx(ctx context.Context) []yourTurnRow {
	if s.adjudicationLaneDormantReason() != "" {
		return nil
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status != nil {
		s.stageTrackerPayloadFrom(ctx, status, mergedLedgerNow().UTC(), false, true)
	}
	if rows := s.clankerLaneClaims().yourTurn.Load(); rows != nil {
		return *rows
	}
	return nil
}

// yourTurnWithheld is why row is not handed out now, "" when it is.
func (s *Server) yourTurnWithheld(row yourTurnRow) string {
	if rec, ok := s.clankerLaneClaims().recommendationFor(row.Repo, row.ID); ok && rec.Stands(row.Type, row.Revision) {
		return withheldReasonRecommended
	}
	// One adjudicator at a time, wherever it runs: a kick handed the item to
	// the hive's own adjudicator within its hold window, so a farm worker
	// waits (the same rule the escalated half of the lane applies,
	// reviewer_lane_farm.go).
	if scheduler.ReviewerLaneInPodOffered(row.Repo, row.Number, time.Now()) {
		return withheldReasonInPodAdjudicator
	}
	if row.Busy != "" {
		return row.Busy
	}
	if track := s.adjudicatorTrack(); track != nil {
		if _, spent := track.Asked(row.Repo, row.ID, time.Now()); spent {
			return withheldReasonNoAnswer
		}
	}
	return ""
}

// yourTurnOffer splits the rows into those a worker may claim, the longest
// asking first, and those withheld.
func (s *Server) yourTurnOffer(r *http.Request) (offer []yourTurnRow, withheld []clankerRoleWorkWithheld) {
	return s.yourTurnOfferCtx(r.Context())
}

// yourTurnOfferCtx is yourTurnOffer for a caller with no request.
func (s *Server) yourTurnOfferCtx(ctx context.Context) (offer []yourTurnRow, withheld []clankerRoleWorkWithheld) {
	for _, row := range s.yourTurnRowsCtx(ctx) {
		if why := s.yourTurnWithheld(row); why != "" {
			withheld = append(withheld, clankerRoleWorkWithheld{Repo: row.Repo, Number: row.Number, Title: row.Title,
				Reason: why, Filtered: withheldFilteredKey(why),
				Short: withheldShortPhrase(AdmissionWithheldItem{Reason: why}), Detail: withheldReasonLabel(why)})
			continue
		}
		offer = append(offer, row)
	}
	if track := s.adjudicatorTrack(); track != nil {
		slices.SortStableFunc(offer, func(a, b yourTurnRow) int {
			at, _ := track.Asked(a.Repo, a.ID, time.Now())
			bt, _ := track.Asked(b.Repo, b.ID, time.Now())
			return at.Compare(bt)
		})
	}
	return offer, withheld
}

// addYourTurnItems appends the items that ask a person to an adjudicator's
// listing, when the worker names their source. With wait set and nothing on
// offer it holds the answer until an item starts asking.
func (s *Server) addYourTurnItems(r *http.Request, resp *clankerRoleWorkResponse, role string, limit int) {
	sources := strings.Split(r.URL.Query().Get("sources"), ",")
	if !slices.Contains(sources, string(clankerLaneYourTurn)) && !slices.Contains(sources, "*") {
		return
	}
	offer, withheld := s.yourTurnOffer(r)
	wait, _ := strconv.Atoi(r.URL.Query().Get("wait"))
	if len(resp.Items) == 0 && len(offer) == 0 && wait > 0 {
		s.awaitYourTurn(r, min(time.Duration(wait)*time.Second, yourTurnMaxWait))
		resp.Waited = true
		offer, withheld = s.yourTurnOffer(r)
	}
	listed := map[string]bool{}
	for _, it := range resp.Items {
		listed[it.ClaimKey] = true
	}
	claimed := s.clankerLaneClaims().claimRecords(role)
	for _, row := range offer {
		item := clankerRoleWorkItem{Source: string(clankerLaneYourTurn), Role: role, Repo: row.Repo, Number: row.Number, Title: row.Title, URL: row.URL, Author: row.Author, Labels: row.Labels,
			ItemID: row.ID, ItemType: row.Type, Revision: row.Revision, Ask: row.Ask, ClaimKey: clankerLaneClaimKey(role, row.Repo, row.Number)}
		if listed[item.ClaimKey] {
			// The escalated half of the lane offers it already: that turn
			// comes first and may end the ask.
			continue
		}
		resp.OfferableTotal++
		resp.LaneTotal++
		if len(resp.Items) >= limit {
			continue
		}
		if claim, held := claimed[item.ClaimKey]; held {
			item.ClaimedBy, item.ClaimedSince, item.ClaimExpiresAt = claim.Holder, laneClaimWireTime(claim.ClaimedAt), laneClaimWireTime(claim.ExpiresAt)
		}
		resp.Items = append(resp.Items, item)
	}
	// The withheld array is one page capped at clankerLaneWorkMaxLimit, the
	// same rule every other lane's listing applies, while lane_total counts
	// every withheld row, so the lane's depth reads honestly past one page.
	withheldTotal := len(withheld)
	if room := clankerLaneWorkMaxLimit - len(resp.Withheld); room < withheldTotal {
		withheld = withheld[:max(room, 0)]
	}
	resp.Withheld = append(resp.Withheld, withheld...)
	resp.LaneTotal += withheldTotal
	resp.Total, resp.ActionableTotal = resp.LaneTotal, resp.LaneTotal
}

// awaitYourTurn returns when an item starts asking or can be handed out, when
// the caller leaves, or after wait.
func (s *Server) awaitYourTurn(r *http.Request, wait time.Duration) {
	track := s.adjudicatorTrack()
	if track == nil {
		return
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(yourTurnRecheck)
	defer tick.Stop()
	for {
		fresh := track.Fresh()
		if offer, _ := s.yourTurnOffer(r); len(offer) > 0 {
			return
		}
		select {
		case <-fresh:
		case <-tick.C:
		case <-deadline.C:
			return
		case <-r.Context().Done():
			return
		}
	}
}

// claimInYourTurn resolves a claim against these items: withheld names why one
// that asks is not handed out.
func (s *Server) claimInYourTurn(repo string, number int) (canonicalRepo, withheld string, inLane bool) {
	claims := s.clankerLaneClaims()
	if claims == nil || claims.yourTurn.Load() == nil || s.adjudicationLaneDormantReason() != "" {
		return "", "", false
	}
	want := normalizeClankerLaneRepo(repo)
	for _, row := range *claims.yourTurn.Load() {
		if row.Number == number && laneRepoMatches(row.Repo, want) {
			why := s.yourTurnWithheld(row)
			return row.Repo, why, why == ""
		}
	}
	return "", "", false
}

// yourTurnClaimLane is the lane a granted claim belongs to: the escalated half
// when that half has the item, else this one.
func (s *Server) yourTurnClaimLane(lane clankerLane, repo string, number int) clankerLane {
	if lane.Kind != clankerLaneAdjudication {
		return lane
	}
	if _, _, escalated, _, _ := s.claimInAdjudicationLane(repo, number, time.Now()); !escalated {
		if _, _, asks := s.claimInYourTurn(repo, number); asks {
			lane.Kind = clankerLaneYourTurn
		}
	}
	return lane
}

// noteYourTurnHandOut counts a turn given on an item.
func (s *Server) noteYourTurnHandOut(repo string, number int) {
	if track := s.adjudicatorTrack(); track != nil {
		s.logTrackWrite(track.HandOut(repo, strconv.Itoa(number), time.Now()))
	}
}

// adjudicationKind groups an item for the track record, from facts and labels
// the hive set, never from the item's own words.
func adjudicationKind(rec adjudication.Record, row recommendationRow, change forge.ChangeFacts, trusted bool) adjudication.Kind {
	k := adjudication.Kind{Type: rec.Type, Repo: rec.Repo}
	if row.Simple != nil {
		k.Ask = row.Simple.Why
	}
	for _, l := range row.Labels {
		if size, ok := strings.CutPrefix(strings.ToLower(l), "size/"); ok {
			k.Size = size
		}
	}
	// The author's trust is read for an issue as for a change: the
	// untrusted-author exclusion from tuning held only for changes before
	// (hivecommons/hive#28821), because an issue returned before the author
	// was classified. A change whose facts could not be read is untrusted
	// too — its author's trust was not read either.
	k.Author = "untrusted"
	if trusted {
		k.Author = "trusted"
	}
	if rec.Type != adjudication.TypeChange || change.Head == "" {
		return k
	}
	for _, p := range change.Paths {
		area := pathArea(p)
		switch {
		case k.Area == "":
			k.Area = area
		case k.Area != area:
			k.Area = "mixed"
		}
	}
	return k
}

func pathArea(p string) string {
	base := strings.ToLower(path.Base(p))
	switch {
	case strings.HasSuffix(base, ".md"), strings.HasPrefix(p, "docs/"), strings.HasPrefix(p, "changelog.d/"):
		return "docs"
	case strings.Contains(base, "_test."), strings.Contains(base, ".test."), strings.Contains(p, "/testdata/"):
		return "tests"
	}
	return "code"
}

// operatorActionMeans is the recommendation a person's action amounts to. "Let
// hive decide" and the like amount to none.
var operatorActionMeans = map[string]adjudication.Recommendation{
	operatorActionApprove: adjudication.Approve, operatorActionMergeNow: adjudication.Approve, operatorActionQueueMerge: adjudication.Approve,
	operatorActionAllowCI: adjudication.Approve, operatorActionAcceptTriage: adjudication.Approve,
	operatorActionGiveDirection: adjudication.SendBack, operatorActionGiveBackToAgents: adjudication.SendBack, operatorActionReroute: adjudication.SendBack,
	operatorActionHold:            adjudication.Hold,
	operatorActionCloseSuperseded: adjudication.Close, operatorActionWontFix: adjudication.Close, operatorActionCloseRead: adjudication.Close, operatorActionCloseIssue: adjudication.Close,
}

// adjudicatorNoteDecision records a person's action beside the
// recommendation it answers. An action that did nothing is no decision, and
// following an item is none either.
func (s *Server) adjudicatorNoteDecision(repo string, number int, a OperatorAction) {
	switch a.Outcome {
	case operatorActionOutcomeApplied, operatorActionOutcomePending, operatorActionOutcomeExecuting:
	default:
		return
	}
	if a.Action == operatorActionWatch || a.Action == operatorActionUnwatch {
		return
	}
	if track := s.adjudicatorTrack(); track != nil {
		s.logTrackWrite(track.Decided(s.canonicalLaneRepo(repo), strconv.Itoa(number), adjudication.Outcome{
			By: a.Actor, Decision: a.Action, Means: operatorActionMeans[a.Action], Note: a.Note, At: a.At}))
	}
}

// adjudicatorTrackRecord is the answer of GET /api/adjudicator/track-record.
type adjudicatorTrackRecord struct {
	OK bool `json:"ok"`
	// ShadowMode is adjudicator_shadow_mode, under hub; spelled without the
	// dotted leaf so the settings parity corpus does not read this comment
	// as a Settings UI reference (the switch is yaml-only, #28793).
	ShadowMode bool `json:"shadow_mode"`
	adjudication.Report
	// Lane is what a worker platform sizes the adjudicator by.
	Lane adjudication.Signal `json:"lane"`
	// Tuning is the self-tuning state (hivecommons/hive#28821): the mode of
	// adjudicator_self_tuning (under hub) and every kind's tuned threshold.
	Tuning adjudicatorTuningState `json:"tuning"`
}

// adjudicatorTuningState is the self-tuning half of the track record's
// answer.
type adjudicatorTuningState struct {
	// Mode is adjudicator_self_tuning, under hub (yaml-only, spelled the
	// way ShadowMode above is): off, observe or on.
	Mode string `json:"mode"`
	// Kinds is every tuned kind, its stance and the change that set it.
	Kinds []adjudication.TunedKindReport `json:"kinds"`
}

// handleAdjudicatorTrackRecord serves GET /api/adjudicator/track-record.
func (s *Server) handleAdjudicatorTrackRecord(w http.ResponseWriter, r *http.Request) {
	track := s.adjudicatorTrack()
	if track == nil {
		jsonError(w, "the adjudicator's track record could not be read; the hive's log says why", http.StatusServiceUnavailable)
		return
	}
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	now := mergedLedgerNow().UTC()
	jsonResponse(w, adjudicatorTrackRecord{OK: true, ShadowMode: s.adjudicatorShadow(), Report: track.Report(now, days),
		Lane: s.yourTurnSignal(r, now), Tuning: adjudicatorTuningState{Mode: s.adjudicatorTuningMode(), Kinds: track.TuningReport()}})
}

// yourTurnSignal is the lane's depth and age now. A dormant lane is empty.
func (s *Server) yourTurnSignal(r *http.Request, now time.Time) adjudication.Signal {
	out := adjudication.Signal{TargetWaitSeconds: int64(adjudication.TargetWait / time.Second)}
	offer, _ := s.yourTurnOffer(r)
	out.Waiting = len(offer)
	if track := s.adjudicatorTrack(); track != nil && len(offer) > 0 {
		if since, _ := track.Asked(offer[0].Repo, offer[0].ID, now); !since.IsZero() {
			out.OldestWaitSeconds = int64(max(now.Sub(since), 0) / time.Second)
		}
	}
	return out
}

func (s *Server) adjudicatorShadow() bool {
	cfg := s.laneConfig()
	return cfg == nil || cfg.HubView().AdjudicatorShadow()
}

// adjudicatorFacts is the answer of the facts endpoint: what the hive read
// about an item just now, and what would refuse an approval of it.
type adjudicatorFacts struct {
	OK       bool                   `json:"ok"`
	Repo     string                 `json:"repo"`
	ID       string                 `json:"id"`
	Facts    adjudication.Facts     `json:"facts"`
	Refusals []adjudication.Refusal `json:"refusals"`
}

// handleAdjudicatorFacts serves GET /api/contribute/role-work/facts. It is
// what an adjudicator reads instead of guessing at a check's state, and the
// same read that decides whether its approval stands.
func (s *Server) handleAdjudicatorFacts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	_, role, ok := s.gateRoleWorkCaller(w, r, q.Get("role"))
	if !ok {
		return
	}
	if resolveClankerLane(s.laneConfig(), role).Kind != clankerLaneAdjudication {
		jsonError(w, "only an adjudicator reads these facts: role "+role+" does not work the adjudication lane", http.StatusForbidden)
		return
	}
	if dormant := s.adjudicationLaneDormantReason(); dormant != "" {
		jsonError(w, dormant, http.StatusConflict)
		return
	}
	repo, id := s.canonicalLaneRepo(strings.TrimSpace(q.Get("repo"))), strings.TrimSpace(q.Get("id"))
	row, found, err := s.recommendationTrackerRow(r.Context(), repo, id)
	switch {
	case err != nil:
		writeWorkerRouteFailure(w, r, http.StatusServiceUnavailable, workerRouteReasonPullRequestUnreadable, "the board could not be read; ask again", err.Error(), adjudicationReadRetry)
		return
	case !found || !row.asks():
		// Only items the board lists as asking are read, so this is not a way
		// to read anything else through the hive's own access.
		writeJSONStatus(w, http.StatusConflict, map[string]any{"ok": false, "status": recommendationStatusNotAsking, "repo": repo, "id": id, "error": "this item does not ask a person right now"})
		return
	}
	facts, _ := s.recommendationFacts(r.Context(), adjudication.Record{Repo: repo, ID: id, Type: recommendationType(row.Kind)}, row)
	refusals := adjudication.Check(facts.Revision, facts)
	if refusals == nil {
		refusals = []adjudication.Refusal{}
	}
	jsonResponse(w, adjudicatorFacts{OK: true, Repo: repo, ID: id, Facts: facts, Refusals: refusals})
}
