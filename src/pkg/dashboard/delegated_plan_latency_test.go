package dashboard

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/github"
)

// The "Let hive decide" preview answers fast: a row whose state is already on
// the board is answered with no forge call, a cold row is read with its
// forge reads side by side, and a slow forge is reported inside a budget
// instead of holding the dialog on a spinner.

const (
	// The board measured on a hosted hive on 2026-12-22: about 400 open
	// issues and 120 open pull requests over 16 repositories.
	planLatencyIssues = 400
	planLatencyPRs    = 120
	planLatencyRepos  = 16
	// planLatencyHead is PR #8's head on the fake forge and on the board.
	planLatencyHead = "feedfacefeedfacefeedfacefeedfacefeedface"
	// planLatencyRoundTrip is the simulated forge round trip of the timing
	// test. It is an assumption, not a measurement of api.github.com.
	planLatencyRoundTrip = 150 * time.Millisecond
	// planLatencyMinParallel is how many forge reads the gather must have
	// in flight at once for the test to call it parallel.
	planLatencyMinParallel = 4
	// planLatencyBoardFreshBound is the ceiling for a preview answered from
	// the board at the measured size; the handler itself takes microseconds.
	planLatencyBoardFreshBound = 250 * time.Millisecond
)

// planLatencyForge is a fake GitHub API for testorg/testrepo PR #8: a
// contributor's open PR whose head needs its status and check runs read. It
// counts every request, tracks how many were in flight at once, sleeps
// latency per request, and holds any request whose path ends in a gated
// suffix until release (or until the caller gives up). With failAll set,
// every request is answered with a 500 instead: a forge whose reads fail.
type planLatencyForge struct {
	t       *testing.T
	latency time.Duration
	failAll bool
	calls   atomic.Int64
	flying  atomic.Int64
	peak    atomic.Int64
	// busy sums the time every answered request spent in the forge: the
	// sequential cost of the reads as this runner actually served them,
	// not as the test nominalised them.
	busy    atomic.Int64
	mu      sync.Mutex
	paths   []string
	gated   map[string]chan struct{}
	delayed map[string]time.Duration
}

func (f *planLatencyForge) gate(suffix string) (release func()) {
	ch := make(chan struct{})
	f.mu.Lock()
	if f.gated == nil {
		f.gated = map[string]chan struct{}{}
	}
	f.gated[suffix] = ch
	f.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

// delay answers every request whose path ends in suffix only after d, the way
// a loaded runner can answer a read nobody holds.
func (f *planLatencyForge) delay(suffix string, d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.delayed == nil {
		f.delayed = map[string]time.Duration{}
	}
	f.delayed[suffix] = d
}

func (f *planLatencyForge) count(suffix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.paths {
		if strings.HasSuffix(p, suffix) {
			n++
		}
	}
	return n
}

func (f *planLatencyForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	f.calls.Add(1)
	now := f.flying.Add(1)
	defer f.flying.Add(-1)
	for {
		peak := f.peak.Load()
		if now <= peak || f.peak.CompareAndSwap(peak, now) {
			break
		}
	}
	path := r.URL.Path
	f.mu.Lock()
	f.paths = append(f.paths, r.Method+" "+path)
	var hold chan struct{}
	for suffix, ch := range f.gated {
		if strings.HasSuffix(path, suffix) {
			hold = ch
		}
	}
	var wait time.Duration
	for suffix, d := range f.delayed {
		if strings.HasSuffix(path, suffix) {
			wait = d
		}
	}
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	if wait > 0 {
		select {
		case <-time.After(wait):
		case <-r.Context().Done():
			return
		}
	}
	if f.failAll {
		f.busy.Add(int64(time.Since(start)))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"server error"}`))
		return
	}
	if f.latency > 0 {
		// The simulated round trip gives up with the caller's request, the
		// way a real forge connection does: a client that walked away does
		// not keep a read in flight.
		select {
		case <-time.After(f.latency):
		case <-r.Context().Done():
			return
		}
	}
	// What this read cost as the runner served it — hold, delay and round
	// trip, so not purely a round trip — recorded before any answer leaves
	// the forge: summed over every answered read it is the sequential cost
	// of the reads (a read its caller gave up on costs nothing). The
	// latency test uses it only as a coarse baseline, not a ratio: a
	// loaded runner stretches the wall clock outside the forge — dial,
	// goroutine wake-up, JSON decode — where this sum cannot see it
	// (hivecommons/hive#29569).
	f.busy.Add(int64(time.Since(start)))
	w.Header().Set("Content-Type", "application/json")
	author := map[string]any{"login": "someone", "type": "User"}
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/graphql"):
		// A GraphQL read (the closing-PR lookup): nothing to report.
		http.NotFound(w, r)
	case r.Method != http.MethodGet:
		// The preview writes nothing; a write here is a test failure.
		f.t.Errorf("the preview wrote to the forge: %s %s", r.Method, path)
		http.NotFound(w, r)
	case strings.HasSuffix(path, "/issues/8"):
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 8, "state": "open", "title": "Fix the widget", "labels": []any{}, "pull_request": map[string]any{"url": "x"}, "user": author})
	case strings.HasSuffix(path, "/pulls/8"):
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 8, "state": "open", "title": "Fix the widget", "user": author,
			"labels":    []map[string]string{{"name": "stage/085-needs-decision"}, {"name": "needs-human"}},
			"mergeable": true, "mergeable_state": "blocked", "maintainer_can_modify": true, "created_at": "2026-10-01T00:00:00Z",
			"head": map[string]any{"sha": planLatencyHead, "ref": "fix", "repo": map[string]any{"full_name": "testorg/testrepo"}},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "testorg/testrepo"}}})
	case strings.HasSuffix(path, "/commits/"+planLatencyHead+"/status"):
		_, _ = w.Write([]byte(`{"state":"success","statuses":[{"context":"ci/test","state":"success"}]}`))
	case strings.HasSuffix(path, "/commits/"+planLatencyHead+"/check-runs"):
		_, _ = w.Write([]byte(`{"total_count":0,"check_runs":[]}`))
	case strings.HasSuffix(path, "/pulls/8/files"):
		_, _ = w.Write([]byte(`[{"filename":"pkg/widget/widget.go","status":"modified"}]`))
	case strings.Contains(path, "/collaborators/"):
		_, _ = w.Write([]byte(`{"permission":"read"}`))
	default:
		// Commits, comments, reviews, review comments, the timeline: none.
		_, _ = w.Write([]byte(`[]`))
	}
}

// planLatencyBoard is a status snapshot of the measured size that lists
// testorg/testrepo#8 with the given labels and updated_at.
func planLatencyBoard(labels []string, head string, updated time.Time) *StatusPayload {
	st := &StatusPayload{}
	for r := 0; r < planLatencyRepos; r++ {
		st.Repos = append(st.Repos, FrontendRepo{Full: fmt.Sprintf("testorg/repo%d", r)})
	}
	st.Repos[0].Full = "testorg/testrepo"
	for i := 0; i < planLatencyIssues; i++ {
		repo := &st.Repos[i%planLatencyRepos]
		repo.ActionableIssues = append(repo.ActionableIssues, github.Issue{Number: 1000 + i, Title: "an issue", Labels: []string{"kind/bug"}})
	}
	for i := 1; i < planLatencyPRs; i++ {
		repo := &st.Repos[i%planLatencyRepos]
		repo.OpenPrs = append(repo.OpenPrs, FrontendPR{PullRequest: github.PullRequest{Number: 5000 + i, Title: "a pr", Author: "hive[bot]", HeadSHA: fmt.Sprintf("%040d", i)}})
	}
	st.Repos[0].OpenPrs = append(st.Repos[0].OpenPrs, FrontendPR{PullRequest: github.PullRequest{Number: 8, Title: "Fix the widget", Author: "someone", HeadSHA: head, Labels: labels, UpdatedAt: updated, MergeableState: "blocked", CIStatus: "success"}})
	return st
}

func newPlanLatencyServer(t *testing.T, forge *planLatencyForge) *Server {
	t.Helper()
	forge.t = t
	ghSrv := httptest.NewServer(forge)
	t.Cleanup(ghSrv.Close)
	srv := newDelegatedServer(t, &repoItemDecisionMock{})
	srv.deps.GHClient = github.NewClient("token", "testorg", []string{"testrepo"}, slog.Default(), ghSrv.URL)
	srv.deps.GHClient.SetAppBotLogin("hive[bot]")
	srv.deps.GHClient.SetPRDetailTTLFunc(func() time.Duration { return 0 })
	srv.status = planLatencyBoard(planLatencyLabels, planLatencyHead, planLatencyUpdated)
	return srv
}

var (
	planLatencyLabels  = []string{"stage/085-needs-decision", "needs-human"}
	planLatencyUpdated = time.Date(2026, 12, 22, 7, 0, 0, 0, time.UTC)
	// planLatencyOwner is a verified owner: no permission lookup of its own.
	planLatencyOwner = map[string]string{"X-Hive-Role": "owner", ownerRoleVerifiedHeader: "true"}
)

const planLatencyBody = `{"type":"pr","reason":"needs-decision","caption":"needs a decision","head":"` + planLatencyHead + `"}`

// agePlanCache moves every cached preview and remembered gather failure
// back in time by d.
func agePlanCache(srv *Server, d time.Duration) {
	c := &srv.delegatedJobs.plans
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.entries {
		e.at = e.at.Add(-d)
		c.entries[k] = e
	}
	for k, rec := range c.failures {
		rec.at = rec.at.Add(-d)
		c.failures[k] = rec
	}
}

// waitPlanFlights waits until no preview gather is in flight.
func waitPlanFlights(t *testing.T, srv *Server) {
	t.Helper()
	testutil.Eventually(t, 10*time.Second, func() bool {
		c := &srv.delegatedJobs.plans
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.flights) == 0
	}, "a preview gather is still in flight")
}

func planTiming(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	got := w.Header().Get("Server-Timing")
	_, rest, ok := strings.Cut(got, `desc="`)
	desc, _, ok2 := strings.Cut(rest, `"`)
	if !ok || !ok2 {
		t.Fatalf("Server-Timing = %q", got)
	}
	return desc
}

// A row whose state is already on the board is answered from the plan the
// hive computed for that state: no forge call, however long ago the row's
// options were revealed, until the board shows the row changed (a push, a
// label) or the plan is older than delegatedPlanBoardTTL.
func TestDelegatedPlanFreshBoardRowMakesNoForgeCall(t *testing.T) {
	forge := &planLatencyForge{}
	srv := newPlanLatencyServer(t, forge)

	first := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planLatencyOwner)
	if first.Code != http.StatusOK || planTiming(t, first) != delegatedPlanCacheMiss {
		t.Fatalf("first preview code=%d timing=%q body=%s", first.Code, first.Header().Get("Server-Timing"), first.Body.String())
	}
	cold := forge.calls.Load()
	if cold == 0 {
		t.Fatal("the first preview must read the item from the forge")
	}

	// Two minutes later (well past the 45s the answer used to be kept for)
	// the board still shows the row as it was read.
	agePlanCache(srv, 2*time.Minute)
	again := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planLatencyOwner)
	if again.Code != http.StatusOK || planTiming(t, again) != delegatedPlanCacheHit {
		t.Fatalf("board-fresh preview code=%d timing=%q", again.Code, again.Header().Get("Server-Timing"))
	}
	if got := forge.calls.Load() - cold; got != 0 {
		t.Fatalf("a preview of a row with fresh board state made %d forge call(s): %v", got, forge.paths[cold:])
	}
	if again.Body.String() != first.Body.String() {
		t.Fatalf("the board-fresh preview differs from the one computed:\n%s\n%s", first.Body.String(), again.Body.String())
	}

	// Each change the board can show is a new plan, read from the forge.
	changes := map[string]*StatusPayload{
		"a new label":     planLatencyBoard(append(append([]string(nil), planLatencyLabels...), "hold"), planLatencyHead, planLatencyUpdated),
		"a new head":      planLatencyBoard(planLatencyLabels, strings.Repeat("ab", 20), planLatencyUpdated),
		"a new update":    planLatencyBoard(planLatencyLabels, planLatencyHead, planLatencyUpdated.Add(time.Minute)),
		"the row is gone": {},
	}
	for name, board := range changes {
		// Restore the cached plan for the unchanged board, then change it.
		srv.status = planLatencyBoard(planLatencyLabels, planLatencyHead, planLatencyUpdated)
		srv.delegatedJobs.plans.forget("testorg/testrepo", 8)
		postDelegatedPlan(t, srv, 8, "", planLatencyBody, planLatencyOwner)
		agePlanCache(srv, 2*time.Minute)
		srv.status = board
		before := forge.calls.Load()
		w := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planLatencyOwner)
		if w.Code != http.StatusOK || planTiming(t, w) != delegatedPlanCacheMiss || forge.calls.Load() == before {
			t.Errorf("%s: code=%d timing=%q forge calls=%d, want a fresh read", name, w.Code, w.Header().Get("Server-Timing"), forge.calls.Load()-before)
		}
	}

	// An unchanged row is still re-read once its plan is older than the
	// board TTL: what the board cannot show is bounded by it.
	srv.status = planLatencyBoard(planLatencyLabels, planLatencyHead, planLatencyUpdated)
	srv.delegatedJobs.plans.forget("testorg/testrepo", 8)
	postDelegatedPlan(t, srv, 8, "", planLatencyBody, planLatencyOwner)
	agePlanCache(srv, delegatedPlanBoardTTL)
	before := forge.calls.Load()
	if w := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planLatencyOwner); planTiming(t, w) != delegatedPlanCacheMiss || forge.calls.Load() == before {
		t.Fatalf("a plan past the board TTL was served: %q", w.Header().Get("Server-Timing"))
	}
}

// The cache entry's lifetime follows the board: long while the row is
// unchanged, none once it changed, the short TTL when there is no board row
// on either side.
func TestDelegatedPlanCacheEntryTTLFollowsBoard(t *testing.T) {
	for _, tc := range []struct {
		name          string
		stored, asked string
		want          time.Duration
	}{
		{"unchanged row", "a", "a", delegatedPlanBoardTTL},
		{"changed row", "a", "b", 0},
		{"row left the board", "a", "", delegatedPlanCacheTTL},
		{"row was not on the board", "", "a", delegatedPlanCacheTTL},
		{"no board row", "", "", delegatedPlanCacheTTL},
	} {
		if got := (delegatedPlanCacheEntry{board: tc.stored}).ttl(tc.asked); got != tc.want {
			t.Errorf("%s: ttl = %v, want %v", tc.name, got, tc.want)
		}
	}
	var c delegatedPlanCache
	now := time.Date(2026, 12, 22, 7, 0, 0, 0, time.UTC)
	c.putFor("k", "a", &delegatedDecisionPlan{Number: 1}, now)
	if _, ok := c.getFor("k", "a", now.Add(delegatedPlanBoardTTL-time.Second)); !ok {
		t.Fatal("an unchanged row's plan must be served inside the board TTL")
	}
	if _, ok := c.getFor("k", "b", now.Add(time.Second)); ok {
		t.Fatal("a changed row's plan must not be served, however young")
	}
	if _, ok := c.getFor("k", "a", now.Add(time.Second)); ok {
		t.Fatal("a plan dropped for a changed row must stay dropped")
	}
}

// A gather that was still reading when a decision was recorded does not put
// its plan back: the plan describes the item before the decision.
func TestDelegatedPlanCacheKeepDropsPlanForgottenMidGather(t *testing.T) {
	var c delegatedPlanCache
	now := time.Date(2026, 12, 22, 7, 0, 0, 0, time.UTC)
	plan := &delegatedDecisionPlan{Number: 8}
	key := delegatedPlanCacheKey("o/r", 8, "pr", false, delegatedDecisionRequest{Head: "h"})
	epoch := c.epoch("o/r", 8)
	if !c.keep("o/r", 8, epoch, key, "a", plan, now) {
		t.Fatal("a plan nothing overtook must be kept")
	}
	if _, ok := c.getFor(key, "a", now); !ok {
		t.Fatal("the kept plan is not served")
	}
	c.forget("o/r", 8)
	if c.keep("o/r", 8, epoch, key, "a", plan, now) {
		t.Fatal("a plan read before the item was forgotten must not be kept")
	}
	if _, ok := c.getFor(key, "a", now); ok {
		t.Fatal("a pre-decision plan was served after the decision")
	}
	// Another item's forget does not touch this one, and a gather that
	// starts after the forget is kept.
	c.forget("o/r", 9)
	if !c.keep("o/r", 8, c.epoch("o/r", 8), key, "a", plan, now) {
		t.Fatal("a plan read after the forget must be kept")
	}
}

// A forge slower than decisions.delegate.preview_budget is reported inside
// the budget (here to a prefetch, which the board never answers) as a
// retryable "slow" failure the Ingress leaves alone; the
// gather goes on, and the request that follows gets its answer without a
// second read of the item.
func TestDelegatedPlanSlowForgeAnswersInsideBudget(t *testing.T) {
	forge := &planLatencyForge{}
	srv := newPlanLatencyServer(t, forge)
	srv.deps.Config.Decisions.Delegate.PreviewBudget = "60ms"
	release := forge.gate("/pulls/8/reviews")
	t.Cleanup(release)

	// A prefetch: a click on this row would be answered from the board
	// meanwhile (TestDelegatedPlanSlowReadIsAnsweredFromTheBoard).
	start := time.Now()
	slow := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planBoardHeaders(true))
	elapsed := time.Since(start)
	if slow.Code != http.StatusFailedDependency {
		t.Fatalf("slow preview code=%d body=%s, want 424 (never 502/503, which the hosted Ingress replaces)", slow.Code, slow.Body.String())
	}
	var failure delegatedPlanFailure
	if err := json.Unmarshal(slow.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if failure.OK || failure.Reason != delegatedPlanReasonSlow || !failure.Retryable || failure.Hint == "" || !strings.Contains(failure.Error, "testorg/testrepo#8") {
		t.Fatalf("failure = %+v", failure)
	}
	if got := slow.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q", got)
	}
	if planTiming(t, slow) != delegatedPlanCacheSlow {
		t.Fatalf("Server-Timing = %q", slow.Header().Get("Server-Timing"))
	}
	// The held read would have kept the request open until released; the
	// budget answered instead. The bound is loose for a loaded CI runner.
	if elapsed > 5*time.Second {
		t.Fatalf("the slow answer took %v with a 60ms budget", elapsed)
	}

	// A second request while the gather is still reading joins it instead
	// of starting another: the item is read once. The wait note fires once
	// the request is waiting on the gather, so the gate opens under a
	// request that has already joined it — releasing before the join would
	// let the request find the finished plan instead of the flight. Its
	// budget is raised so the reads the gather still makes after the
	// release cannot outlast it on a loaded runner; the config cannot be
	// written for that, since the gather still reading would race the
	// write, so the override is set before the request starts.
	joinedNote, prevNote := make(chan struct{}), delegatedPlanWaitNote
	var once sync.Once
	delegatedPlanWaitNote = func(joinedFlight bool) {
		if joinedFlight {
			once.Do(func() { close(joinedNote) })
		}
	}
	delegatedPlanBudgetOverride = 10 * time.Second
	t.Cleanup(func() { delegatedPlanBudgetOverride = 0 })
	joined := make(chan *httptest.ResponseRecorder, 1)
	go func() { joined <- postDelegatedPlan(t, srv, 8, "", planLatencyBody, planLatencyOwner) }()
	<-joinedNote
	release()
	w := <-joined
	delegatedPlanWaitNote = prevNote
	delegatedPlanBudgetOverride = 0
	if w.Code != http.StatusOK || planTiming(t, w) != delegatedPlanCacheJoin {
		t.Fatalf("joined preview code=%d timing=%q body=%s", w.Code, w.Header().Get("Server-Timing"), w.Body.String())
	}
	waitPlanFlights(t, srv)
	if n := forge.count("/pulls/8"); n != 1 {
		t.Fatalf("the PR was read %d times for one gather", n)
	}
	// And the answer was kept: the next request makes no forge call.
	before := forge.calls.Load()
	if w := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planLatencyOwner); w.Code != http.StatusOK || planTiming(t, w) != delegatedPlanCacheHit || forge.calls.Load() != before {
		t.Fatalf("after the gather: code=%d timing=%q forge calls=%d", w.Code, w.Header().Get("Server-Timing"), forge.calls.Load()-before)
	}
}

// An optional signal that does not answer inside its own bound does not hold
// the preview: the plan comes back without it, says which signal it did not
// read, and is not kept, so the next request reads it again.
func TestDelegatedPlanSlowOptionalSignalIsMarkedUnread(t *testing.T) {
	prev := delegatedPlanOptionalReadTimeout
	delegatedPlanOptionalReadTimeout = time.Second
	t.Cleanup(func() { delegatedPlanOptionalReadTimeout = prev })

	forge := &planLatencyForge{}
	srv := newPlanLatencyServer(t, forge)
	release := forge.gate("/pulls/8/files")
	t.Cleanup(release)
	// The permission read is slow too, but inside the bound.
	forge.delay("/collaborators/someone/permission", 300*time.Millisecond)

	w := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planLatencyOwner)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var plan delegatedDecisionPlan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Would == "" || !strings.Contains(plan.Unchecked, "Not read in time: "+delegatedUnreadFiles) {
		t.Fatalf("plan = %+v, want a decision that names the unread signal", plan)
	}
	if strings.Contains(plan.Unchecked, delegatedUnreadPermission) {
		t.Fatalf("the permission was read in time: %q", plan.Unchecked)
	}
	// Not kept: once the files answer, the next preview reads them and
	// carries no such caveat.
	release()
	before := forge.calls.Load()
	w = postDelegatedPlan(t, srv, 8, "", planLatencyBody, planLatencyOwner)
	if planTiming(t, w) != delegatedPlanCacheMiss || forge.calls.Load() == before {
		t.Fatalf("a plan with an unread signal was served from the cache: %q", w.Header().Get("Server-Timing"))
	}
	plan = delegatedDecisionPlan{}
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plan.Unchecked, "Not read in time") {
		t.Fatalf("Unchecked = %q after the files were read", plan.Unchecked)
	}
}

func TestDelegatedPlanUncheckedWith(t *testing.T) {
	if got := delegatedPlanUncheckedWith("caveat", nil); got != "caveat" {
		t.Fatalf("no unread signal must leave the caveat alone: %q", got)
	}
	if got := delegatedPlanUncheckedWith("", []string{"a", "b"}); !strings.HasPrefix(got, "Not read in time: a, b.") {
		t.Fatalf("got %q", got)
	}
	if got := delegatedPlanUncheckedWith("caveat.", []string{"a"}); !strings.HasPrefix(got, "caveat. Not read in time: a.") {
		t.Fatalf("got %q", got)
	}
}

// At the measured board size (400 issues, 120 PRs) with a 150ms forge round
// trip: a cold preview reads the forge side by side — many reads in flight
// at once, and done sooner than serving them one after another — and a
// preview of a row whose state is on the board takes no forge call and
// answers at once.
func TestDelegatedPlanLatencyAtBoardSize(t *testing.T) {
	forge := &planLatencyForge{latency: planLatencyRoundTrip}
	srv := newPlanLatencyServer(t, forge)

	start := time.Now()
	cold := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planLatencyOwner)
	coldTook := time.Since(start)
	if cold.Code != http.StatusOK {
		t.Fatalf("cold preview code=%d body=%s", cold.Code, cold.Body.String())
	}
	calls := forge.calls.Load()
	// The peak check is the structural parallelism proof; the wall-clock
	// check is only a coarse upper bound, as in #27948: the preview must
	// beat serving the reads one after another, not a fraction of it,
	// because a loaded runner stretches the wall clock outside the forge
	// where served cannot see it (hivecommons/hive#29569).
	served := time.Duration(forge.busy.Load())
	t.Logf("cold preview: %d forge calls, peak %d in flight, %v (one after another: %v)", calls, forge.peak.Load(), coldTook.Round(time.Millisecond), served)
	if peak := forge.peak.Load(); peak < planLatencyMinParallel {
		t.Fatalf("the gather had at most %d forge reads in flight, want at least %d", peak, planLatencyMinParallel)
	}
	if coldTook >= served {
		t.Fatalf("cold preview took %v for %d forge calls the forge served in %v: no better than one after another", coldTook, calls, served)
	}

	agePlanCache(srv, 2*time.Minute)
	start = time.Now()
	warm := postDelegatedPlan(t, srv, 8, "", planLatencyBody, planLatencyOwner)
	warmTook := time.Since(start)
	t.Logf("board-fresh preview: %v, %d forge calls", warmTook.Round(time.Microsecond), forge.calls.Load()-calls)
	if warm.Code != http.StatusOK || forge.calls.Load() != calls {
		t.Fatalf("board-fresh preview code=%d forge calls=%d", warm.Code, forge.calls.Load()-calls)
	}
	if warmTook > planLatencyBoardFreshBound {
		t.Fatalf("board-fresh preview took %v at %d issues / %d PRs, want under %v", warmTook, planLatencyIssues, planLatencyPRs, planLatencyBoardFreshBound)
	}
}
