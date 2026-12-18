package dashboard

import (
	"errors"
	"net/http"
	"os"
	"strconv"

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
	// HeadroomPct is the lowest remaining provider quota with a reading, or
	// null when no provider has one (never 0 for "unknown").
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
	Headroom            rotation.HeadroomResponse
	BudgetExceeded      bool
	MaxParallelReviews  int
	Pending             []review.PendingReview
	PerspectivesPerHead int
	Autoscale           *autoscale.Status
}

func buildReviewCapacity(in reviewCapacityInput) reviewCapacity {
	total := in.MaxParallelReviews
	if total <= 0 {
		total = review.DefaultMaxParallelReviews
	}
	heads := map[string]bool{}
	for _, p := range in.Pending {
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
	guardPct := float64(-1)
	if pct, ok := in.Headroom.LowestPctRemaining(); ok {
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
	in := reviewCapacityInput{Pending: dispatch.Pending}
	cause, _, _, _ := InferenceBudgetExceeded()
	in.BudgetExceeded = cause != ""
	if s != nil && s.deps != nil {
		switch {
		case !headroomReporterDisabled(s.deps.RotationMgr):
			in.Headroom = s.deps.RotationMgr.HeadroomResponse()
		case !headroomReporterDisabled(s.deps.HeadroomPublisher):
			in.Headroom = s.deps.HeadroomPublisher.HeadroomResponse()
		}
		if cfg := s.deps.Config; cfg != nil {
			in.MaxParallelReviews = cfg.Review.EffectiveMaxParallelReviews()
			names, _ := cfg.Review.EffectivePerspectives()
			in.PerspectivesPerHead = len(names)
		}
		if s.deps.ReviewerAutoscaleStatus != nil {
			st := s.deps.ReviewerAutoscaleStatus()
			in.Autoscale = &st
		}
	}
	return buildReviewCapacity(in)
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
