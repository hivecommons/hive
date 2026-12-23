package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
)

// Reviewer-lane waiting banner (hivecommons/hive#26493).
//
// The remedy for hours-long review queues already exists as configuration —
// a wider static pool (agents.<reviewer>.replicas) or a lane that grows with
// the backlog (review.reviewers.autoscale) — but a hive running the defaults
// showed an operator nothing to act on. The wait surfaced only as Info lines
// in spoke logs and a queue reordering (the plan.Waits promotion), and every
// reviewer-capacity readout (/api/status.reviewerAutoscale, the Overview
// card's review sub-row) is published only while the autoscaler is on. The
// reporting hive's operator measured a five-hour queue by hand and filed a
// bug asking whether a second reviewer lane was even possible.
//
// This banner promotes the durable per-head wait records the dispatch
// planner already keeps (DispatchState.Waits, reason no-free-reviewer) to
// the system alerts every other saturation uses (webhooks, provider budget,
// data janitor): level-triggered, raised while heads the planner itself
// counts as starved wait for a free reviewer, cleared when they stop, and
// naming the exact setting that relieves the lane. The parallel-slot wait
// (review.max_parallel_reviews spent) is deliberately not bannered: that is
// a review-budget choice, not lane capacity.

const (
	// reviewerLaneWaitingAlertID is raised while PR heads wait for a free
	// reviewer at or past the starvation threshold.
	reviewerLaneWaitingAlertID = "reviewer-lane-waiting"
	// reviewerLaneAlertSeverity is a warning, not an error: reviews still
	// happen, just slower than the queue deserves.
	reviewerLaneAlertSeverity = "warning"
	// reviewerLaneWaitStaleAfter bounds how old a wait record's LastAt may be
	// before the banner ignores it. The planner refreshes LastAt every cycle
	// and drops the record on the next one it runs; if the planner stops
	// (review gate paused or drained, spoke down) the state file keeps the
	// last records, and without this bound the banner would stay raised with
	// a growing "waited up to" figure for waits that are no longer live.
	reviewerLaneWaitStaleAfter = 30 * time.Minute
)

// reviewerLaneAlertNow is the banner's clock; a var so tests can pin time.
var reviewerLaneAlertNow = time.Now

// reconcileReviewerLaneAlert raises or clears the reviewer-lane banner from
// the dispatch state. Called on the status publish path, like
// reconcileWebhookAlerts, before statusMu is taken: cardFixDispatch may read
// the dispatch state file.
func (s *Server) reconcileReviewerLaneAlert() {
	if s == nil {
		return
	}
	now := reviewerLaneAlertNow().UTC()
	state, loaded := s.cardFixDispatch(now)
	if !loaded {
		s.ClearSystemAlert(reviewerLaneWaitingAlertID)
		return
	}
	waits := starvedReviewerWaits(state.Waits, now)
	if len(waits) == 0 {
		s.ClearSystemAlert(reviewerLaneWaitingAlertID)
		return
	}
	if s.reviewerLaneBelowAutoscaleMax() {
		// The autoscaler is on and below its max: the lane is already
		// growing into this backlog, and its own decision log says so.
		s.ClearSystemAlert(reviewerLaneWaitingAlertID)
		return
	}
	s.AddSystemAlert(reviewerLaneWaitingAlertID, reviewerLaneAlertSeverity,
		reviewerLaneWaitingMessage(waits, now, s.reviewerLaneSnapshot()))
}

// starvedReviewerWaits returns the wait records that say the lane, not the
// parallel-slot budget, is the bottleneck: heads left waiting for a free
// reviewer at or past ReviewWaitStarvationCycles consecutive cycles — the
// same threshold whose queue promotion already calls a head starved.
// Records whose LastAt is older than reviewerLaneWaitStaleAfter are skipped:
// a frozen dispatch state must not keep the banner raised.
func starvedReviewerWaits(records []review.ReviewWaitRecord, now time.Time) []review.ReviewWaitRecord {
	var out []review.ReviewWaitRecord
	for _, w := range records {
		if w.Reason != review.ReviewWaitNoFreeReviewer || w.Cycles < review.ReviewWaitStarvationCycles {
			continue
		}
		if !w.LastAt.IsZero() && now.Sub(w.LastAt) > reviewerLaneWaitStaleAfter {
			continue
		}
		out = append(out, w)
	}
	return out
}

// reviewerLaneCapacity is what the banner names about the lane: the base
// agent, its current replica count, and whether autoscale governs it.
type reviewerLaneCapacity struct {
	// Agent is the lane's base agent name; empty when no agent resolves.
	Agent string
	// Replicas is the lane's current size: the autoscaler's current count
	// when it is on, else the declared pool the config materialised.
	Replicas int
	// AutoscaleOn reports whether review.reviewers.autoscale governs the
	// lane; Max is its ceiling when it does.
	AutoscaleOn bool
	Max         int
}

// reviewerLaneSnapshot resolves the lane from the config and, when the
// autoscaler is attached and on, its live status.
func (s *Server) reviewerLaneSnapshot() reviewerLaneCapacity {
	var cfg *config.Config
	if s.deps != nil {
		cfg = s.deps.Config
	}
	lane := reviewerLaneCapacity{}
	if cfg != nil {
		lane.Agent, _ = cfg.ReviewerAutoscaleLane()
		if ac, ok := cfg.Agents[lane.Agent]; ok {
			switch {
			case ac.ReplicaCount > 0:
				lane.Replicas = ac.ReplicaCount
			case ac.Replicas > 0:
				lane.Replicas = ac.Replicas
			}
		}
	}
	if lane.Replicas <= 0 {
		lane.Replicas = 1
	}
	if s.deps != nil && s.deps.ReviewerAutoscaleStatus != nil {
		if st := s.deps.ReviewerAutoscaleStatus(); st.Enabled {
			lane.AutoscaleOn = st.Max > 0
			lane.Max = st.Max
			lane.Replicas = st.Current
		}
	}
	return lane
}

// reviewerLaneBelowAutoscaleMax reports whether the autoscaler is on and the
// lane is still below its max, so it can absorb the backlog by growing. A
// fixed pool (autoscale off, or no autoscaler attached) never grows by
// itself and always answers false. A non-positive Max is an unconfigured
// ceiling, not "at max": the banner then falls back to the fixed-pool text.
func (s *Server) reviewerLaneBelowAutoscaleMax() bool {
	if s.deps == nil || s.deps.ReviewerAutoscaleStatus == nil {
		return false
	}
	st := s.deps.ReviewerAutoscaleStatus()
	return st.Enabled && st.Current < st.Max
}

// reviewerLaneWaitingMessage renders the banner. It names the wait the
// operator would otherwise have to mine spoke logs for, and the exact
// setting that relieves it, so the answer to "can I run a second reviewer?"
// is on the dashboard rather than in a bug report.
func reviewerLaneWaitingMessage(waits []review.ReviewWaitRecord, now time.Time, lane reviewerLaneCapacity) string {
	oldest := time.Duration(0)
	for _, w := range waits {
		if w.FirstAt.IsZero() {
			continue
		}
		if d := now.Sub(w.FirstAt); d > oldest {
			oldest = d
		}
	}
	agent := lane.Agent
	if agent == "" {
		agent = "<reviewer>"
	}
	var b strings.Builder
	b.WriteString(plural(len(waits), "PR"))
	if len(waits) == 1 {
		b.WriteString(" has")
	} else {
		b.WriteString(" have")
	}
	b.WriteString(" waited up to ")
	b.WriteString(oldest.Round(time.Minute).String())
	b.WriteString(" for a free reviewer (every eligible reviewer has a review in flight). ")
	if lane.AutoscaleOn {
		b.WriteString("The reviewer lane is at its autoscale max (")
		b.WriteString(plural(lane.Replicas, "replica"))
		b.WriteString(" of ")
		b.WriteString(plural(lane.Max, "replica"))
		b.WriteString(") and cannot grow further; raise review.reviewers.autoscale.max to relieve the queue.")
		return b.String()
	}
	b.WriteString("The reviewer lane is a fixed pool of ")
	b.WriteString(plural(lane.Replicas, "replica"))
	if lane.Agent != "" {
		b.WriteString(" of '")
		b.WriteString(lane.Agent)
		b.WriteString("'")
	}
	b.WriteString(" (review.reviewers.autoscale is off, so it cannot grow with the backlog); raise agents.")
	b.WriteString(agent)
	b.WriteString(".replicas, or turn on review.reviewers.autoscale (Settings → Review Gate → Reviewers), to relieve the queue.")
	return b.String()
}
