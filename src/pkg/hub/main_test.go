package hub

import (
	"fmt"
	"log/slog"
	"os"
	"testing"

	"github.com/hivecommons/hive/internal/testutil"
)

// realFetchCommitCompareStatus preserves the production compare fetcher so its
// HTTP behaviour stays directly testable (TestFetchCommitCompareStatusHTTP)
// after TestMain swaps the package var for the offline default below.
var realFetchCommitCompareStatus func(base, head string, logger *slog.Logger) (string, error)

// TestMain isolates the hub test suite from any real Kubernetes cluster.
//
// Why this exists: many hub tests exercise handlers that shell out to `kubectl`
// (rolloutHubToSHA, handleSwitchBranch, triggerAutoUpgrades, ...). Those tests
// usually install a scripted fake kubectl on PATH, but several deliberately run
// a "kubectl fails" branch FIRST, with the real binary still on PATH.
//
// kubectlArgsForCluster builds in-cluster credentials from KUBERNETES_SERVICE_HOST
// and KUBERNETES_SERVICE_PORT. When the suite runs anywhere those are set — most
// importantly inside a hive pod, where agents run the tests — a real kubectl
// reaches the REAL API server using the pod's ServiceAccount, which holds patch
// on the hub Deployment.
//
// That is exactly how the 2026-07-27 outage happened: TestHandleHubSelfUpgrade_Edge
// seeds the SHA cache with the fixture value "target1" and calls
// handleHubSelfUpgrade, producing a literal
//
//	kubectl set image deployment/hive-hub hub=ghcr.io/hivecommons/hive-hub:target1 -n hive-hub
//
// against the live cluster. `target1` was never a published tag, so the new
// ReplicaSet went ImagePullBackOff while the old one kept serving — the hub
// looked healthy for ~20 minutes while silently running stale code.
//
// Clearing these two variables makes kubectlArgsForCluster omit --server/--token,
// so a stray real kubectl has no cluster to talk to and fails locally instead of
// mutating production. Tests that WANT kubectl behavior still get it from their
// scripted fake on PATH, which ignores these flags entirely.
func TestMain(m *testing.M) {
	os.Unsetenv("KUBERNETES_SERVICE_HOST")
	os.Unsetenv("KUBERNETES_SERVICE_PORT")
	// KUBECONFIG could equally point a real kubectl at a real cluster for the
	// non-InCluster branch, so neutralize it to a path that cannot exist.
	os.Setenv("KUBECONFIG", os.DevNull)
	k8sTokenPath = "testdata/no-such-serviceaccount-token"
	k8sCACertPath = "testdata/no-such-serviceaccount-ca.crt"

	// The stable release line is resolved through GHCR in production
	// (activeReleaseLine over the :stable channel digest). Pin it offline so
	// no handler test HEADs the registry; tests that care about the
	// resolution itself swap resolveStableReleaseLine explicitly.
	resolveStableReleaseLine = func(*slog.Logger) string { return fallbackReleaseLine }

	// Provider and forge credentials. The suite is run inside hive pods and on
	// developer machines whose environment carries REAL keys, and handlers
	// under test (GitHub token validation, model probes, the gh wrapper paths)
	// read these straight from os.Getenv. A test that forgets to stub one
	// would silently exercise a live provider on the operator's credit — the
	// #4889-class leak — instead of failing offline. Tests that need a value
	// set it explicitly with t.Setenv. HIVE_HUB_SECRET is scrubbed for the
	// same reason: with it unset, NewHubServer resolves the master through
	// hubSecretPath, which newHubServerForTest points into a per-test TempDir,
	// rather than inheriting whatever master the host process was given.
	for _, key := range []string{
		"OPENAI_API_KEY",
		"CODEX_API_KEY",
		"ANTHROPIC_API_KEY",
		"GITHUB_TOKEN",
		"GH_TOKEN",
		"HIVE_HUB_SECRET",
	} {
		os.Unsetenv(key)
	}

	// Commit-order ancestry resolves are kicked as BACKGROUND goroutines from
	// the heartbeat completion chain, the orphan sweep and triggerAutoUpgrades
	// (commitAtOrAheadOfTarget). Any test that crosses those paths with an
	// unresolved SHA pair — most don't even know they do — would otherwise
	// launch a REAL GitHub compare call with a 10s budget
	// (commitCompareTimeout). One slow call is exactly the 2026-08-17 coverage
	// red at bb2d554d: a leaked resolver outlived three consecutive 2s
	// waitForCommitOrderResolvers deadlines in sha_poll_coverage_test.go, so
	// TestListRepoBranches{,Error} and TestFetchBranchSHAImageReady failed on
	// an otherwise green branch. Default the fetcher to an instant offline
	// error: errors are never cached, so semantics match "resolution pending"
	// (fail-closed — an unknown pair never reads as complete), and tests that
	// need definitive answers already stub via stubCommitCompare or
	// seedCommitOrder. Held under commitOrderMu per the var's contract.
	commitOrderMu.Lock()
	realFetchCommitCompareStatus = fetchCommitCompareStatus
	fetchCommitCompareStatus = func(base, head string, _ *slog.Logger) (string, error) {
		return "", fmt.Errorf("commit-order compare %s...%s: network disabled in unit tests (stub via stubCommitCompare)", base, head)
	}
	commitOrderMu.Unlock()

	// rolloutHubToSHA starts the hub rollout watcher in a goroutine that
	// probes kubectl (and reads scale settings, PATH) for
	// hubRolloutWatchTimeout — minutes past the end of whichever test
	// triggered it. Roughly twenty tests reach a successful rollout
	// (handleHubSelfUpgrade, handleHubAutoUpgrade, the SHA poller, drain and
	// recovery paths); only one stubbed the watcher, so a leaked watcher from
	// TestHandleHubSelfUpgrade_Edge raced scaleSettingsPath writes in
	// TestCurrentHiveClearsStaggerHold and turned v6 coverage red
	// (hivecommons/hive#26495, same class as #25121). Default it to a no-op
	// for the whole package. The watcher's own behaviour is tested directly
	// through watchHubRolloutWithInterval, and stubHubRolloutWatch still
	// swaps in a counting stub where a test needs one.
	hubRolloutWatch = func(*HubServer, string, string) {}

	code := m.Run()
	// Finish the agent-pane guard: probe the run and remove its private
	// TMUX_TMPDIR (hivecommons/hive#24949).
	os.Exit(testutil.FinishTmuxProbe(code))
}
