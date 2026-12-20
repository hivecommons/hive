package datajanitor

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

var (
	// testNow is the real clock: "fresh" files carry the real mtime, so a
	// fixed date would make the fixture depend on when CI runs.
	testNow = time.Now()
	ancient = testNow.Add(-90 * 24 * time.Hour)
)

// write creates path (and parents) with body.
func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// age sets the mtime of path and everything below it.
func age(t *testing.T, path string, when time.Time) {
	t.Helper()
	var all []string
	if err := filepath.WalkDir(path, func(p string, _ fs.DirEntry, err error) error {
		all = append(all, p)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Deepest first, so touching a child never refreshes its parent after.
	sort.Sort(sort.Reverse(sort.StringSlice(all)))
	for _, p := range all {
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
}

// forceWalk makes MeasureUsage fall back to the tree walk, so sizes depend on
// the fixture rather than on the machine's disk.
func forceWalk(t *testing.T) {
	t.Helper()
	old := statfs
	statfs = func(string) (fsStat, error) { return fsStat{}, errors.New("no statfs in test") }
	t.Cleanup(func() { statfs = old })
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// fakeGit is a scripted Git.
type fakeGit struct {
	worktrees map[string][]Worktree
	states    map[string]BranchState
	dirty     map[string]bool
	pruned    []string
}

func (f *fakeGit) Worktrees(_ context.Context, repo string) ([]Worktree, error) {
	return f.worktrees[repo], nil
}

func (f *fakeGit) BranchState(_ context.Context, _, branch string) (BranchState, error) {
	return f.states[branch], nil
}

func (f *fakeGit) Dirty(_ context.Context, wt string) (bool, error) { return f.dirty[wt], nil }

func (f *fakeGit) Prune(_ context.Context, repo string) error {
	f.pruned = append(f.pruned, repo)
	return nil
}

// fixture is a /data tree with one stale and one live item per rule, plus
// protected data that looks stale.
type fixture struct {
	root string
	keep []string // must survive any run
	gone []string // must be removed by a real run
	git  *fakeGit
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	root := t.TempDir()
	j := func(p ...string) string { return filepath.Join(append([]string{root}, p...)...) }
	f := fixture{root: root, git: &fakeGit{states: map[string]BranchState{}, dirty: map[string]bool{}}}
	old := func(p string) { write(t, p, "stale-bytes"); age(t, p, ancient) }
	fresh := func(p string) { write(t, p, "live") }

	// Caches and tmp: old files go, fresh ones stay.
	old(j("home", ".cache", "go-build", "ab", "old-a"))
	fresh(j("home", ".cache", "go-build", "ab", "new-a"))
	old(j("tmp", "job", "old.txt"))
	fresh(j("tmp", "new.txt"))
	f.gone = append(f.gone, j("home", ".cache", "go-build", "ab", "old-a"), j("tmp", "job", "old.txt"))
	f.keep = append(f.keep, j("home", ".cache", "go-build", "ab", "new-a"), j("tmp", "new.txt"))

	// Logs: rotated and old goes; the active file stays however old it is.
	old(j("logs", "hive-2026-09-01T00-00-00.000.log"))
	old(j("logs", "hive.log"))
	f.gone = append(f.gone, j("logs", "hive-2026-09-01T00-00-00.000.log"))
	f.keep = append(f.keep, j("logs", "hive.log"))

	// Transcripts: old jsonl goes; credentials next door stay.
	old(j("home", ".claude", "projects", "p", "old.jsonl"))
	fresh(j("home", ".claude", "projects", "p", "new.jsonl"))
	old(j("home", ".claude", ".credentials.json"))
	f.gone = append(f.gone, j("home", ".claude", "projects", "p", "old.jsonl"))
	f.keep = append(f.keep, j("home", ".claude", "projects", "p", "new.jsonl"), j("home", ".claude", ".credentials.json"))

	// Agents: configured, replica, and an orphan holding a credential stay;
	// the plain orphan goes. Beads and knowledge are never touched.
	for _, a := range []string{"scanner", "scanner-2", "fixer", "reviewer"} {
		old(j("agents", a, "notes.md"))
		f.keep = append(f.keep, j("agents", a, "notes.md"))
	}
	old(j("agents", "ghost", "work", "file.go"))
	old(j("agents", "ghost-keys", ".codex", "auth.json"))
	old(j("beads", "ghost", "beads.json"))
	old(j("knowledge", "index.db"))
	// Directory mtimes count too (newest write anywhere below), so age the
	// agent dirs themselves. fixer is aged before its live worktree lands.
	for _, a := range []string{"scanner", "scanner-2", "fixer", "reviewer", "ghost", "ghost-keys"} {
		age(t, j("agents", a), ancient)
	}
	// Shared crux state beside the workspaces: never an orphan.
	old(j("agents", "sandbox", "kick-1", "transcript.jsonl"))
	old(j("agents", "runs", "index.jsonl"))
	for _, a := range []string{"sandbox", "runs"} {
		age(t, j("agents", a), ancient)
		f.keep = append(f.keep, j("agents", a))
	}
	f.gone = append(f.gone, j("agents", "ghost"))
	f.keep = append(f.keep, j("agents", "ghost-keys", ".codex", "auth.json"), j("beads", "ghost", "beads.json"), j("knowledge", "index.db"))

	// Worktrees of one shared clone.
	repo := j("home", "api")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	wt := func(name string, isOld bool) string {
		p := j("agents", "fixer", name)
		write(t, filepath.Join(p, ".git"), "gitdir: "+repo)
		write(t, filepath.Join(p, "main.go"), "package main")
		if isOld {
			age(t, p, ancient)
		}
		return p
	}
	merged, gone, active, dirty, recent, locked := wt("wt-merged", true), wt("wt-gone", true), wt("wt-active", true), wt("wt-dirty", true), wt("wt-recent", false), wt("wt-locked", true)
	f.git.worktrees = map[string][]Worktree{repo: {
		{Path: repo, Branch: "main"},
		{Path: merged, Branch: "fix-merged"},
		{Path: gone, Branch: "fix-gone"},
		{Path: active, Branch: "fix-active"},
		{Path: dirty, Branch: "fix-dirty"},
		{Path: recent, Branch: "fix-recent"},
		{Path: locked, Branch: "fix-locked", Locked: true},
		{Path: j("agents", "fixer", "vanished"), Branch: "x", Prunable: true},
	}}
	f.git.states["fix-merged"] = BranchMerged
	f.git.states["fix-gone"] = BranchGone
	f.git.states["fix-dirty"] = BranchGone
	f.git.states["fix-recent"] = BranchGone
	f.git.states["fix-locked"] = BranchGone
	f.git.dirty[dirty] = true
	f.gone = append(f.gone, merged, gone)
	f.keep = append(f.keep, active, dirty, recent, locked, repo)
	return f
}

func (f fixture) settings() Settings {
	s := DefaultSettings(f.root)
	s.LogDirs = []string{filepath.Join(f.root, "logs")}
	s.SizeGuardPercent = 0
	return s
}

// fixtureAgents: scanner was removed and then re-added (configured wins);
// ghost and ghost-keys were removed; sandbox and runs are crux state.
func fixtureAgents() ([]string, []string) {
	return []string{"scanner", "fixer", "reviewer"}, []string{"scanner", "ghost", "ghost-keys"}
}

func (f fixture) janitor(s Settings) *Janitor {
	return New(s, nil,
		WithGit(f.git),
		WithClock(func() time.Time { return testNow }),
		WithAgents(fixtureAgents),
	)
}

func TestRunRemovesStaleAndKeepsReferenced(t *testing.T) {
	forceWalk(t)
	f := newFixture(t)
	rep := f.janitor(f.settings()).RunOnce(context.Background(), TriggerManual)

	for _, p := range f.gone {
		if exists(p) {
			t.Errorf("stale path survived: %s", p)
		}
	}
	for _, p := range f.keep {
		if !exists(p) {
			t.Errorf("kept path was removed: %s", p)
		}
	}
	if rep.FreedBytes <= 0 || rep.FreedFiles <= 0 {
		t.Fatalf("report freed nothing: %+v", rep)
	}
	if got := rep.Rules[RuleWorktrees]; got == nil || got.Removed != 2 {
		t.Fatalf("worktrees removed = %+v, want 2", got)
	}
	if len(f.git.pruned) != 1 {
		t.Fatalf("git worktree prune ran on %v, want the one clone", f.git.pruned)
	}
	if got := rep.Rules[RuleOrphans]; got == nil || got.Removed != 1 {
		t.Fatalf("orphans removed = %+v, want 1 (ghost)", got)
	}
	// Now-empty tmp subdirectories go too once they are old enough.
	age(t, filepath.Join(f.root, "tmp", "job"), ancient)
	f.janitor(f.settings()).RunOnce(context.Background(), TriggerManual)
	if exists(filepath.Join(f.root, "tmp", "job")) {
		t.Fatal("empty stale tmp dir survived")
	}
	if !exists(filepath.Join(f.root, "tmp")) {
		t.Fatal("tmp root itself must never be removed")
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	forceWalk(t)
	f := newFixture(t)
	s := f.settings()
	s.DryRun = true
	extraRuns := 0
	j := New(s, nil, WithGit(f.git), WithClock(func() time.Time { return testNow }), WithAgents(fixtureAgents),
		WithExtra(func(context.Context) { extraRuns++ }))
	rep := j.RunOnce(context.Background(), TriggerManual)
	if extraRuns != 1 {
		t.Fatalf("session prunes ran %d times in dry-run, want 1: they are outside the dry-run contract", extraRuns)
	}

	for _, p := range append(append([]string{}, f.gone...), f.keep...) {
		if !exists(p) {
			t.Errorf("dry run removed %s", p)
		}
	}
	if !rep.DryRun || rep.FreedBytes <= 0 {
		t.Fatalf("dry run must report what it would free: %+v", rep)
	}
	if len(f.git.pruned) != 0 {
		t.Fatalf("dry run ran git worktree prune on %v", f.git.pruned)
	}
	if st := j.Status(); st.TotalFreedBytes != 0 || st.LastRun == nil || !st.LastRun.DryRun {
		t.Fatalf("dry run must not count as freed: %+v", st)
	}
}

func TestProtectedPathsAreRefusedEvenWhenSelected(t *testing.T) {
	f := newFixture(t)
	secret := filepath.Join(f.root, "secrets", "gh-app.pem")
	write(t, secret, "key")
	age(t, filepath.Join(f.root, "secrets"), ancient)
	s := f.settings()
	// A misconfigured cache list pointing at a protected tree.
	s.CacheDirs = append(s.CacheDirs, filepath.Join(f.root, "secrets"))
	rep := f.janitor(s).RunOnce(context.Background(), TriggerManual)
	if !exists(secret) {
		t.Fatal("protected secret was removed")
	}
	if rep.Rules[RuleCaches].Refused == 0 {
		t.Fatalf("refusal not reported: %+v", rep.Rules[RuleCaches])
	}
}

func TestOrphanRuleCapsMassRemovalAndNeedsTombstones(t *testing.T) {
	f := newFixture(t)
	s := f.settings()
	s.OrphanMaxFractionPercent = 25
	// Every agent tombstoned and none configured: a mass removal. The guard
	// no longer skips the whole root — that protected the backlog with
	// itself — but caps the run at the configured share of the root's
	// agent dirs, oldest first, so the backlog drains every cycle.
	j := New(s, nil, WithGit(f.git), WithClock(func() time.Time { return testNow }),
		WithAgents(func() ([]string, []string) {
			return nil, []string{"scanner", "fixer", "reviewer", "ghost"}
		}))
	j.RunOnce(context.Background(), TriggerManual)
	remaining := 0
	for _, a := range []string{"scanner", "scanner-2", "reviewer", "ghost"} {
		if exists(filepath.Join(f.root, "agents", a)) {
			remaining++
		}
	}
	// Eight dirs in the root (the four orphans, fixer with its live
	// worktree, the credential holder, and the shared sandbox/runs state):
	// 25% caps the run at two removals, oldest first.
	if remaining != 2 {
		t.Fatalf("mass orphan removal not capped at two dirs: %d of 4 remain", remaining)
	}
	// Shared crux state beside the workspaces is never an orphan.
	for _, a := range []string{"sandbox", "runs"} {
		if !exists(filepath.Join(f.root, "agents", a)) {
			t.Fatalf("shared state %s was removed as an orphan", a)
		}
	}
	// A credential holder is never a candidate, capped or not.
	if !exists(filepath.Join(f.root, "agents", "ghost-keys")) {
		t.Fatal("credential-holding orphan was removed")
	}
	// No tombstones: an unconfigured name is not evidence of an orphan, so
	// nothing is selected, not even the stale "ghost". Fresh fixture, since
	// the drain above may have reclaimed it.
	f2 := newFixture(t)
	j = New(f2.settings(), nil, WithGit(f2.git), WithClock(func() time.Time { return testNow }),
		WithAgents(func() ([]string, []string) { return []string{"scanner"}, nil }))
	rep := j.RunOnce(context.Background(), TriggerManual)
	if rep.Rules[RuleOrphans] != nil || !exists(filepath.Join(f2.root, "agents", "ghost")) {
		t.Fatalf("orphan rule ran without tombstones: %+v", rep.Rules[RuleOrphans])
	}
}

func TestRulesNeverFollowSymlinkedRoots(t *testing.T) {
	f := newFixture(t)
	outside := t.TempDir()
	victim := filepath.Join(outside, "sub", "precious.txt")
	write(t, victim, "keep")
	age(t, outside, ancient)
	link := filepath.Join(f.root, "home", ".npm")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	s := f.settings()
	// The link is an intermediate component, which a last-component Lstat
	// would not catch.
	s.CacheDirs = []string{filepath.Join(link, "sub")}
	f.janitor(s).RunOnce(context.Background(), TriggerManual)
	if !exists(victim) {
		t.Fatal("a cache root that is a symlink led the janitor outside /data")
	}
}

func TestSpecialFilesAreNeverSelected(t *testing.T) {
	f := newFixture(t)
	fifo := filepath.Join(f.root, "tmp", "lock.fifo")
	if err := mkfifo(fifo); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	age(t, fifo, ancient)
	f.janitor(f.settings()).RunOnce(context.Background(), TriggerManual)
	if !exists(fifo) {
		t.Fatal("an old FIFO in tmp was removed")
	}
}

func TestRetentionZeroDisablesRule(t *testing.T) {
	f := newFixture(t)
	s := f.settings()
	s.CacheRetention, s.TmpRetention, s.LogRetention, s.TranscriptRetention = 0, 0, 0, 0
	s.WorktreeRetention, s.OrphanAgentRetention = 0, 0
	rep := f.janitor(s).RunOnce(context.Background(), TriggerManual)
	if len(rep.Rules) != 0 || rep.FreedFiles != 0 {
		t.Fatalf("disabled rules still selected: %+v", rep.Rules)
	}
}

func TestRemoveFailureIsCountedNotFatal(t *testing.T) {
	f := newFixture(t)
	j := New(f.settings(), nil, WithGit(f.git), WithClock(func() time.Time { return testNow }),
		WithAgents(fixtureAgents),
		WithRemover(func(*os.File, string) error { return errors.New("EACCES") }))
	rep := j.RunOnce(context.Background(), TriggerManual)
	if rep.Failed == 0 || rep.FreedBytes != 0 {
		t.Fatalf("failures must be counted and free nothing: %+v", rep)
	}
	for rule, rr := range rep.Rules {
		if rr.Failed > 0 && rr.LastError != "EACCES" {
			t.Errorf("rule %s last_error = %q, want EACCES", rule, rr.LastError)
		}
	}
}

func TestSizeGuardRunsImmediatelyAndRespectsCooldown(t *testing.T) {
	forceWalk(t)
	f := newFixture(t)
	s := f.settings()
	s.SizeGuardPercent = 80
	s.SizeGuardCooldown = time.Hour
	// Capacity just above what the stale data alone holds, so the volume is
	// "full" before the run.
	s.CapacityBytes = 64
	clock := testNow
	j := New(s, nil, WithGit(f.git), WithClock(func() time.Time { return clock }), WithAgents(fixtureAgents))

	if !j.CheckSize(context.Background()) {
		t.Fatal("guard over threshold did not run the janitor")
	}
	st := j.Status()
	if st.LastRun == nil || st.LastRun.Trigger != TriggerSizeGuard {
		t.Fatalf("last run = %+v, want a size-guard run", st.LastRun)
	}
	if !st.SizeGuard.Tripped || !strings.Contains(st.SizeGuard.Message, "size guard") {
		t.Fatalf("guard state = %+v", st.SizeGuard)
	}
	for _, p := range f.gone {
		if exists(p) {
			t.Fatalf("guard run did not clean %s", p)
		}
	}
	clock = clock.Add(time.Minute)
	if j.CheckSize(context.Background()) {
		t.Fatal("guard re-ran inside the cooldown")
	}
	clock = clock.Add(2 * time.Hour)
	if !j.CheckSize(context.Background()) {
		t.Fatal("guard did not re-run after the cooldown")
	}
	// Any run starts the cooldown: right after a scheduled run the guard
	// does not repeat it.
	clock = clock.Add(2 * time.Hour)
	j.RunOnce(context.Background(), TriggerSchedule)
	if j.CheckSize(context.Background()) {
		t.Fatal("guard repeated a run that just finished")
	}
}

func TestSizeGuardQuietUnderThreshold(t *testing.T) {
	forceWalk(t)
	f := newFixture(t)
	s := f.settings()
	s.SizeGuardPercent = 80
	s.CapacityBytes = 1 << 40
	j := f.janitor(s)
	if j.CheckSize(context.Background()) {
		t.Fatal("guard ran under the threshold")
	}
	st := j.Status()
	if st.SizeGuard.Tripped || st.Usage == nil || st.Usage.Bytes <= 0 || st.Usage.Files <= 0 {
		t.Fatalf("status = %+v", st)
	}
	if st.LastRun != nil {
		t.Fatal("a run happened under the threshold")
	}
}

func TestMeasureUsagePrefersCephXattrs(t *testing.T) {
	old := getxattr
	t.Cleanup(func() { getxattr = old })
	vals := map[string]string{xattrRBytes: "1000", xattrRFiles: "7", xattrRSubdirs: "3", xattrQuota: "4000"}
	getxattr = func(_, name string, dest []byte) (int, error) {
		v, ok := vals[name]
		if !ok {
			return 0, errors.New("ENODATA")
		}
		return copy(dest, v), nil
	}
	u, err := MeasureUsage(t.TempDir(), 0, 0, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if u.Source != SourceCephFS || u.Bytes != 1000 || u.Files != 10 || u.CapacityBytes != 4000 || u.Percent != 25 {
		t.Fatalf("usage = %+v", u)
	}
	// An explicit capacity wins over the quota.
	u, _ = MeasureUsage(t.TempDir(), 2000, 0, testNow)
	if u.CapacityBytes != 2000 || u.Percent != 50 {
		t.Fatalf("override ignored: %+v", u)
	}
}

func TestMeasureUsageStatfs(t *testing.T) {
	old := statfs
	t.Cleanup(func() { statfs = old })
	statfs = func(string) (fsStat, error) {
		return fsStat{TotalBytes: 1000, UsedBytes: 900, UsedInodes: 42}, nil
	}
	u, err := MeasureUsage(t.TempDir(), 0, 0, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if u.Source != SourceStatfs || u.Bytes != 900 || u.Files != 42 || u.CapacityBytes != 1000 || u.Percent != 90 {
		t.Fatalf("usage = %+v", u)
	}
}

// A network mount's statfs inodes count the exported filesystem, which one
// server can share between many hives. The file count must come from the
// hive's own tree while the bytes stay the filesystem's (hivecommons/hive#21229).
func TestMeasureUsageNetworkMountCountsOwnTree(t *testing.T) {
	old := statfs
	t.Cleanup(func() { statfs = old })
	// Every export on the server reports the same 4.6M inodes.
	statfs = func(string) (fsStat, error) {
		return fsStat{TotalBytes: 210241585152, UsedBytes: 114539102208, UsedInodes: 4636034, Network: true}, nil
	}
	root := t.TempDir()
	for i := 0; i < 3; i++ {
		write(t, filepath.Join(root, "d", string(rune('a'+i))), "x")
	}
	u, err := MeasureUsage(root, 0, 0, testNow)
	if err != nil {
		t.Fatal(err)
	}
	// root + d + three files.
	if u.Files != 5 || u.Source != SourceStatfsWalk {
		t.Fatalf("file count did not come from the hive's tree: %+v", u)
	}
	if u.Bytes != 114539102208 || u.CapacityBytes != 210241585152 {
		t.Fatalf("bytes should still be the filesystem's: %+v", u)
	}
	// The walk cap is reported as a lower bound.
	u, err = MeasureUsage(root, 0, 2, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if !u.Partial || u.Files != 2 {
		t.Fatalf("walk cap not applied: %+v", u)
	}
}

// An unreadable root must not read as an empty volume.
func TestMeasureUsageNetworkMountFallsBackWhenWalkFails(t *testing.T) {
	old := statfs
	t.Cleanup(func() { statfs = old })
	statfs = func(string) (fsStat, error) {
		return fsStat{TotalBytes: 1000, UsedBytes: 900, UsedInodes: 42, Network: true}, nil
	}
	u, err := MeasureUsage(filepath.Join(t.TempDir(), "missing"), 0, 0, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if u.Files != 42 || u.Source != SourceStatfs || u.Partial {
		t.Fatalf("failed walk should fall back to the shared count: %+v", u)
	}
}

// statfs arithmetic saturates instead of wrapping: an 8 EiB export reports
// f_blocks*bsize == 2^63, which used to become a negative capacity
// (hivecommons/hive#21229).
func TestStatfsSaturates(t *testing.T) {
	if got := satMul(8796093022208, 1<<20); got != maxInt64 {
		t.Fatalf("satMul overflow = %d, want %d", got, maxInt64)
	}
	if got := satMul(200502, 1<<20); got != 210241585152 {
		t.Fatalf("satMul normal = %d", got)
	}
	if got := satSub(9223372036854775807, 9223372036853001657); got != 1774150 {
		t.Fatalf("satSub = %d", got)
	}
	if got := satSub(10, 11); got != 0 {
		t.Fatalf("satSub negative = %d", got)
	}
}

func TestMeasureUsageWalkCap(t *testing.T) {
	forceWalk(t)
	root := t.TempDir()
	for i := 0; i < 5; i++ {
		write(t, filepath.Join(root, "d", string(rune('a'+i))), "x")
	}
	u, err := MeasureUsage(root, 1, 3, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if u.Source != SourceWalk || !u.Partial || u.Files != 3 {
		t.Fatalf("walk cap not applied: %+v", u)
	}
}

func TestGuardAllow(t *testing.T) {
	s := DefaultSettings("/data")
	g := newGuard(s)
	cases := map[string]string{
		"/data":                        "outside data root",
		"/etc/passwd":                  "outside data root",
		"relative/path":                "not absolute",
		"/data/beads/scanner":          "protected",
		"/data/home":                   "protected", // contains protected credentials
		"/data/home/.config/gh":        "protected",
		"/data/session-sandbox/s1/wt":  "referenced",
		"/data/home/.cache/go-build/x": "",
		"/data/agents/ghost":           "",
	}
	for path, want := range cases {
		if got := g.allow(path); got != want {
			t.Errorf("allow(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestParseWorktreePorcelain(t *testing.T) {
	out := "worktree /data/home/api\nHEAD abc\nbranch refs/heads/main\n\n" +
		"worktree /data/agents/fixer/wt\nHEAD def\nbranch refs/heads/fix-1\nlocked reason\n\n" +
		"worktree /data/agents/fixer/gone\nHEAD 123\ndetached\nprunable gitdir file points to non-existent location\n"
	got := ParseWorktreePorcelain([]byte(out))
	if len(got) != 3 || got[0].Branch != "main" || got[1].Branch != "fix-1" || !got[1].Locked ||
		!got[2].Detached || !got[2].Prunable {
		t.Fatalf("parsed = %+v", got)
	}
}

func TestIsRotatedLog(t *testing.T) {
	for name, want := range map[string]bool{
		"hive.log":                         false,
		"governor.log":                     false,
		"hive.log.1":                       true,
		"hive.log.gz":                      true,
		"hive-2026-11-01T00-00-00.000.log": true,
		"errors-2026-11-01.log":            true,
	} {
		if got := isRotatedLog(name); got != want {
			t.Errorf("isRotatedLog(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestStartReturnsWhenDisabled(t *testing.T) {
	s := DefaultSettings(t.TempDir())
	s.Enabled = false
	done := make(chan struct{})
	go func() { New(s, nil).Start(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return for a disabled janitor")
	}
}

func TestStartRunsAtStartupAndStopsOnCancel(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	j := f.janitor(f.settings())
	done := make(chan struct{})
	go func() { j.Start(ctx); close(done) }()
	deadline := time.After(10 * time.Second)
	for j.Status().Runs == 0 {
		select {
		case <-deadline:
			t.Fatal("no startup run")
		case <-time.After(10 * time.Millisecond):
		}
	}
	j.Trigger(TriggerManual)
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not stop on cancel")
	}
}

func TestHumanBytes(t *testing.T) {
	for n, want := range map[int64]string{512: "512 B", 1536: "1.5 KiB", 5 << 30: "5.0 GiB"} {
		if got := HumanBytes(n); got != want {
			t.Errorf("HumanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
