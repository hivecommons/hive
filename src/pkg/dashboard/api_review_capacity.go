package dashboard

import (
	"errors"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/rotation"
)

// reviewCapacity is the reviewer capacity and throttle state published on
// GET /api/review/capacity and as "capacity" on GET /api/review/queue
// (hivecommons/hive#24895). It carries aggregates only: no provider account,
// token or per-user data. Buzzsaw reads it instead of re-deriving the floor
// from /api/providers/headroom, which needs write access.
type reviewCapacity struct {
	// HeadroomPct is the lowest remaining quota among the providers the
	// reviewer lane's own backends spend (reviewerUsageProviders), or null
	// when none of them has a reading (never 0 for "unknown").
	HeadroomPct *float64 `json:"headroom_pct"`
	// HeadroomFloorPct is autoscale.MinProviderHeadroomPct: below it no new
	// reviews are dispatched.
	HeadroomFloorPct float64 `json:"headroom_floor_pct"`
	Throttled        bool    `json:"throttled"`
	// ThrottleReason is the autoscale guard name ("provider-headroom" or
	// "provider-budget") while Throttled, else empty.
	ThrottleReason string `json:"throttle_reason"`
	// TotalReviewerSlots is review.max_parallel_reviews (default 5).
	// FreeReviewerSlots is that minus the PR heads with a review in flight.
	TotalReviewerSlots int `json:"total_reviewer_slots"`
	FreeReviewerSlots  int `json:"free_reviewer_slots"`
	InFlightReviews    int `json:"in_flight_reviews"`
	// PerspectivesPerHead is how many perspectives a head needs for
	// required_reviews_satisfied (default 5).
	PerspectivesPerHead int `json:"perspectives_per_head"`
	// ReviewerAutoscale is the reviewer lane's replica band; absent when the
	// autoscaler is off.
	ReviewerAutoscale *reviewAutoscaleBand `json:"reviewer_autoscale,omitempty"`
}

type reviewAutoscaleBand struct {
	Min     int `json:"min"`
	Max     int `json:"max"`
	Current int `json:"current"`
}

// reviewCapacityInput is everything buildReviewCapacity reads, so the shape
// can be tested without a Server.
type reviewCapacityInput struct {
	Headroom rotation.HeadroomResponse
	// ReviewerProviders are the usage providers the reviewer lane's own
	// backends spend (reviewerUsageProviders). The headroom guard reads only
	// these: a provider no reviewer spends must not hold the lane's floor.
	// Empty means no reviewer backend resolved to a provider, which is
	// unknown headroom (no reading), never 0.
	ReviewerProviders   []string
	BudgetExceeded      bool
	MaxParallelReviews  int
	Pending             []review.PendingReview
	Dispatch            review.DispatchState
	PendingTTL          time.Duration
	Now                 time.Time
	AgentBlocked        func(string) bool
	PerspectivesPerHead int
	Autoscale           *autoscale.Status
}

func buildReviewCapacity(in reviewCapacityInput) reviewCapacity {
	total := in.MaxParallelReviews
	if total <= 0 {
		total = review.DefaultMaxParallelReviews
	}
	heads := map[string]bool{}
	dispatch := in.Dispatch
	if dispatch.Pending == nil {
		dispatch.Pending = in.Pending
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	for _, p := range dispatch.Pending {
		if !dispatch.PendingLiveFor(p.Repo, p.Number, p.HeadSHA, in.PendingTTL, now, in.AgentBlocked) {
			continue
		}
		heads[p.Repo+"#"+strconv.Itoa(p.Number)+"@"+p.HeadSHA] = true
	}
	perspectives := in.PerspectivesPerHead
	if perspectives <= 0 {
		perspectives = len(review.DefaultPerspectives)
	}
	c := reviewCapacity{
		HeadroomFloorPct:    autoscale.MinProviderHeadroomPct,
		TotalReviewerSlots:  total,
		InFlightReviews:     len(heads),
		FreeReviewerSlots:   max(0, total-len(heads)),
		PerspectivesPerHead: perspectives,
	}
	// The review lane's floor is the lowest quota among the providers its own
	// reviewers spend (hivecommons/hive#25260). Measuring across every
	// provider let a provider no reviewer runs on (on hive's own hive the
	// Copilot premium-request quota, provider "github", while every reviewer
	// ran on claude) throttle reviews, and left failed probes free to read as
	// 0. A reviewer that does run on copilot puts "github" in the set. With no readable
	// reviewer provider the floor is unknown (-1), which never fires, rather
	// than 0, which would stop the lane on a missing probe.
	guardPct := float64(-1)
	if pct, ok := in.Headroom.LowestPctRemainingForProviders(in.ReviewerProviders); ok {
		c.HeadroomPct = &pct
		guardPct = pct
	}
	if reason := autoscale.ProviderGuard(in.BudgetExceeded, guardPct); reason != "" {
		c.Throttled = true
		c.ThrottleReason = reason
	}
	if a := in.Autoscale; a != nil && a.Enabled {
		c.ReviewerAutoscale = &reviewAutoscaleBand{Min: a.Min, Max: a.Max, Current: a.Current}
	}
	return c
}

// reviewCapacityNow reads the live inputs. It never calls GitHub or a provider.
func (s *Server) reviewCapacityNow(dispatch review.DispatchState) reviewCapacity {
	in := reviewCapacityInput{Dispatch: dispatch, Pending: dispatch.Pending, Now: time.Now()}
	cause, _, _, _ := InferenceBudgetExceeded()
	in.BudgetExceeded = cause != ""
	if s != nil && s.deps != nil {
		switch {
		case !headroomReporterDisabled(s.deps.RotationMgr):
			in.Headroom = s.deps.RotationMgr.HeadroomResponse()
		case !headroomReporterDisabled(s.deps.HeadroomPublisher):
			in.Headroom = s.deps.HeadroomPublisher.HeadroomResponse()
		}
		// The same runtime route snapshot /api/providers/headroom groups its
		// rows by (currentAgentRoutes reuses refreshAgentRoutes' snapshot for
		// agentRoutesTTL), so both read the lane's providers the same way.
		in.ReviewerProviders = s.reviewerUsageProviders(s.currentAgentRoutes())
		if cfg := s.deps.Config; cfg != nil {
			// The reviewer lane's own guard counts a limit for the lane
			// agent's model too (hivecommons/hive#26668).
			in.Headroom = in.Headroom.ForModel(cfg.Agents[cfg.ReviewerAutoscaleAgent()].Model)
			in.MaxParallelReviews = cfg.Review.EffectiveMaxParallelReviews()
			in.PendingTTL = cfg.Review.PendingReviewTTL()
			names, _ := cfg.Review.EffectivePerspectives()
			in.PerspectivesPerHead = len(names)
		}
		in.AgentBlocked = reviewQueueAgentBlocked(s.deps.AgentMgr)
		if s.deps.ReviewerAutoscaleStatus != nil {
			st := s.deps.ReviewerAutoscaleStatus()
			in.Autoscale = &st
		}
	}
	return buildReviewCapacity(in)
}

// reviewerUsageProviders lists the usage providers the reviewer lane actually
// spends: every enabled review-capable agent's effective backend from the
// runtime route snapshot (the per-agent override the launcher uses, not just
// the saved config), every backend in that agent's review_models pool, the
// bot-author-model backend, and every perspective-model pin, each resolved by
// the same rotation.UsageProviderForBackend the
// /api/providers/headroom gauge groups agents with. Sorted and de-duplicated;
// empty when no reviewer backend resolves to a provider, which reads as
// unknown headroom rather than "nothing left".
func (s *Server) reviewerUsageProviders(routes map[string]agentRoute) []string {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return nil
	}
	cfg := s.deps.Config
	backends := map[string]bool{}
	for name, ac := range cfg.EnabledAgents() {
		if !dashboardAgentReviewCapable(name, ac, cfg.Review.ReviewerAgents) {
			continue
		}
		backend := ac.Backend
		if r, ok := routes[name]; ok && strings.TrimSpace(r.Backend) != "" {
			backend = r.Backend
		}
		if b := strings.TrimSpace(backend); b != "" {
			backends[b] = true
		}
		// A review_models pool entry names the backend an independent
		// review runs on (review.chooseReviewModel's ReviewModelChoice.Backend,
		// carried as DispatchKick.ReviewBackend), which need not be the
		// reviewer agent's own launch backend.
		for _, entry := range ac.ReviewModels.Pool {
			if b := strings.TrimSpace(entry.Backend); b != "" {
				backends[b] = true
			}
		}
	}
	// The review bot-author-model setting may name its own backend
	// (`copilot/<model>`): a review of a bot-authored PR spends that
	// backend's provider.
	if b, _ := cfg.Review.BotAuthorModelRef(); b != "" {
		backends[b] = true
	}
	// A perspective pinned to its own backend spends that backend's provider,
	// not the reviewer agent's (the perspective-model pins, and the
	// final-review pin EffectivePerspectiveModels folds in).
	for _, entry := range cfg.Review.EffectivePerspectiveModels() {
		if b := strings.TrimSpace(entry.Backend); b != "" {
			backends[b] = true
		}
	}
	providers := map[string]bool{}
	for backend := range backends {
		if provider := rotation.UsageProviderForBackend(backend, cfg.Governor.Rotation.Providers); provider != "" {
			providers[provider] = true
		}
	}
	out := make([]string, 0, len(providers))
	for provider := range providers {
		out = append(out, provider)
	}
	sort.Strings(out)
	return out
}

// handleReviewCapacity serves GET /api/review/capacity: the reviewer headroom
// and throttle state alone, for callers that do not need the ranked queue.
func (s *Server) handleReviewCapacity(w http.ResponseWriter, r *http.Request) {
	dispatch, err := review.LoadDispatchState("")
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			jsonError(w, "review dispatch state unreadable: "+err.Error(), http.StatusInternalServerError)
			return
		}
		dispatch = review.DispatchState{}
	}
	jsonResponse(w, s.reviewCapacityNow(dispatch))
}

// reviewQueueItemReadiness fills the per-head readiness fields of one queue
// item: whether every required review is recorded for the current head, and
// whether the head is about to be replaced (supersession grace window), so a
// queue tool does not spend reviews on it.
func reviewQueueItemReadiness(e ghpkg.ReviewQueueEntry) (requiredReviewsSatisfied, restackBound bool) {
	return e.Reviewed, e.Superseded != nil
}
