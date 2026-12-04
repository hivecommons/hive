package collect

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// TestMain disables the /search spacing of the shared GitHub pacer for this
// package: the tests drive a local server and expect each collect round to
// finish promptly, which the production 2s gap would defeat. Setting
// HIVE_GITHUB_SEARCH_MIN_GAP here would come too late: the pacer reads it
// during package initialization, before TestMain runs (#21154).
func TestMain(m *testing.M) {
	restore := ghpkg.SetSearchMinGapForTest(0)
	code := m.Run()
	restore()
	os.Exit(code)
}

// newFleetTestClient builds a github.Client pointed at a test server that
// answers /search/issues with a total keyed by qualifier substrings.
func newFleetTestClient(t *testing.T, byQualifier map[string]int) *ghpkg.Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/search/issues", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		total := 0
		for sub, n := range byQualifier {
			if strings.Contains(q, sub) {
				total = n
				break
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": total, "items": []any{}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := ghpkg.NewClient("fake", "org", []string{"repo"}, slog.Default(), "")
	base, err := url.Parse(srv.URL + "/")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	c.GoGitHub().BaseURL = base
	return c
}

func TestFleetStatsCollector_SnapshotBeforeCollect(t *testing.T) {
	fc := NewFleetStatsCollector(newFleetTestClient(t, nil), "bot", "org", slog.Default())
	_, ready := fc.Snapshot()
	if ready {
		t.Error("ready should be false before first collect")
	}
}

func TestFleetStatsCollector_Collect(t *testing.T) {
	c := newFleetTestClient(t, map[string]int{
		"is:merged merged:>=":             20,
		"is:closed is:unmerged closed:>=": 3,
		`"CVE-"`:                          6,
	})
	fc := NewFleetStatsCollector(c, "bot", "org", slog.Default())
	fc.collect(context.Background())

	snap, ready := fc.Snapshot()
	if !ready {
		t.Fatal("ready should be true after collect")
	}
	want := ghpkg.FleetContribCounts{PRsMerged: 20, PRsRejected: 3, CVEsClosed: 6}
	if snap != want {
		t.Errorf("got %+v, want %+v", snap, want)
	}
}

func TestFleetStatsCollector_NilAndEmpty(t *testing.T) {
	// nil collector
	var nilFc *FleetStatsCollector
	if _, ready := nilFc.Snapshot(); ready {
		t.Error("nil collector Snapshot ready should be false")
	}
	nilFc.Start(context.Background()) // must not panic

	// empty author/org: Start returns immediately, stays not-ready
	fc := NewFleetStatsCollector(newFleetTestClient(t, nil), "", "", slog.Default())
	fc.Start(context.Background())
	if _, ready := fc.Snapshot(); ready {
		t.Error("empty-config collector should never be ready")
	}
}

func TestFleetStatsCollector_StartCancels(t *testing.T) {
	// Disable the startup jitter: it exists to spread a 50-spoke fleet across
	// the GitHub search rate-limit window, and would otherwise delay this
	// test's initial collect by up to minutes.
	origJitter := fleetStatsStartupJitterMax
	fleetStatsStartupJitterMax = 0
	// A Cleanup, not a defer, so it runs after the Cleanup below has stopped
	// the collector.
	t.Cleanup(func() { fleetStatsStartupJitterMax = origJitter })

	c := newFleetTestClient(t, map[string]int{"is:merged merged:>=": 1})
	fc := NewFleetStatsCollector(c, "bot", "org", slog.Default())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { fc.Start(ctx); close(done) }()
	// Stop the collector even when a wait below fails, before the timing
	// restores above run: a leaked goroutine from this test races the next
	// test's writes to package-level timings under -race (#21154).
	t.Cleanup(func() { cancel(); <-done })

	// Wait until the up-front collect has completed (ready flips true) before
	// cancelling, so the assertion isn't racing the initial GitHub call.
	deadline := time.After(5 * time.Second)
	for {
		if _, ready := fc.Snapshot(); ready {
			break
		}
		select {
		case <-deadline:
			t.Fatal("initial collect never completed")
		case <-time.After(10 * time.Millisecond):
		}
	}

	// Cancel and confirm the loop exits promptly.
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after context cancel")
	}
}

func TestFleetStatsCollector_TickerReCollects(t *testing.T) {
	// Disable the startup jitter: it exists to spread a 50-spoke fleet across
	// the GitHub search rate-limit window, and would otherwise delay this
	// test's initial collect by up to minutes.
	origJitter := fleetStatsStartupJitterMax
	fleetStatsStartupJitterMax = 0
	t.Cleanup(func() { fleetStatsStartupJitterMax = origJitter })

	// Shrink the interval so the ticker branch fires within the test.
	orig := fleetStatsCollectInterval
	fleetStatsCollectInterval = 20 * time.Millisecond
	t.Cleanup(func() { fleetStatsCollectInterval = orig })

	var hits int32
	mux := http.NewServeMux()
	mux.HandleFunc("/search/issues", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "items": []any{}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := ghpkg.NewClient("fake", "org", []string{"repo"}, slog.Default(), "")
	base, _ := url.Parse(srv.URL + "/")
	c.GoGitHub().BaseURL = base

	fc := NewFleetStatsCollector(c, "bot", "org", slog.Default())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { fc.Start(ctx); close(done) }()
	// Stop the collector even when the assertion below fails: a leaked
	// goroutine from this test races the next test's writes to package-level
	// timings under -race.
	t.Cleanup(func() { cancel(); <-done })

	// Wait for at least two collect rounds (initial + one ticker fire); each
	// round is 3 search requests, so >3 hits proves the ticker branch ran.
	deadline := time.After(10 * time.Second)
	for atomic.LoadInt32(&hits) <= 3 {
		select {
		case <-deadline:
			t.Fatalf("ticker branch never re-collected (hits=%d)", atomic.LoadInt32(&hits))
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	<-done
}

// TestFleetStatsCollector_SearchPacingDisabled guards TestMain: with the shared
// pacer's 2s /search gap still on, a collect round (three searches) takes ~5s
// and the Start and ticker tests race their deadlines (#21154). The pacer
// refuses a search whose slot would miss the request deadline, so with the
// gap on this collect cannot complete before its 2s deadline.
func TestFleetStatsCollector_SearchPacingDisabled(t *testing.T) {
	c := newFleetTestClient(t, map[string]int{"is:merged merged:>=": 1})
	fc := NewFleetStatsCollector(c, "bot", "org", slog.Default())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	fc.collect(ctx)
	if _, ready := fc.Snapshot(); !ready {
		t.Fatal("collect under a 2s deadline did not complete: /search pacing is still on in this package")
	}
}

func TestFleetStatsCollector_CollectError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/search/issues", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := ghpkg.NewClient("fake", "org", []string{"repo"}, slog.Default(), "")
	base, _ := url.Parse(srv.URL + "/")
	c.GoGitHub().BaseURL = base

	// Collapse the retry backoff so the test exercises the full retry ladder
	// without waiting minutes of real time.
	restore := fleetStatsRetryBaseDelay
	fleetStatsRetryBaseDelay = time.Millisecond
	t.Cleanup(func() { fleetStatsRetryBaseDelay = restore })

	fc := NewFleetStatsCollector(c, "bot", "org", slog.Default())
	fc.collect(context.Background())
	// A failed collect must leave the collector not-ready (never a fake zero).
	if _, ready := fc.Snapshot(); ready {
		t.Error("collector should stay not-ready after a failed collect")
	}
	if !fc.CollectedAt().IsZero() {
		t.Error("CollectedAt must stay zero when no collect has ever succeeded")
	}
}

// TestFleetStatsCollector_RetriesThenSucceeds is the regression guard for the
// fleet-wide stat collapse: the GitHub search API allows only 30 requests per
// minute, so a rolling restart rate-limits most spokes on their first attempt.
// Before retrying, a single rejection dropped that hive out of the public total
// for a full 30-minute cycle. A transient failure must not cost a hive its
// contribution.
func TestFleetStatsCollector_RetriesThenSucceeds(t *testing.T) {
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/search/issues", func(w http.ResponseWriter, r *http.Request) {
		// Fail every search of the first collect attempt, then succeed.
		if calls.Add(1) <= 1 {
			http.Error(w, "rate limited", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 7, "items": []any{}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := ghpkg.NewClient("fake", "org", []string{"repo"}, slog.Default(), "")
	base, _ := url.Parse(srv.URL + "/")
	c.GoGitHub().BaseURL = base

	restore := fleetStatsRetryBaseDelay
	fleetStatsRetryBaseDelay = time.Millisecond
	t.Cleanup(func() { fleetStatsRetryBaseDelay = restore })

	fc := NewFleetStatsCollector(c, "bot", "org", slog.Default())
	fc.collect(context.Background())

	counts, ready := fc.Snapshot()
	if !ready {
		t.Fatal("collector must be ready after a retry succeeds")
	}
	if counts.PRsMerged != 7 {
		t.Errorf("PRsMerged = %d, want 7", counts.PRsMerged)
	}
	if fc.CollectedAt().IsZero() {
		t.Error("CollectedAt must be set after a successful collect")
	}
}

// TestFleetStatsCollector_PersistAndReload is the #2329 durability guard: a
// successful collect must be written to the PVC, and a FRESH collector must load
// those exact counts on start — with the ORIGINAL collectedAt, never restamped
// to now — so a spoke restart resumes from its last-known counts (which the
// hub's fleetStatsMaxAge aging can still evaluate) instead of nil.
func TestFleetStatsCollector_PersistAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet-stats.json")

	c := newFleetTestClient(t, map[string]int{
		"is:merged merged:>=":             20,
		"is:closed is:unmerged closed:>=": 3,
		`"CVE-"`:                          6,
	})
	fc := NewFleetStatsCollector(c, "bot", "org", slog.Default())
	fc.EnablePersistence(path) // no file yet: clean no-op, stays not-ready
	if _, ready := fc.Snapshot(); ready {
		t.Fatal("collector should be not-ready before any collect (missing file is a no-op)")
	}
	fc.collect(context.Background())
	want, ready := fc.Snapshot()
	if !ready {
		t.Fatal("collector should be ready after collect")
	}
	origCollectedAt := fc.CollectedAt()
	if origCollectedAt.IsZero() {
		t.Fatal("collectedAt must be set after a successful collect")
	}

	// The file must now exist on the PVC.
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected fleet stats file at %s: %v", path, err)
	}

	// A fresh collector (simulating a restart) must resume from the file WITHOUT
	// any collect, reporting the same counts and the same collectedAt.
	fresh := NewFleetStatsCollector(nil, "bot", "org", slog.Default())
	fresh.EnablePersistence(path)
	got, ready := fresh.Snapshot()
	if !ready {
		t.Fatal("fresh collector should be ready after loading persisted counts")
	}
	if got != want {
		t.Errorf("restored counts = %+v, want %+v", got, want)
	}
	if !fresh.CollectedAt().Equal(origCollectedAt) {
		t.Errorf("restored collectedAt = %v, want original %v (must not be restamped)",
			fresh.CollectedAt(), origCollectedAt)
	}
}

// TestFleetStatsCollector_LoadCorruptOrMissing confirms a missing file and a
// corrupt file both load cleanly as not-ready (zero counts), never a panic and
// never a fake zero contribution.
func TestFleetStatsCollector_LoadCorruptOrMissing(t *testing.T) {
	// Missing file.
	missing := filepath.Join(t.TempDir(), "does-not-exist.json")
	fc := NewFleetStatsCollector(nil, "bot", "org", slog.Default())
	fc.EnablePersistence(missing)
	if _, ready := fc.Snapshot(); ready {
		t.Error("missing file should load as not-ready")
	}

	// Corrupt file.
	corrupt := filepath.Join(t.TempDir(), "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	fc2 := NewFleetStatsCollector(nil, "bot", "org", slog.Default())
	fc2.EnablePersistence(corrupt)
	if snap, ready := fc2.Snapshot(); ready || snap != (ghpkg.FleetContribCounts{}) {
		t.Errorf("corrupt file should load as not-ready/zero, got ready=%v snap=%+v", ready, snap)
	}

	// A well-formed file with a zero collectedAt is treated as absent — the hub
	// would otherwise age it out against a zero timestamp.
	zeroTime := filepath.Join(t.TempDir(), "zero-time.json")
	blob, _ := json.Marshal(map[string]any{"counts": map[string]int{"prs_merged": 5}})
	if err := os.WriteFile(zeroTime, blob, 0o600); err != nil {
		t.Fatalf("write zero-time file: %v", err)
	}
	fc3 := NewFleetStatsCollector(nil, "bot", "org", slog.Default())
	fc3.EnablePersistence(zeroTime)
	if _, ready := fc3.Snapshot(); ready {
		t.Error("file with zero collectedAt should load as not-ready")
	}
}

// TestFleetStatsCollector_StartupDelayWithinBound pins the startup jitter to
// its configured window; it is what spreads the fleet's first collect across
// the search rate-limit window instead of stampeding it.
func TestFleetStatsCollector_StartupDelayWithinBound(t *testing.T) {
	fc := NewFleetStatsCollector(nil, "bot", "org", slog.Default())
	for i := 0; i < 100; i++ {
		d := fc.startupDelay()
		if d < 0 || d >= fleetStatsStartupJitterMax {
			t.Fatalf("startupDelay() = %v, want within [0, %v)", d, fleetStatsStartupJitterMax)
		}
	}
}

func TestFleetStatsRetryDelay_ExponentialWithCeiling(t *testing.T) {
	restoreBase, restoreMax := fleetStatsRetryBaseDelay, fleetStatsRetryMaxDelay
	fleetStatsRetryBaseDelay = time.Minute
	fleetStatsRetryMaxDelay = 15 * time.Minute
	t.Cleanup(func() {
		fleetStatsRetryBaseDelay = restoreBase
		fleetStatsRetryMaxDelay = restoreMax
	})

	tests := []struct {
		failures int
		want     time.Duration
	}{
		{failures: 1, want: time.Minute},
		{failures: 2, want: 2 * time.Minute},
		{failures: 3, want: 4 * time.Minute},
		{failures: 4, want: 8 * time.Minute},
		{failures: 5, want: 15 * time.Minute},
		{failures: 50, want: 15 * time.Minute},
		{failures: 10000, want: 15 * time.Minute},
	}
	for _, tc := range tests {
		if got := fleetStatsRetryDelay(tc.failures); got != tc.want {
			t.Errorf("fleetStatsRetryDelay(%d) = %v, want %v", tc.failures, got, tc.want)
		}
	}
}

// countingHandler counts log records per (level, message).
type countingHandler struct {
	counts *sync.Map
}

func (h countingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h countingHandler) Handle(_ context.Context, r slog.Record) error {
	key := r.Level.String() + " " + r.Message
	v, _ := h.counts.LoadOrStore(key, new(atomic.Int32))
	v.(*atomic.Int32).Add(1)
	return nil
}
func (h countingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h countingHandler) WithGroup(string) slog.Handler      { return h }

func (h countingHandler) count(level slog.Level, msg string) int {
	v, ok := h.counts.Load(level.String() + " " + msg)
	if !ok {
		return 0
	}
	return int(v.(*atomic.Int32).Load())
}

// TestFleetStatsCollector_OutageWarnsOncePerStreak is the #17427 guard: while
// the forge host stays unreachable, repeated collects must not emit a WARN per
// attempt — one WARN when the streak starts, one when the hive first drops out
// of the fleet total, and one INFO on recovery. The failure count must carry
// across collects so the backoff keeps growing instead of restarting.
func TestFleetStatsCollector_OutageWarnsOncePerStreak(t *testing.T) {
	var down atomic.Bool
	down.Store(true)
	mux := http.NewServeMux()
	mux.HandleFunc("/search/issues", func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, "unreachable", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "items": []any{}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := ghpkg.NewClient("fake", "org", []string{"repo"}, slog.Default(), "")
	base, _ := url.Parse(srv.URL + "/")
	c.GoGitHub().BaseURL = base

	restoreBase, restoreMax := fleetStatsRetryBaseDelay, fleetStatsRetryMaxDelay
	fleetStatsRetryBaseDelay = time.Millisecond
	fleetStatsRetryMaxDelay = 4 * time.Millisecond
	t.Cleanup(func() {
		fleetStatsRetryBaseDelay = restoreBase
		fleetStatsRetryMaxDelay = restoreMax
	})

	h := countingHandler{counts: &sync.Map{}}
	fc := NewFleetStatsCollector(c, "bot", "org", slog.New(h))

	const collects = 3
	for i := 0; i < collects; i++ {
		fc.collect(context.Background())
	}
	if got, want := fc.consecutiveFailures, collects*fleetStatsRetryAttempts; got != want {
		t.Errorf("consecutiveFailures = %d, want %d (must carry across collects)", got, want)
	}

	const retryMsg = "fleet stats collect failed; retrying"
	const exhaustedMsg = "fleet stats collect failed after all retries; this hive will not contribute to the fleet total"
	tests := []struct {
		level slog.Level
		msg   string
		want  int
	}{
		{slog.LevelWarn, retryMsg, 1},
		{slog.LevelDebug, retryMsg, collects*(fleetStatsRetryAttempts-1) - 1},
		{slog.LevelWarn, exhaustedMsg, 1},
		{slog.LevelDebug, exhaustedMsg, collects - 1},
	}
	for _, tc := range tests {
		if got := h.count(tc.level, tc.msg); got != tc.want {
			t.Errorf("%s %q logged %d times, want %d", tc.level, tc.msg, got, tc.want)
		}
	}

	down.Store(false)
	fc.collect(context.Background())
	if _, ready := fc.Snapshot(); !ready {
		t.Fatal("collector must be ready after recovery")
	}
	if got := h.count(slog.LevelInfo, "fleet stats collect recovered"); got != 1 {
		t.Errorf("recovery INFO logged %d times, want 1", got)
	}
	if fc.consecutiveFailures != 0 || fc.exhaustedWarned {
		t.Errorf("streak state not reset after recovery: failures=%d exhaustedWarned=%v", fc.consecutiveFailures, fc.exhaustedWarned)
	}

	// A new outage after recovery is a new streak and WARNs again.
	down.Store(true)
	fc.collect(context.Background())
	if got := h.count(slog.LevelWarn, retryMsg); got != 2 {
		t.Errorf("WARN %q after a second outage = %d, want 2", retryMsg, got)
	}
}
