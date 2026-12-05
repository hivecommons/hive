package datajanitor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFileGuardTripsAndRunsEmergencyRetention(t *testing.T) {
	forceWalk(t)
	f := newFixture(t)
	s := f.settings() // bytes guard off
	s.SizeGuardFiles = 5
	s.SizeGuardCooldown = time.Hour
	// Two days old: inside the normal 14-day cache retention, outside the
	// 1-day emergency one.
	warm := filepath.Join(f.root, "home", ".cache", "go-build", "cd", "warm")
	write(t, warm, "x")
	age(t, warm, testNow.Add(-2*24*time.Hour))
	j := f.janitor(s)

	j.RunOnce(context.Background(), TriggerSchedule)
	if !exists(warm) {
		t.Fatal("a scheduled run applied the emergency retention")
	}
	// The scheduled run just finished; step past the cooldown.
	clock := testNow.Add(2 * time.Hour)
	j = New(s, nil, WithGit(f.git), WithClock(func() time.Time { return clock }), WithAgents(fixtureAgents))
	if !j.CheckSize(context.Background()) {
		t.Fatal("file guard over threshold did not run the janitor")
	}
	if exists(warm) {
		t.Fatal("guard run kept a cache file older than the emergency retention")
	}
	st := j.Status()
	if st.LastRun == nil || !st.LastRun.Emergency || st.LastRun.Trigger != TriggerSizeGuard {
		t.Fatalf("last run = %+v, want an emergency size-guard run", st.LastRun)
	}
	if st.SizeGuard.ThresholdFiles != 5 || st.Usage.FilesPercent <= 0 {
		t.Fatalf("status = %+v / %+v", st.SizeGuard, st.Usage)
	}
}

func TestFileGuardStateAndDisable(t *testing.T) {
	forceWalk(t)
	f := newFixture(t)
	s := f.settings()
	s.SizeGuardFiles = 1
	j := f.janitor(s)
	j.measure()
	st := j.Status()
	if !st.SizeGuard.Tripped || st.SizeGuard.Reason != reasonFiles || !strings.Contains(st.SizeGuard.Message, "files") {
		t.Fatalf("guard = %+v", st.SizeGuard)
	}

	s.SizeGuardFiles = 0
	j = f.janitor(s)
	if j.CheckSize(context.Background()) || j.Status().SizeGuard.Tripped {
		t.Fatal("a zero file guard must be disabled")
	}
}

func TestStartupRunIsEmergencyWhenOverGuard(t *testing.T) {
	forceWalk(t)
	f := newFixture(t)
	s := f.settings()
	s.SizeGuardFiles = 1
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Start runs the startup pass, then sees the cancellation and returns
	j := f.janitor(s)
	j.Start(ctx)
	if !j.Status().LastRun.Emergency {
		t.Fatal("startup run over a guard was not an emergency run")
	}
}

func TestCacheUnitsAreRemovedWhole(t *testing.T) {
	forceWalk(t)
	f := newFixture(t)
	s := f.settings()
	j := f.janitor(s)
	home := func(p ...string) string { return filepath.Join(append([]string{f.root, "home"}, p...)...) }

	oldUnit := home(".cache", "uv", "archive-v0", "oldwheel")
	write(t, filepath.Join(oldUnit, "pkg", "a.py"), "a")
	write(t, filepath.Join(oldUnit, "pkg", "b.py"), "b")
	age(t, oldUnit, ancient)
	liveUnit := home(".cache", "uv", "archive-v0", "livewheel")
	write(t, filepath.Join(liveUnit, "a.py"), "a")
	write(t, filepath.Join(liveUnit, "b.py"), "b")
	age(t, filepath.Join(liveUnit, "a.py"), ancient) // one fresh file keeps the whole unit
	pointer := home(".cache", "uv", "wheels-v6", "pypi", "x", "pointer")
	write(t, pointer, "p")
	age(t, pointer, ancient)

	cur, prev := home(".cache", "copilot", "pkg", "universal", "1.2.0"), home(".cache", "copilot", "pkg", "universal", "1.1.0")
	write(t, filepath.Join(cur, "bin"), "c")
	write(t, filepath.Join(prev, "bin"), "p")
	age(t, prev, ancient)
	age(t, cur, ancient.Add(time.Hour)) // older than the retention, but the newest: kept

	j.RunOnce(context.Background(), TriggerSchedule)
	if exists(oldUnit) {
		t.Fatal("idle uv archive entry was kept")
	}
	if !exists(filepath.Join(liveUnit, "a.py")) || !exists(filepath.Join(liveUnit, "b.py")) {
		t.Fatal("a unit with a recent write was trimmed")
	}
	if !exists(pointer) {
		t.Fatal("uv files outside the unit globs must not be touched")
	}
	if exists(prev) || !exists(cur) {
		t.Fatalf("copilot versions: previous exists=%v, newest exists=%v", exists(prev), exists(cur))
	}
}

func TestDeletionIsThrottled(t *testing.T) {
	forceWalk(t)
	f := newFixture(t)
	s := f.settings()
	s.DeleteBatchFiles = 2
	s.DeletePause = time.Second
	var sleeps []time.Duration
	var removedAtSleep []int
	count := 0
	j := New(s, nil, WithGit(f.git), WithClock(func() time.Time { return testNow }), WithAgents(fixtureAgents),
		WithRemover(func(*os.File, string) error { count++; return nil }),
		WithSleep(func(_ context.Context, d time.Duration) {
			sleeps = append(sleeps, d)
			removedAtSleep = append(removedAtSleep, count)
		}))
	rep := j.RunOnce(context.Background(), TriggerSchedule)
	if rep.FreedFiles < 3 || len(sleeps) == 0 {
		t.Fatalf("freed %d files with %d sleeps", rep.FreedFiles, len(sleeps))
	}
	if sleeps[0] != time.Second || removedAtSleep[0] > 2 {
		t.Fatalf("first pause at %d removals, %v", removedAtSleep[0], sleeps[0])
	}

	s.DryRun = true
	sleeps = nil
	New(s, nil, WithGit(f.git), WithClock(func() time.Time { return testNow }), WithAgents(fixtureAgents),
		WithSleep(func(context.Context, time.Duration) { sleeps = append(sleeps, 0) })).RunOnce(context.Background(), TriggerSchedule)
	if len(sleeps) != 0 {
		t.Fatal("dry run must not pause")
	}
}
