package main

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/prnotice"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// resetPRNoticeCache clears the process-wide notice engine so a test starts
// from a known state.
func resetPRNoticeCache(t *testing.T) {
	t.Helper()
	prNoticeCache.mu.Lock()
	prNoticeCache.engine = nil
	prNoticeCache.sig = ""
	prNoticeCache.mu.Unlock()
	t.Cleanup(func() {
		prNoticeCache.mu.Lock()
		prNoticeCache.engine = nil
		prNoticeCache.sig = ""
		prNoticeCache.mu.Unlock()
	})
}

type wireTestChannel struct {
	mu    sync.Mutex
	count int
}

func (c *wireTestChannel) Send(prnotice.ChannelRef, string, string, int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count++
	return nil
}

func (c *wireTestChannel) sent() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count
}

// parkStageNotice puts one watched operator's stage notice into the store.
func parkStageNotice(t *testing.T, engine *prnotice.Engine, repo string, number int, stage string, at time.Time) {
	t.Helper()
	events := map[string]*prnotice.EventPref{}
	for _, ev := range prnotice.AllEvents {
		events[ev] = &prnotice.EventPref{Enabled: true, Channels: []prnotice.ChannelRef{{Kind: prnotice.ChannelNtfy}}}
	}
	if err := engine.Store().SetPrefs(prnotice.UserPrefs{
		User:    "ops",
		Watches: []string{repo + "#" + itoaTest(number)},
		Events:  events,
	}); err != nil {
		t.Fatalf("seed prefs: %v", err)
	}
	attrs := prnotice.Attrs{
		Repo:       repo,
		Number:     number,
		Title:      "Fix it",
		Author:     "alice",
		AuthorKind: "human",
		FromStage:  "review-pending",
		ToStage:    stage,
		EnteredAt:  at,
		ObservedAt: at,
	}
	if _, err := engine.Handle(prnotice.TransitionStageChanged, attrs); err != nil {
		t.Fatalf("park notice: %v", err)
	}
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// TestPRNoticeRestartDeliversSettledPending proves a pending stage notice
// survives a restart, is not sent before a fresh stage pass, is sent once the
// pass runs and the window has closed, and is dropped if the PR left the
// stage.
func TestPRNoticeRestartDeliversSettledPending(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pr-notices.json")
	entered := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	// First process parks the notice.
	ch1 := &wireTestChannel{}
	e1, err := prnotice.New(prnotice.Options{
		Path:           path,
		Clock:          prnotice.ClockFunc(func() time.Time { return entered }),
		Sender:         ch1,
		Enabled:        func() bool { return true },
		SettleWindow:   time.Minute,
		BurstThreshold: -1,
	})
	if err != nil {
		t.Fatalf("engine 1: %v", err)
	}
	parkStageNotice(t, e1, "acme/widget", 7, "needs-author", entered)
	if got := ch1.sent(); got != 0 {
		t.Fatalf("a parked notice must not send immediately, got %d", got)
	}

	// Second process reloads the store.
	restart := entered.Add(2 * time.Minute)
	ch2 := &wireTestChannel{}
	e2, err := prnotice.New(prnotice.Options{
		Path:           path,
		Clock:          prnotice.ClockFunc(func() time.Time { return restart }),
		Sender:         ch2,
		Enabled:        func() bool { return true },
		SettleWindow:   time.Minute,
		BurstThreshold: -1,
	})
	if err != nil {
		t.Fatalf("engine 2: %v", err)
	}
	lookup := func(prnotice.Key) (prnotice.StageVisit, bool) {
		return prnotice.StageVisit{Stage: "needs-author", EnteredAt: entered}, true
	}

	// Before a stage pass since start, nothing is trusted.
	res, err := e2.Flush(restart.Add(time.Minute), lookup)
	if err != nil {
		t.Fatalf("flush before pass: %v", err)
	}
	if res.Delivered != 0 || ch2.sent() != 0 {
		t.Fatalf("a notice must wait for a fresh stage pass, got %+v", res)
	}

	e2.MarkStagePass(restart.Add(time.Second))
	res, err = e2.Flush(restart.Add(time.Minute), lookup)
	if err != nil {
		t.Fatalf("flush after pass: %v", err)
	}
	if res.Delivered != 1 || ch2.sent() != 1 {
		t.Fatalf("a settled notice should deliver once after restart, got %+v sends=%d", res, ch2.sent())
	}

	// A new pending item is dropped when the PR has left the stage.
	ch3 := &wireTestChannel{}
	e3, err := prnotice.New(prnotice.Options{
		Path:           path,
		Clock:          prnotice.ClockFunc(func() time.Time { return restart.Add(time.Hour) }),
		Sender:         ch3,
		Enabled:        func() bool { return true },
		SettleWindow:   time.Minute,
		BurstThreshold: -1,
	})
	if err != nil {
		t.Fatalf("engine 3: %v", err)
	}
	later := restart.Add(time.Hour)
	parkStageNotice(t, e3, "acme/widget", 8, "needs-author", later)
	e3.MarkStagePass(later.Add(time.Second))
	res, err = e3.Flush(later.Add(time.Minute), func(prnotice.Key) (prnotice.StageVisit, bool) {
		return prnotice.StageVisit{Stage: "reviewed", EnteredAt: later}, true
	})
	if err != nil {
		t.Fatalf("flush left stage: %v", err)
	}
	if res.Delivered != 0 || ch3.sent() != 0 {
		t.Fatalf("a notice for a PR that left the stage must be dropped, got %+v", res)
	}
	if res.Suppressed == 0 {
		t.Fatal("dropping a left-stage notice must be audited as suppressed")
	}
}

// TestStagePassedSince distinguishes records loaded from disk from a pass this
// process made.
func TestStagePassedSince(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	store := stagelabels.NewStore("", func() time.Time { return now })
	store.Observe(stagelabels.Key("acme/widget", 7), stagelabels.ReturnedToContributor, "test")

	started := now.Add(time.Minute)
	if stagePassedSince(store, started) {
		t.Fatal("a record loaded before start is not a fresh pass")
	}
	later := now.Add(2 * time.Minute)
	now = later
	store.Observe(stagelabels.Key("acme/widget", 7), stagelabels.ReturnedToContributor, "test")
	if !stagePassedSince(store, started) {
		t.Fatal("a pass after start must be detected")
	}
}

// TestEnsurePRNoticeEngineCachesAndRebuilds pins the reload contract: an
// unchanged pr_events config reuses the engine (so pending items survive),
// while a changed one rebuilds it.
func TestEnsurePRNoticeEngineCachesAndRebuilds(t *testing.T) {
	resetPRNoticeCache(t)
	oldPath := prNoticeStorePath
	prNoticeStorePath = filepath.Join(t.TempDir(), "pr-notices.json")
	t.Cleanup(func() { prNoticeStorePath = oldPath })

	cfg := &config.Config{}
	cfg.Notifications.PREvents.Enabled = true
	first := ensurePRNoticeEngine(cfg, hookSinks{}, hookTestLogger())
	if first == nil {
		t.Fatal("expected an engine")
	}
	if again := ensurePRNoticeEngine(cfg, hookSinks{}, hookTestLogger()); again != first {
		t.Fatal("an unchanged config must reuse the engine")
	}
	cfg.Notifications.PREvents.SettleWindow = 3 * time.Minute
	if rebuilt := ensurePRNoticeEngine(cfg, hookSinks{}, hookTestLogger()); rebuilt == first {
		t.Fatal("a changed settle window must rebuild the engine")
	}
}
