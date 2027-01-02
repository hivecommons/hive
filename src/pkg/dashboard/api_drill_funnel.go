package dashboard

import (
	"net/http"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/timeline"
)

// Native-outage verification drill funnel (hivecommons/hive#29504).
//
// The 2027-01-01 outage audit measured the hive's delivery funnel by hand —
// claim lag, claim→PR, PR→merge, review-queue depth, needs-decision park
// count — to quantify what the native fleet's death cost. The parity work
// that followed (#29507) routed every one of the five gaps, but verifying it
// needs the same funnel over a drill-sized window, and the surfaces that
// carry pieces of it are windowed for operations, not drills: /api/status
// reports the SLA spans over 7d/30d, /api/pr-throughput over hours but only
// the PR side, and the queue gauges live on three different endpoints.
//
// This readout puts the five audit numbers in one place over a
// caller-chosen window (default 1h, the drill's own length), so the drill is
// two GETs — one on the native-alive baseline, one at the drill's end — and
// the comparison is a diff of the same shape. Everything is derived from
// state the hive already keeps (the lifecycle timeline, the review queue
// snapshot, the memoised stage tracker); no GitHub call is made.

const (
	// drillFunnelDefaultWindow is the window when ?window is absent: the
	// one-hour controlled drill the issue specifies.
	drillFunnelDefaultWindow = time.Hour
	// drillFunnelMinWindow bounds a window from below: a shorter span is
	// noise, not a funnel.
	drillFunnelMinWindow = time.Minute
	// drillFunnelMaxWindow bounds a window from above: the journey store is
	// bounded and a span past a day reports eviction as if it were silence.
	drillFunnelMaxWindow = 24 * time.Hour
)

// drillFunnelResponse is the GET /api/drill/funnel response.
type drillFunnelResponse struct {
	// GeneratedAt is when the readout was built (RFC3339 UTC).
	GeneratedAt time.Time `json:"generated_at"`
	// Window is the applied window in Go duration form ("1h0m0s" for the
	// default); WindowStart is the instant it reaches back to.
	Window      string    `json:"window"`
	WindowStart time.Time `json:"window_start"`
	// Spans are the funnel's latency half: the median (p50) and p95 of each
	// span in hours with its sample count, over the window.
	Spans drillFunnelSpans `json:"spans"`
	// ReviewQueue is the funnel's depth gauge: the review queue's current
	// size split by priority. Absent when the review state is unreadable.
	ReviewQueue *drillFunnelReviewQueue `json:"review_queue,omitempty"`
	// NeedsDecisionParks is the count of open items parked on a person's
	// decision (the stage tracker's waiting_on_human rows of kind
	// needs-decision). Absent when the tracker has no payload yet.
	NeedsDecisionParks *int `json:"needs_decision_parks,omitempty"`
}

// drillFunnelSpans is the latency half of the funnel. ClaimLag is
// kick_to_start (kicked → claim), StartToPR is claim → PR, PRToMerge is
// PR → merge — the same spans /api/status reports over its rolling windows,
// here over the drill's window.
type drillFunnelSpans struct {
	ClaimLag  timeline.SLAStat `json:"claim_lag"`
	StartToPR timeline.SLAStat `json:"start_to_pr"`
	PRToMerge timeline.SLAStat `json:"pr_to_merge"`
}

// drillFunnelReviewQueue is the review-queue depth gauge, the same split the
// queue's own history records (total, high, normal, low).
type drillFunnelReviewQueue struct {
	Total  int `json:"total"`
	High   int `json:"high"`
	Normal int `json:"normal"`
	Low    int `json:"low"`
}

// handleDrillFunnel serves GET /api/drill/funnel?window=1h: the five numbers
// the 2027-01-01 outage audit measured, over the requested window. Read-only
// and session-gated like the review queue; the stage tracker half is the
// memoised payload, so a drill readout never becomes a synchronous tracker
// build.
func (s *Server) handleDrillFunnel(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UTC()
	window := drillFunnelDefaultWindow
	if raw := strings.TrimSpace(r.URL.Query().Get("window")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < drillFunnelMinWindow || d > drillFunnelMaxWindow {
			jsonError(w, "window must be a duration between 1m and 24h (default 1h), e.g. window=1h", http.StatusBadRequest)
			return
		}
		window = d
	}
	samples := timeline.DeriveSLASamples(s.LifecycleTimeline().Journeys(0))
	agg := timeline.AggregateSLAWindow(samples, window, now)
	resp := drillFunnelResponse{
		GeneratedAt: now,
		Window:      window.String(),
		WindowStart: now.Add(-window),
		Spans: drillFunnelSpans{
			ClaimLag:  agg.KickToStart,
			StartToPR: agg.StartToPR,
			PRToMerge: agg.PRToMerge,
		},
	}
	// Depth gauge: the review queue as the queue endpoint itself would see
	// it. Best effort — an unreadable review state omits the gauge rather
	// than failing the whole readout, so a drill can still read its spans.
	if snapshot, err := s.reviewQueueSnapshot(now); err == nil {
		rq := drillFunnelReviewQueue{Total: len(snapshot.Queue)}
		for _, e := range snapshot.Queue {
			switch e.Priority {
			case ghpkg.ReviewPriorityHigh:
				rq.High++
			case ghpkg.ReviewPriorityLow:
				rq.Low++
			default:
				rq.Normal++
			}
		}
		resp.ReviewQueue = &rq
	}
	// Park gauge: needs-decision rows off the memoised stage tracker, the
	// same payload /api/stage-tracker serves, counted the way its
	// waiting_on_human block classifies them.
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if tr := s.widgetTrackerPayload(r, status, now); tr != nil {
		parks := 0
		for _, it := range tr.WaitingOnHuman.Items {
			if it.Kind == waitKindNeedsDecision {
				parks++
			}
		}
		resp.NeedsDecisionParks = &parks
	}
	jsonResponse(w, resp)
}
