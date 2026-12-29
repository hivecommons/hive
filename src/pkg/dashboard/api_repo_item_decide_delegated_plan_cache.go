package dashboard

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The "Let hive decide" preview cache and its single-flight gather.
//
// The preview reads the item live from the forge: before this file's
// change, eight to fourteen round trips one after another, each through the
// shared pacer. Its answer was kept for delegatedPlanCacheTTL (45s) only, so
// an owner who revealed a row's options and pressed the button a minute
// later paid for the whole gather again, and a second request for the same
// row started a second gather beside the first.
//
// Two things change that. A cached plan now stays good for as long as the
// board still shows the row in the state the plan was computed from (head,
// labels, mergeability, CI, updated_at and the recorded stage reason), up to
// delegatedPlanBoardTTL: a row whose state is already on the board is
// answered from memory with no forge call. And every request for one key
// joins one gather (delegatedPlanFlights), which runs detached from the
// request and fills the cache even when the request that started it has
// already been told "still reading" (decisions.delegate.preview_budget).

// delegatedPlanCacheKey is (repo, number, type, head, request): every
// input planDelegatedDecision reads from the request, plus the caller's
// merge role (it decides the merge alternatives). Chosen and Force never
// reach a plan.
func delegatedPlanCacheKey(repo string, number int, itemType string, mergerRole bool, req delegatedDecisionRequest) string {
	parts := []string{delegatedJobKey(repo, number), itemType, strings.TrimSpace(req.Head), strconv.FormatBool(mergerRole), req.Reason, req.Caption, req.SentinelReason}
	for _, n := range req.PRs {
		parts = append(parts, strconv.Itoa(n))
	}
	return strings.Join(parts, "\x00")
}

const (
	// delegatedPlanBoardTTL bounds how long a cached preview is served while
	// the board row it was computed from is unchanged. The board fingerprint
	// catches a push, a label, a review or a comment (updated_at) and a CI
	// change; what it cannot see (a competing PR's checks, the claims ledger)
	// is bounded by this, and the decision itself always re-reads the item
	// before it acts.
	delegatedPlanBoardTTL = 5 * time.Minute
	// delegatedPlanGatherTimeout bounds one detached gather, retries and
	// pacing waits included, so a stalled forge read cannot hold a flight
	// (and the key's later requests) forever.
	delegatedPlanGatherTimeout = 60 * time.Second
	// delegatedPlanFailureMemory is how long the terminal failure of an
	// item's last gather answers asks that arrive after it: long enough
	// that a Retry loop (and the SPA's 30s prefetch) meets the reason
	// instead of another "still reading", short enough that a transient
	// failure does not mask a read that has since recovered. A quota
	// refusal stands for its own named wait instead
	// (recordDelegatedPlanGatherFailure).
	delegatedPlanFailureMemory = 2 * delegatedPlanGatherTimeout
	// delegatedPlanForgottenMax caps the per-item forget counters.
	delegatedPlanForgottenMax = 4096
)

type delegatedPlanCacheEntry struct {
	plan *delegatedDecisionPlan
	at   time.Time
	// board is the row's board fingerprint when the plan was computed; ""
	// when the row was not on the board.
	board string
}

// ttl is how long the entry may be served to a request that sees board:
// the long window while the row is unchanged, nothing once it changed, and
// the short window when either side has no board row to compare.
func (e delegatedPlanCacheEntry) ttl(board string) time.Duration {
	switch {
	case e.board == "" || board == "":
		return delegatedPlanCacheTTL
	case e.board == board:
		return delegatedPlanBoardTTL
	default:
		return 0
	}
}

// delegatedPlanFailureRecord is the terminal failure of an item's last
// preview gather. A gather that outlives its requester's preview budget
// fails with nobody watching — the request was already answered "still
// reading" and the flight is gone by the next ask — so without this record
// the failure is invisible and every later ask repeats the same failed
// reads (hivecommons/hive#27823).
type delegatedPlanFailureRecord struct {
	err      error
	attempts int
	at       time.Time
	// stands is how long from at the record answers: the quota wait for a
	// quota refusal, delegatedPlanFailureMemory otherwise.
	stands time.Duration
}

// recordFailure keeps the terminal failure of repo#number's last gather.
func (c *delegatedPlanCache) recordFailure(repo string, number int, err error, attempts int, stands time.Duration, now time.Time) {
	if err == nil || stands <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failures == nil {
		c.failures = make(map[string]delegatedPlanFailureRecord)
	}
	c.failures[delegatedJobKey(repo, number)] = delegatedPlanFailureRecord{err: err, attempts: attempts, at: now, stands: stands}
}

// failure returns repo#number's standing failure record: the last gather's
// terminal failure, still inside its window.
func (c *delegatedPlanCache) failure(repo string, number int, now time.Time) (delegatedPlanFailureRecord, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := delegatedJobKey(repo, number)
	rec, ok := c.failures[key]
	if !ok {
		return rec, false
	}
	if now.Sub(rec.at) >= rec.stands {
		delete(c.failures, key)
		return rec, false
	}
	return rec, true
}

// delegatedPlanCache is the bounded cache of previews, with the gathers in
// flight for keys it does not hold yet.
type delegatedPlanCache struct {
	mu      sync.Mutex
	entries map[string]delegatedPlanCacheEntry
	flights map[string]*delegatedPlanFlight
	// failures is the last gather's terminal failure per item
	// (delegatedJobKey), so an ask that arrives after a doomed gather
	// ended is answered with its reason instead of a repeat.
	failures map[string]delegatedPlanFailureRecord
	// forgotten counts forget calls per item (delegatedJobKey): a gather
	// that was reading when a decision was recorded must not put its
	// pre-decision plan back (keep).
	forgotten map[string]uint64
}

// get is getFor with no board row: the short TTL.
func (c *delegatedPlanCache) get(key string, now time.Time) (*delegatedDecisionPlan, bool) {
	return c.getFor(key, "", now)
}

// getFor returns the cached plan for key when it is still good for a row
// whose board fingerprint is board.
func (c *delegatedPlanCache) getFor(key, board string, now time.Time) (*delegatedDecisionPlan, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if now.Sub(e.at) >= e.ttl(board) {
		delete(c.entries, key)
		return nil, false
	}
	return e.plan, true
}

// put is putFor with no board row.
func (c *delegatedPlanCache) put(key string, plan *delegatedDecisionPlan, now time.Time) {
	c.putFor(key, "", plan, now)
}

// putFor stores plan as computed from a row whose board fingerprint was
// board, dropping expired entries and, at the cap, the oldest.
func (c *delegatedPlanCache) putFor(key, board string, plan *delegatedDecisionPlan, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.putForLocked(key, board, plan, now)
}

// putForLocked is putFor with c.mu already held.
func (c *delegatedPlanCache) putForLocked(key, board string, plan *delegatedDecisionPlan, now time.Time) {
	if c.entries == nil {
		c.entries = make(map[string]delegatedPlanCacheEntry)
	}
	for k, e := range c.entries {
		if now.Sub(e.at) >= e.ttl(e.board) {
			delete(c.entries, k)
		}
	}
	for len(c.entries) >= delegatedPlanCacheMax {
		oldest, at := "", now
		for k, e := range c.entries {
			if oldest == "" || e.at.Before(at) {
				oldest, at = k, e.at
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[key] = delegatedPlanCacheEntry{plan: plan, at: now, board: board}
}

// forget drops every cached preview of repo#number and marks the item so a
// gather still reading it does not put one back.
func (c *delegatedPlanCache) forget(repo string, number int) {
	prefix := delegatedJobKey(repo, number) + "\x00"
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.forgotten == nil || len(c.forgotten) >= delegatedPlanForgottenMax {
		// Starting over only makes a gather in flight for some other item
		// drop its plan once; the next request reads it again.
		c.forgotten = make(map[string]uint64)
	}
	c.forgotten[delegatedJobKey(repo, number)]++
	delete(c.failures, delegatedJobKey(repo, number))
	for k := range c.entries {
		if strings.HasPrefix(k, prefix) {
			delete(c.entries, k)
		}
	}
}

// epoch is how many times repo#number's previews have been forgotten; a
// gather notes it before it reads and hands it to keep.
func (c *delegatedPlanCache) epoch(repo string, number int) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.forgotten[delegatedJobKey(repo, number)]
}

// keep is putFor for a gather that started at epoch: the plan is dropped
// instead when the item's previews were forgotten while it was reading (a
// decision was recorded), so a plan from before the decision is never
// served after it. It reports whether the plan was kept. The epoch check
// and the store hold the lock together: a forget landing between two
// separate acquisitions could otherwise slip a pre-decision plan back in
// for the whole board TTL.
func (c *delegatedPlanCache) keep(repo string, number int, epoch uint64, key, board string, plan *delegatedDecisionPlan, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.forgotten[delegatedJobKey(repo, number)] != epoch {
		return false
	}
	// A read that succeeded ends any failure the item's earlier gather
	// recorded: the item reads fine again.
	delete(c.failures, delegatedJobKey(repo, number))
	c.putForLocked(key, board, plan, now)
	return true
}

// delegatedPlanFlight is one gather in flight: done closes when plan,
// attempts and err are set; started is when it began.
type delegatedPlanFlight struct {
	done     chan struct{}
	started  time.Time
	plan     *delegatedDecisionPlan
	attempts int
	err      error
}

// flight returns the gather in flight for key, starting run on its own
// goroutine when there is none. joined is true for a caller that found one
// already running. run must not depend on the caller's request: it outlives
// a caller whose budget ran out.
func (c *delegatedPlanCache) flight(key string, run func() (*delegatedDecisionPlan, int, error)) (f *delegatedPlanFlight, joined bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f, ok := c.flights[key]; ok {
		return f, true
	}
	if c.flights == nil {
		c.flights = make(map[string]*delegatedPlanFlight)
	}
	f = &delegatedPlanFlight{done: make(chan struct{}), started: time.Now()}
	c.flights[key] = f
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				// The gather runs detached from any request, so
				// net/http no longer absorbs its panic: recover it
				// here or it takes the whole dashboard down
				// (runReposRescan guards the same hazard). The
				// requests joined to this flight see the failure;
				// the next request reads the item again.
				f.err = fmt.Errorf("plan gather panicked: %v", rec)
			}
			c.mu.Lock()
			delete(c.flights, key)
			c.mu.Unlock()
			close(f.done)
		}()
		f.plan, f.attempts, f.err = run()
	}()
	return f, false
}

// delegatedPlanBoardState is the fingerprint of repoFull#number as the board
// (the latest status snapshot and the stage store) shows it: everything the
// row carries that a preview is computed from. "" when the snapshot does not
// list the item, which keeps the short TTL.
func (s *Server) delegatedPlanBoardState(repoFull string, number int) string {
	var parts []string
	if pr, ok := s.delegatedSnapshotPR(repoFull, number); ok {
		labels := append([]string(nil), pr.Labels...)
		sort.Strings(labels)
		parts = []string{"pr", pr.HeadSHA, strings.Join(labels, ","), pr.MergeableState, string(pr.Mergeable), pr.CIStatus,
			strconv.FormatBool(pr.Draft), pr.State, pr.BodyDigest, pr.UpdatedAt.UTC().Format(time.RFC3339Nano)}
	} else if issue, ok := s.delegatedSnapshotIssue(repoFull, number); ok {
		labels := append([]string(nil), issue.Labels...)
		sort.Strings(labels)
		parts = []string{"issue", strings.Join(labels, ","), issue.State, issue.Title, issue.Body, issue.UpdatedAt.UTC().Format(time.RFC3339Nano)}
	} else {
		return ""
	}
	if rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(repoFull, number)); ok {
		parts = append(parts, rec.Stage.Label(), rec.Reason, rec.TakeoverClock().Head)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// delegatedSnapshotIssue is repoFull#number as the latest status snapshot
// enumerated it (actionable or held).
func (s *Server) delegatedSnapshotIssue(repoFull string, number int) (github.Issue, bool) {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	if s.status == nil {
		return github.Issue{}, false
	}
	for _, repo := range s.status.Repos {
		if !strings.EqualFold(overviewRepoName(repo), repoFull) && !strings.EqualFold(repo.Full, repoFull) {
			continue
		}
		for _, held := range []bool{false, true} {
			for _, issue := range frontendRepoIssues(repo, held) {
				if issue.Number == number {
					return issue, true
				}
			}
		}
	}
	return github.Issue{}, false
}
