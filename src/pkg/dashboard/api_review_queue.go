package dashboard

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/review"
)

const (
	// reviewQueueDefaultLimit is the page size when ?limit is absent.
	reviewQueueDefaultLimit = 50
	// reviewQueueMaxLimit caps one page so a client cannot ask for an
	// unbounded response; larger queues are walked with ?offset.
	reviewQueueMaxLimit = 200
)

type reviewQueueHistoryStore struct {
	mu      sync.Mutex
	entries []ReviewQueueHistoryEntry
}

var reviewQueueHistoryByServer sync.Map

// ReviewQueueHistoryEntry is one priority-split review queue depth sample.
type ReviewQueueHistoryEntry struct {
	Timestamp int64 `json:"t"`
	Total     int   `json:"total"`
	High      int   `json:"high"`
	Normal    int   `json:"normal"`
	Low       int   `json:"low"`
}

// reviewQueueResponse is one page of the PR review queue.
type reviewQueueResponse struct {
	GeneratedAt time.Time `json:"generated_at"`
	SnapshotAt  time.Time `json:"snapshot_at,omitzero"`
	Total       int       `json:"total"`
	Limit       int       `json:"limit"`
	Offset      int       `json:"offset"`
	HasMore     bool      `json:"has_more"`
	// HiveHeld counts PRs past their stage dwell while waiting on the hive
	// (verdict pending, checks running). Non-zero means the reviewer lane
	// needs attention (hivecommons/hive#12534).
	HiveHeld int                       `json:"hive_held"`
	History  []ReviewQueueHistoryEntry `json:"history"`
	// Capacity is the reviewer headroom and throttle state, the same object
	// GET /api/review/capacity serves (hivecommons/hive#24895).
	Capacity reviewCapacity    `json:"capacity"`
	Items    []reviewQueueItem `json:"items"`
}

type reviewQueueItem struct {
	ghpkg.ReviewQueueEntry
	governor.FixerQueueStatus
	// RequiredReviewsSatisfied is true when every required review is recorded
	// for HeadSHA, the current head. RestackBound is true when the head is
	// about to be superseded, so a review of it would be wasted.
	RequiredReviewsSatisfied bool `json:"required_reviews_satisfied"`
	RestackBound             bool `json:"restack_bound"`
}

func (s *Server) governorFixerQueue() map[string]governor.FixerQueueStatus {
	if s == nil || s.deps == nil {
		return nil
	}
	return s.deps.Governor.FixerQueue()
}

// reviewQueueSnapshot is the one review-queue build. GET /api/review/queue,
// the gated reviewer route and the generic Clanker role-work surface
// (api_clanker_role_work.go) are all consumers, so the reviewer lane has
// exactly one queue implementation (hivecommons/hive#25060). The dispatch state
// is returned because the queue response reports review capacity from it.
type reviewQueueSnapshotResult struct {
	Queue      []ghpkg.ReviewQueueEntry
	Opts       ghpkg.ReviewQueueOptions
	SnapshotAt time.Time
	Dispatch   review.DispatchState
}

// reviewQueueOptions is the option set every review queue build of this
// server uses, for the whole queue (reviewQueueSnapshot) or for one entry
// (reviewQueueEntryFor), so the two cannot rank or stage a head differently.
func (s *Server) reviewQueueOptions(now time.Time, artifact review.Artifact, dispatch review.DispatchState) ghpkg.ReviewQueueOptions {
	opts := ghpkg.ReviewQueueOptions{
		Verdicts:     artifact,
		Dispatch:     dispatch,
		ChangedPaths: ghpkg.CachedPRChangedPaths,
		StageStore:   s.stageStoreOrShared(),
		Now:          now,
	}
	if s != nil && s.deps != nil && s.deps.Config != nil {
		opts.Org = s.deps.Config.Project.Org
		opts.CheckLimits = ghpkg.ReviewCheckLimits{Max: s.deps.Config.Review.EffectiveChecksMaxWait(), NoChecks: s.deps.Config.Review.EffectiveNoChecksWait()}
		opts.AIAuthor = s.deps.Config.EffectiveAIAuthor()
		opts.StageDwell = s.deps.Config.Governor.Labels.Stage.DwellOverrides()
		opts.StageStalledRequireQuiet = s.deps.Config.Governor.Labels.Stage.Stalled.RequireQuiet
		opts.PendingTTL = s.deps.Config.Review.PendingReviewTTL()
	}
	if s != nil && s.deps != nil {
		opts.AgentBlocked = reviewQueueAgentBlocked(s.deps.AgentMgr)
	}
	return opts
}

// reviewQueueAgentBlocked is the runtime counterpart of the planner's
// dispatch liveness rule. A retained pending row stops withholding farm work
// as soon as its assigned agent is known to be unable to finish it.
func reviewQueueAgentBlocked(mgr crux.Runtime) func(string) bool {
	if mgr == nil {
		return nil
	}
	return func(name string) bool {
		proc, err := mgr.GetStatusFast(name)
		return err == nil && proc != nil &&
			(proc.Paused || proc.State == crux.StatePaused ||
				proc.QuotaExhausted || proc.NeedsLogin)
	}
}

func (s *Server) reviewQueueSnapshot(now time.Time) (reviewQueueSnapshotResult, error) {
	artifact, dispatch, err := reviewQueueState(false)
	if err != nil {
		return reviewQueueSnapshotResult{}, err
	}
	return s.reviewQueueSnapshotFrom(now, artifact, dispatch), nil
}

// reviewQueueSnapshotFrom builds the queue from review state already read.
func (s *Server) reviewQueueSnapshotFrom(now time.Time, artifact review.Artifact, dispatch review.DispatchState) reviewQueueSnapshotResult {
	var out reviewQueueSnapshotResult
	opts := s.reviewQueueOptions(now, artifact, dispatch)
	actionable := s.reviewQueueListing()
	out.Queue = ghpkg.ReviewQueueFromActionable(actionable, opts)
	s.annotateSupersededReviewQueue(out.Queue, opts.Org, opts.Now)
	out.Opts = opts
	out.SnapshotAt = actionable.GeneratedAt
	out.Dispatch = dispatch
	return out
}

// reviewQueueListing is the listing the review queue and the reviewer lane are
// built from: the last cycle's, with what webhook deliveries have changed
// since (Dependencies.WithNewerPRs).
func (s *Server) reviewQueueListing() *ghpkg.ActionableResult {
	last := s.lastActionableForPRModels()
	if s == nil || s.deps == nil || s.deps.WithNewerPRs == nil {
		return last
	}
	if newer := s.deps.WithNewerPRs(last); newer != nil {
		return newer
	}
	return last
}

// handleReviewQueue serves GET /api/review/queue?limit=N&offset=M: every open
// PR in the governed repos, agent- or contributor-authored, in one ranked
// order (class, then confidence band, then CI, then age) with the reasons for
// each position (hivecommons/hive#9590). Paged like /api/v1/queue (#6537).
//
// It reads the last enumeration snapshot, the review verdict artifact and the
// stage store (stage annotations, and each row's freshest head), so a request
// never calls GitHub; the rank is recomputed on each request so a verdict
// recorded since the last eval cycle is reflected at once.
func (s *Server) handleReviewQueue(w http.ResponseWriter, r *http.Request) {
	limit, offset, err := reviewQueuePaging(r)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	snapshot, err := s.reviewQueueSnapshot(time.Now())
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	queue := snapshot.Queue
	history := s.recordReviewQueueHistory(queue, snapshot.Opts.Now)

	resp := reviewQueueResponse{
		GeneratedAt: snapshot.Opts.Now.UTC(),
		SnapshotAt:  snapshot.SnapshotAt,
		Total:       len(queue),
		Limit:       limit,
		Offset:      offset,
		History:     history,
		Capacity:    s.reviewCapacityNow(snapshot.Dispatch),
		Items:       []reviewQueueItem{},
	}
	for _, e := range queue {
		if e.Stage != nil && e.Stage.WaitingOnHive && e.Stage.PastDwell {
			resp.HiveHeld++
		}
	}
	if offset < len(queue) {
		end := offset + limit
		if end > len(queue) {
			end = len(queue)
		}
		fixers := s.governorFixerQueue()
		for _, entry := range queue[offset:end] {
			satisfied, restack := reviewQueueItemReadiness(entry)
			resp.Items = append(resp.Items, reviewQueueItem{
				ReviewQueueEntry:         entry,
				FixerQueueStatus:         fixers[ghpkg.ReviewQueueKey(entry.Repo, entry.Number)],
				RequiredReviewsSatisfied: satisfied,
				RestackBound:             restack,
			})
		}
	}
	resp.HasMore = offset+len(resp.Items) < len(queue)
	jsonResponse(w, resp)
}

type errReviewQueuePaging string

func (e errReviewQueuePaging) Error() string { return string(e) }

// reviewQueuePaging reads ?limit and ?offset with the same rules as
// handleAPIv1Queue, plus an upper bound on limit.
func reviewQueuePaging(r *http.Request) (limit, offset int, err error) {
	limit = reviewQueueDefaultLimit
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		n, convErr := strconv.Atoi(v)
		if convErr != nil || n <= 0 || n > reviewQueueMaxLimit {
			return 0, 0, errReviewQueuePaging("invalid limit: must be an integer between 1 and " + strconv.Itoa(reviewQueueMaxLimit))
		}
		limit = n
	}
	if v := strings.TrimSpace(r.URL.Query().Get("offset")); v != "" {
		n, convErr := strconv.Atoi(v)
		if convErr != nil || n < 0 {
			return 0, 0, errReviewQueuePaging("invalid offset: must be a non-negative integer")
		}
		offset = n
	}
	return limit, offset, nil
}

func (s *Server) recordReviewQueueHistory(queue []ghpkg.ReviewQueueEntry, now time.Time) []ReviewQueueHistoryEntry {
	if s == nil {
		return nil
	}
	entry := ReviewQueueHistoryEntry{Timestamp: now.UTC().UnixMilli(), Total: len(queue)}
	for _, item := range queue {
		switch item.Priority {
		case ghpkg.ReviewPriorityHigh:
			entry.High++
		case ghpkg.ReviewPriorityLow:
			entry.Low++
		default:
			entry.Normal++
		}
	}

	storeAny, _ := reviewQueueHistoryByServer.LoadOrStore(s, &reviewQueueHistoryStore{})
	store := storeAny.(*reviewQueueHistoryStore)
	store.mu.Lock()
	defer store.mu.Unlock()
	if n := len(store.entries); n > 0 && entry.Timestamp-store.entries[n-1].Timestamp < trendHistoryMinIntervalMs {
		store.entries[n-1] = entry
	} else {
		store.entries = append(store.entries, entry)
	}
	if len(store.entries) > trendHistoryMaxEntries {
		store.entries = store.entries[len(store.entries)-trendHistoryMaxEntries:]
	}
	out := make([]ReviewQueueHistoryEntry, len(store.entries))
	copy(out, store.entries)
	return out
}
