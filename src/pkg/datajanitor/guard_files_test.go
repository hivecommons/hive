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
func TestSharedHomeDeepGoModules(t *testing.T) {
	forceWalk(t)
	f := newFixture(t)
	mod := filepath.Join(f.root, "home", "go", "pkg", "mod")
	units := []string{
		filepath.Join(mod, "github.com", "org", "repo", "v2@v2.0.0"),
		filepath.Join(mod, "github.com", "aws", "sdk", "service", "s3@v1.0.0"),
		filepath.Join(mod, "example.com", "a", "b", "c", "d", "module@v1.0.0"),
		filepath.Join(mod, "example.com", "a", "b", "c", "d", "e", "module@v1.0.0"),
	}
	for _, p := range units {
		write(t, filepath.Join(p, "old"), "old")
		age(t, p, ancient)
	}
	f.janitor(f.settings()).RunOnce(context.Background(), TriggerSchedule)
	for _, p := range units {
		if exists(p) {
			t.Errorf("idle module kept: %s", p)
		}
	}
}


func TestPerAgentHomeCaches(t *testing.T) {
	forceWalk(t)
	f := newFixture(t)
	home := filepath.Join(f.root, "home", "agents", "quality")
	files := []string{
		filepath.Join(home, ".npm", "_cacache", "content-v2", "old"),
		filepath.Join(home, "go", "pkg", "mod", "cache", "download", "example.com", "old.zip"),
	}
	for _, p := range files {
		write(t, p, "old")
		age(t, p, ancient)
	}
	units := []string{
		filepath.Join(home, ".npm", "_npx", "abc"),
		filepath.Join(home, "go", "pkg", "mod", "example.com", "mod@v1.0.0"),
		filepath.Join(home, "go", "pkg", "mod", "example.com", "org", "mod@v1.0.0"),
		filepath.Join(home, "go", "pkg", "mod", "github.com", "org", "repo", "v2@v2.0.0"),
		filepath.Join(home, "go", "pkg", "mod", "github.com", "aws", "aws-sdk-go-v2", "service", "s3@v1.0.0"),
		filepath.Join(home, "go", "pkg", "mod", "go.opentelemetry.io", "otel", "exporters", "otlp", "otlpmetric", "otlpmetrichttp@v1.47.0"),
		filepath.Join(home, "go", "pkg", "mod", "example.com", "a", "b", "c", "d", "e", "module@v1.0.0"),
	}
	for _, p := range units {
		write(t, filepath.Join(p, "old"), "old")
		age(t, p, ancient)
	}
	live := filepath.Join(home, ".npm", "_npx", "live")
	write(t, filepath.Join(live, "old"), "old")
	age(t, live, ancient)
	write(t, filepath.Join(live, "recent"), "recent")
	credential := filepath.Join(home, ".npmrc")
	write(t, credential, "credential")
	age(t, credential, ancient)
	python := filepath.Join(home, ".local", "share", "uv", "python", "cpython-3.12")
	write(t, filepath.Join(python, "bin", "python"), "interpreter")
	age(t, python, ancient)

	f.janitor(f.settings()).RunOnce(context.Background(), TriggerSchedule)
	for _, p := range append(files, units...) {
		if exists(p) {
			t.Errorf("idle cache entry kept: %s", p)
		}
	}
	if !exists(filepath.Join(live, "old")) || !exists(filepath.Join(live, "recent")) {
		t.Error("recently written cache unit was not kept whole")
	}
	if !exists(credential) {
		t.Error("agent credential was removed")
	}
	if !exists(filepath.Join(python, "bin", "python")) {
		t.Error("uv interpreter used by virtual environments was removed")
	}
}

func TestPerAgentCacheParentSwapCannotDeleteProtectedData(t *testing.T) {
	forceWalk(t)
	root := t.TempDir()
	cache := filepath.Join(root, "home", "agents", "quality", ".npm", "_npx")
	first := filepath.Join(cache, "a")
	second := filepath.Join(cache, "knowledge")
	marker := filepath.Join(root, "knowledge", "important")
	write(t, filepath.Join(first, "old"), "old")
	write(t, filepath.Join(second, "old"), "old")
	write(t, marker, "keep")
	age(t, first, ancient)
	age(t, second, ancient)
	age(t, filepath.Dir(marker), ancient)

	s := DefaultSettings(root)
	s.DeleteBatchFiles = 1
	s.DeletePause = time.Second
	swapped := false
	j := New(s, nil, WithClock(func() time.Time { return testNow }),
		WithSleep(func(context.Context, time.Duration) {
			if swapped {
				return
			}
			swapped = true
			if err := os.Rename(cache, cache+"-moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(root, cache); err != nil {
				t.Fatal(err)
			}
		}))
	rep := j.RunOnce(context.Background(), TriggerSchedule)
	if !swapped {
		t.Fatal("janitor did not reach the deletion pause")
	}
	if rr := rep.Rules[RuleCaches]; rr == nil || rr.Selected != 2 || rr.Removed != 1 || rr.Failed != 1 {
		t.Fatalf("cache report = %+v, want one removal and one failed swapped path", rr)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("protected data changed: %v", err)
	}
	if !exists(filepath.Join(cache+"-moved", "knowledge", "old")) {
		t.Fatal("second cache entry was unexpectedly removed")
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
