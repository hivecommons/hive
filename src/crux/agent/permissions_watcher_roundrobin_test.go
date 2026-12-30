package agent

import (
	"os"
	"path/filepath"
	"testing"
)

// roundRobinSandbox points the watcher seams at a temp tree shaped like the
// production volume: one small credential-critical watched root (.claude),
// two large watched roots (.cache, .local) and two shared repo clones under
// the shared parent. The large roots and the clones are the deferred set the
// round-robin rotates through (deferredWatchRoots: watched order first, then
// ReadDir-sorted clones). Everything is restored on cleanup, and DevUID /
// NodeGID point at this process so the chmod arms are reachable unprivileged.
func roundRobinSandbox(t *testing.T) (small, cache, local, repoA, repoB string) {
	t.Helper()
	root := t.TempDir()

	origWatched, origShared, origGoose := WatchedHomeDirs, SharedRepoParent, GooseLogsDir
	origUID, origGID := DevUID, NodeGID
	t.Cleanup(func() {
		WatchedHomeDirs, SharedRepoParent, GooseLogsDir = origWatched, origShared, origGoose
		DevUID, NodeGID = origUID, origGID
		resetPermWarnDedupe()
	})
	resetPermWarnDedupe()

	home := filepath.Join(root, "home")
	small = filepath.Join(home, ".claude")
	cache = filepath.Join(home, ".cache")
	local = filepath.Join(home, ".local")
	WatchedHomeDirs = []string{small, cache, local}
	SharedRepoParent = home
	GooseLogsDir = filepath.Join(root, "goose-logs")
	DevUID, NodeGID = os.Getuid(), os.Getgid()

	// The watched roots exist up front, as they do in production, so a round
	// that walks one of them descends into it instead of spending the tick on
	// ensureWatchedDirs re-creating it.
	for _, dir := range []string{small, cache, local} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir watched root %s: %v", dir, err)
		}
	}
	repoA = mkRepoDir(t, home, "repo-a")
	repoB = mkRepoDir(t, home, "repo-b")
	return small, cache, local, repoA, repoB
}

// tightened re-narrows a directory the watcher already widened, so a later
// round can be proven to repair it again (or, for the deferred roots, to have
// left it alone).
func tightened(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, tooTightDirMode); err != nil {
		t.Fatalf("chmod %s: %v", dir, err)
	}
}

// assertTight / assertWidened bracket the round-robin contract: a widened dir
// carries the group bits fixEntry adds, a still-tight one does not.
func assertTight(t *testing.T, what, dir string) {
	t.Helper()
	if got := statMode(t, dir); got&0o070 != 0 {
		t.Errorf("%s was widened to %v by a round it must not walk (round-robin regressed)", what, got)
	}
}

func assertWidened(t *testing.T, what, dir string) {
	t.Helper()
	if got := statMode(t, dir); got&DirPerms != DirPerms {
		t.Errorf("%s still narrow at %v after its round (repair missing)", what, got)
	}
}

// TestFixPermissionsRoundWalksOneDeferredRootPerTick pins the bounded sweep
// (#28608): every round repairs the small credential-critical roots, but walks
// exactly ONE deferred root — the large trees (.cache, .local) and the shared
// repo clones rotate — so a tick costs one large tree instead of the whole
// volume. Without the round-robin (a round walking every root), the round-0
// assertions on the untouched deferred roots fail.
func TestFixPermissionsRoundWalksOneDeferredRootPerTick(t *testing.T) {
	small, cache, local, repoA, repoB := roundRobinSandbox(t)

	// One too-narrow dir per tree, plus one inside each clone.
	smallDir := filepath.Join(small, "creds")
	cacheDir := filepath.Join(cache, "v123")
	localDir := filepath.Join(local, "state")
	repoADir := filepath.Join(repoA, "src")
	repoBDir := filepath.Join(repoB, "src")
	for _, dir := range []string{smallDir, cacheDir, localDir, repoADir, repoBDir} {
		mkTightDir(t, dir)
	}

	// Deferred order: watched (.cache, .local) then ReadDir-sorted clones
	// (repo-a, repo-b). Round 0 walks .cache only.
	fixPermissionsRound(quietLogger(), 0)
	assertWidened(t, "small root (.claude) on round 0", smallDir)
	assertWidened(t, ".cache on round 0", cacheDir)
	assertTight(t, ".local before its round", localDir)
	assertTight(t, "clone repo-a before its round", repoADir)
	assertTight(t, "clone repo-b before its round", repoBDir)

	// Small roots keep every-tick repair latency: re-break .claude and prove
	// the next round fixes it even though that round's deferred slot is .local.
	tightened(t, smallDir)
	fixPermissionsRound(quietLogger(), 1)
	assertWidened(t, "small root (.claude) re-broken before round 1", smallDir)
	assertWidened(t, ".local on round 1", localDir)
	assertTight(t, "clone repo-a before its round", repoADir)
	assertTight(t, "clone repo-b before its round", repoBDir)

	fixPermissionsRound(quietLogger(), 2)
	assertWidened(t, "clone repo-a on round 2", repoADir)
	assertTight(t, "clone repo-b before its round", repoBDir)

	fixPermissionsRound(quietLogger(), 3)
	assertWidened(t, "clone repo-b on round 3", repoBDir)
}

// TestFixPermissionsRoundCyclesPastFullSweep proves the rotation wraps rather
// than stops: once every deferred root has had its round, the next rounds
// start over, so a re-broken large tree is repaired within one full cycle
// (roots × interval) — the coverage bound the bounded sweep trades for the
// per-tick cost bound.
func TestFixPermissionsRoundCyclesPastFullSweep(t *testing.T) {
	_, cache, local, repoA, _ := roundRobinSandbox(t)

	cacheDir := filepath.Join(cache, "v123")
	localDir := filepath.Join(local, "state")
	repoADir := filepath.Join(repoA, "src")
	mkTightDir(t, cacheDir)
	mkTightDir(t, localDir)
	mkTightDir(t, repoADir)

	// One full cycle (4 deferred roots) repairs every deferred root.
	for round := 0; round < 4; round++ {
		fixPermissionsRound(quietLogger(), round)
	}
	assertWidened(t, ".cache after a full cycle", cacheDir)
	assertWidened(t, ".local after a full cycle", localDir)
	assertWidened(t, "clone repo-a after a full cycle", repoADir)

	// The round after a full cycle wraps back to the first deferred root.
	tightened(t, cacheDir)
	fixPermissionsRound(quietLogger(), 4) // 4 % 4 == 0 → .cache again
	assertWidened(t, ".cache on the wrapped round", cacheDir)
}

// TestFixPermissionsStillWalksEverything pins the synchronous entry point the
// watcher loop no longer uses per tick: fixPermissions remains the complete
// one-pass sweep over every watched root and clone, so direct callers (and
// the tests that pin single-pass semantics) keep their contract.
func TestFixPermissionsStillWalksEverything(t *testing.T) {
	_, cache, _, repoA, repoB := roundRobinSandbox(t)

	cacheDir := filepath.Join(cache, "v123")
	repoADir := filepath.Join(repoA, "src")
	repoBDir := filepath.Join(repoB, "src")
	mkTightDir(t, cacheDir)
	mkTightDir(t, repoADir)
	mkTightDir(t, repoBDir)

	fixPermissions(quietLogger())

	assertWidened(t, ".cache in the full sweep", cacheDir)
	assertWidened(t, "clone repo-a in the full sweep", repoADir)
	assertWidened(t, "clone repo-b in the full sweep", repoBDir)
}

// TestRunPermissionsWatcherRotatesDeferredRootsThroughTheLoop pins the loop
// wiring end to end: the ticker must hand fixPermissionsRound an incrementing
// round, not a constant, or every tick would re-walk the same deferred root
// and the second clone would never be repaired. Two clones under the sandbox
// shared parent are the deferred set; both must come back widened within the
// standard watcher poll timeout (full coverage = 2 ticks at 20ms).
func TestRunPermissionsWatcherRotatesDeferredRootsThroughTheLoop(t *testing.T) {
	root, startWatcher := startWatcherSandbox(t)

	repoA := mkRepoDir(t, filepath.Join(root, "home"), "repo-a")
	repoB := mkRepoDir(t, filepath.Join(root, "home"), "repo-b")
	repoADir := filepath.Join(repoA, "src")
	repoBDir := filepath.Join(repoB, "src")
	mkTightDir(t, repoADir)
	mkTightDir(t, repoBDir)

	startWatcher()

	waitFor(t, "first clone (round 0) widened", func() bool {
		return statMode(t, repoADir)&DirPerms == DirPerms
	})
	waitFor(t, "second clone (round 1) widened", func() bool {
		return statMode(t, repoBDir)&DirPerms == DirPerms
	})
}
