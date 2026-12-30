package prgate

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// These tests pin the backstop under load (hivecommons/hive#26208): one slow
// head used to use up the sweep's single context, and every later head then
// failed its status read on an already-expired deadline, sweep after sweep.

// loadHeadTimeout is the per-head deadline. A healthy head must finish well
// inside it even on a loaded -race runner (hivecommons/hive#28403: 40ms let a
// descheduled healthy head expire before its post); only the deliberately
// stuck head is meant to wait it out.
const loadHeadTimeout = 400 * time.Millisecond

func loadGate(api *sweepAPI, workers int) *Gate {
	g := newSweepGate(api, ModeShadow)
	g.SweepWorkers = workers
	g.SweepHeadTimeout = loadHeadTimeout
	return g
}

func addHeads(api *sweepAPI, from, to int) {
	for n := from; n <= to; n++ {
		api.addPR("o/r", OpenPR{Number: n, HeadSHA: sweepHead(n), Title: fmt.Sprintf("✨ head %d", n)})
	}
}

func postsPerNumber(api *sweepAPI) map[int]int {
	api.mu.Lock()
	defer api.mu.Unlock()
	out := map[int]int{}
	for _, n := range api.postNumbers {
		out[n]++
	}
	return out
}

// One head whose write never returns costs the sweep that head's own deadline:
// every other head is still read and posted, on a live context.
func TestSweepSlowHeadDoesNotStarveTheOthers(t *testing.T) {
	for _, workers := range []int{1, 3} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			api := newSweepAPI()
			addHeads(api, 1, 8)
			const stuck = 1
			api.onPost = func(ctx context.Context, number int) error {
				if number != stuck {
					return nil
				}
				<-ctx.Done()
				return ctx.Err()
			}
			g := loadGate(api, workers)

			res := g.Sweep(context.Background(), api, []string{"o/r"})
			if res.Missed != 8 || res.Posted != 7 || res.Errors != 1 || res.Deferred != 0 {
				t.Fatalf("result = %+v, want 8 missed, 7 posted, 1 error", res)
			}
			posts := postsPerNumber(api)
			for n := 2; n <= 8; n++ {
				if posts[n] != 1 {
					t.Errorf("head %d was posted %d times, want 1", n, posts[n])
				}
			}
			if posts[stuck] != 0 {
				t.Errorf("the stuck head recorded %d posts, want 0", posts[stuck])
			}
			if api.startedExpired != 0 {
				t.Errorf("%d calls started on an expired context, want 0", api.startedExpired)
			}
		})
	}
}

// Once the sweep's own context is done no further head is started: the rest
// are counted deferred, not failed, and cost no request.
func TestSweepNeverStartsAHeadOnAnExpiredContext(t *testing.T) {
	api := newSweepAPI()
	addHeads(api, 1, 10)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const worked = 3
	reads := 0
	api.onStatusRead = func(context.Context, string) error {
		if reads++; reads == worked {
			cancel()
		}
		return nil
	}
	g := loadGate(api, 1)

	res := g.Sweep(ctx, api, []string{"o/r"})
	if api.statusReads != worked {
		t.Fatalf("status reads = %d, want %d: no read may start after the sweep's context ended", api.statusReads, worked)
	}
	// The head whose read was in hand when the time ran out is deferred too:
	// its gate pass is not started on the ended context.
	if res.Deferred != 10-worked+1 || res.Posted != worked-1 || res.Errors != 0 {
		t.Fatalf("result = %+v, want %d posted, %d deferred and no error", res, worked-1, 10-worked+1)
	}
	if api.startedExpired != 0 {
		t.Fatalf("%d calls started on an expired context, want 0", api.startedExpired)
	}

	// A sweep whose context is already done makes no request at all.
	before := api.statusReads + api.lists
	done, cancelDone := context.WithCancel(context.Background())
	cancelDone()
	res = g.Sweep(done, api, []string{"o/r"})
	if got := api.statusReads + api.lists; got != before {
		t.Fatalf("a sweep on a finished context made %d requests", got-before)
	}
	if res.Errors != 0 {
		t.Fatalf("a sweep on a finished context reported %d errors", res.Errors)
	}
}

// 250 open heads and a forge slow enough that a sweep only gets through part
// of them: every head is posted exactly once across sweeps, every sweep makes
// progress, and no head is ever started on an expired context.
func TestSweepPostsAllOf250HeadsAcrossSweepsOnASlowForge(t *testing.T) {
	const heads = 250
	const readsPerSweep = 35
	api := newSweepAPI()
	addHeads(api, 1, heads)
	var (
		mu     sync.Mutex
		reads  int
		cancel context.CancelFunc
	)
	api.onStatusRead = func(context.Context, string) error {
		mu.Lock()
		defer mu.Unlock()
		if reads++; reads >= readsPerSweep {
			cancel() // the sweep's time is up
		}
		return nil
	}
	api.onPost = func(ctx context.Context, _ int) error {
		api.mu.Lock()
		api.statuses[sweepHead(0)] = nil // touch under the lock: keep the race detector on the fake honest
		api.mu.Unlock()
		return ctx.Err()
	}
	g := loadGate(api, DefaultBackstopWorkers)

	posted := 0
	const maxSweeps = heads / 10
	for sweep := 1; posted < heads; sweep++ {
		if sweep > maxSweeps {
			t.Fatalf("%d of %d heads posted after %d sweeps", posted, heads, maxSweeps)
		}
		var ctx context.Context
		mu.Lock()
		reads = 0
		ctx, cancel = context.WithCancel(context.Background())
		mu.Unlock()
		res := g.Sweep(ctx, api, []string{"o/r"})
		cancel()
		if res.Posted == 0 {
			t.Fatalf("sweep %d posted nothing: %+v", sweep, res)
		}
		posted += res.Posted
	}
	counts := postsPerNumber(api)
	for n := 1; n <= heads; n++ {
		if counts[n] != 1 {
			t.Fatalf("head %d was posted %d times, want exactly once", n, counts[n])
		}
	}
	// The one call per sweep that is in hand when the time runs out may see
	// the ended context; no head is started after it.
	if api.startedExpired > maxSweeps*DefaultBackstopWorkers {
		t.Fatalf("%d calls started on an expired context", api.startedExpired)
	}

	// Every head is now known: a further sweep costs the list and nothing else.
	statusReads := api.statusReads
	res := g.Sweep(context.Background(), api, []string{"o/r"})
	if res.Known != heads || api.statusReads != statusReads || res.Missed != 0 {
		t.Fatalf("sweep over known heads = %+v with %d status reads, want %d known and no read", res, api.statusReads-statusReads, heads)
	}
}

// Heads no sweep has tried go first; a head that failed goes behind them, and
// among failed heads the one tried longest ago goes first.
func TestSweepTriesUntriedHeadsBeforeFailedOnes(t *testing.T) {
	api := newSweepAPI()
	addHeads(api, 1, 3)
	failing := map[string]bool{sweepHead(1): true, sweepHead(2): true}
	api.onStatusRead = func(_ context.Context, sha string) error {
		if failing[sha] {
			return errors.New("boom")
		}
		return nil
	}
	g := loadGate(api, 1)
	clock := time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC)
	g.Now = func() time.Time {
		clock = clock.Add(time.Second)
		return clock
	}

	res := g.Sweep(context.Background(), api, []string{"o/r"})
	if res.Errors != 2 || res.Posted != 1 {
		t.Fatalf("first sweep = %+v", res)
	}
	want := []string{sweepHead(1), sweepHead(2), sweepHead(3)}
	if fmt.Sprint(api.readOrder) != fmt.Sprint(want) {
		t.Fatalf("first sweep order = %v, want the listed order %v", api.readOrder, want)
	}

	// A new head is listed LAST, behind the two that failed. It is still
	// worked first; then the failed heads, the one tried longest ago first.
	api.readOrder = nil
	addHeads(api, 4, 4)
	res = g.Sweep(context.Background(), api, []string{"o/r"})
	if res.Known != 1 || res.Errors != 2 || res.Posted != 1 {
		t.Fatalf("second sweep = %+v", res)
	}
	want = []string{sweepHead(4), sweepHead(1), sweepHead(2)}
	if fmt.Sprint(api.readOrder) != fmt.Sprint(want) {
		t.Fatalf("second sweep order = %v, want %v", api.readOrder, want)
	}

	// With the post bound spent on untried heads, the failed ones are the
	// deferred ones: they cannot hold the front of the line.
	api.readOrder = nil
	addHeads(api, 100, 100+MaxBackstopPostsPerSweep-1)
	res = g.Sweep(context.Background(), api, []string{"o/r"})
	if res.Posted != MaxBackstopPostsPerSweep || res.Deferred != 2 || res.Errors != 0 {
		t.Fatalf("third sweep = %+v, want every new head posted and the two failing ones deferred", res)
	}
}

// A head found complete on GitHub gives its reserved share of the post bound
// back: heads that need nothing never use up the sweep.
func TestSweepPresentHeadsDoNotSpendThePostBound(t *testing.T) {
	api := newSweepAPI()
	const present = MaxBackstopPostsPerSweep + 20
	addHeads(api, 1, present+5)
	for n := 1; n <= present; n++ {
		title := fmt.Sprintf("✨ head %d", n)
		api.statuses[sweepHead(n)] = map[string]Status{ContextVerifyShadow: Plan(ModeShadow, title)[0]}
	}
	g := loadGate(api, 1)
	res := g.Sweep(context.Background(), api, []string{"o/r"})
	if res.Present != present || res.Posted != 5 || res.Deferred != 0 {
		t.Fatalf("result = %+v, want %d present, 5 posted, none deferred", res, present)
	}
}

// The default worker count and head timeout apply when the fields are unset.
func TestSweepDefaultsApplyWhenUnset(t *testing.T) {
	api := newSweepAPI()
	addHeads(api, 1, 12)
	g := newSweepGate(api, ModeShadow)
	g.SweepWorkers, g.SweepHeadTimeout = 0, 0
	var (
		mu       sync.Mutex
		inFlight int
		peak     int
	)
	// Each read holds its slot until a second one is in flight — the
	// observable proof that the default worker count is greater than one —
	// and the second read releases everyone. The time.After bound is only a
	// hang guard: a sweep that serializes its reads fails the peak check
	// below instead of parking the test forever.
	release := make(chan struct{})
	var releaseOnce sync.Once
	api.onStatusRead = func(ctx context.Context, _ string) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > BackstopHeadTimeout || time.Until(deadline) < BackstopHeadTimeout-10*time.Second {
			return fmt.Errorf("head deadline %v from now, want about %v", time.Until(deadline), BackstopHeadTimeout)
		}
		mu.Lock()
		inFlight++
		if inFlight > peak {
			peak = inFlight
		}
		second := inFlight >= 2
		mu.Unlock()
		if second {
			releaseOnce.Do(func() { close(release) })
		}
		select {
		case <-release:
		case <-time.After(2 * time.Second):
		}
		mu.Lock()
		inFlight--
		mu.Unlock()
		return nil
	}
	res := g.Sweep(context.Background(), api, []string{"o/r"})
	if res.Posted != 12 || res.Errors != 0 {
		t.Fatalf("result = %+v", res)
	}
	if peak < 2 || peak > DefaultBackstopWorkers {
		t.Fatalf("peak concurrent heads = %d, want more than 1 and at most %d", peak, DefaultBackstopWorkers)
	}
}
