package hub

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ============================================================
// provision_recovery.go — startup reconciliation and the
// never-attempted / timeout distinction (#21226)
// ============================================================

// recoveryKubectl installs a fake kubectl. ready controls the
// deployment-replicas answer; failApply makes `kubectl apply` exit 1; applyMarker
// (when non-empty) is touched on every apply so a test can prove no second
// apply happened.
func recoveryKubectl(t *testing.T, ready bool, failApply bool, applyMarker string) {
	t.Helper()
	dir := t.TempDir()
	replicas := "0"
	if ready {
		replicas = "1"
	}
	applyExit := "0"
	if failApply {
		applyExit = "1"
	}
	markerLine := ""
	if applyMarker != "" {
		markerLine = ": > \"$RECOVERY_APPLY_MARKER\""
		t.Setenv("RECOVERY_APPLY_MARKER", applyMarker)
	}
	script := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"  *apply*) " + markerLine + " exit " + applyExit + " ;;\n" +
		"  *availableReplicas*) printf '" + replicas + "' ;;\n" +
		"esac\n" +
		"exit 0\n"
	path := filepath.Join(dir, "kubectl")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// resetProvisionQueue simulates the hub restart that loses the in-memory
// queue: a fresh queue with no pending jobs. Callers must restore it after
// draining the jobs this test enqueues.
func resetProvisionQueue(t *testing.T) {
	t.Helper()
	old := provisionQueue
	provisionQueue = newProvisionQueue()
	t.Cleanup(func() {
		provisionWG.Wait()
		provisionQueue = old
	})
}

func recoveryClusterMap() map[string]ClusterConfig {
	return map[string]ClusterConfig{"hive-oke": *dynamicCluster()}
}

// TestReconcileRequeuesQueuedJobLostToRestart proves a record saved as
// provisioning whose in-memory job vanished with a hub restart is requeued at
// startup, actually runs, and ends with the attempt marker and token hash a
// successful apply produces.
func TestReconcileRequeuesQueuedJobLostToRestart(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	// Apply succeeds but is slow enough that the requeue marker is still on the
	// record when this test inspects it; the deployment never reports ready.
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in\n  *apply*) sleep 0.5; exit 0 ;;\nesac\nprintf '{}'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	resetProvisionQueue(t)

	const id = "hosted-lost-repo-abcd"
	if err := saveSaaSHive(&SaaSHive{
		ID: id, Owner: "alice", Org: "acme", Repos: []string{"repo"}, PrimaryRepo: "repo",
		Status: "provisioning", ClusterID: "hive-oke",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	s := &HubServer{logger: provTestLogger(), clusters: recoveryClusterMap()}
	s.reconcileProvisioningQueue()

	h := loadSaaSHive(id)
	if h == nil {
		t.Fatal("record vanished")
	}
	if h.Error != provisionLostQueueError {
		t.Errorf("error = %q, want %q", h.Error, provisionLostQueueError)
	}
	if h.ProvisionRequeues != 1 {
		t.Errorf("provision_requeues = %d, want 1", h.ProvisionRequeues)
	}

	// The requeued job must actually run on the restored queue.
	provisionWG.Wait()
	h = loadSaaSHive(id)
	if h.ProvisionAttemptAt == "" {
		t.Error("requeued job never stamped provision_attempt_at")
	}
	if h.DashboardTokenHash == "" {
		t.Error("requeued job did not complete its apply (no dashboard_token_hash)")
	}
}

// TestReconcileMarksHealthyHiveReadyWithoutReapply proves a record whose
// namespace/deployment is already serving is promoted to running and is never
// re-applied.
func TestReconcileMarksHealthyHiveReadyWithoutReapply(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	marker := filepath.Join(t.TempDir(), "applied")
	recoveryKubectl(t, true, false, marker)
	resetProvisionQueue(t)

	const id = "hosted-healthy-repo-abcd"
	if err := saveSaaSHive(&SaaSHive{
		ID: id, Owner: "alice", Org: "acme", Repos: []string{"repo"}, PrimaryRepo: "repo",
		Status: "provisioning", ClusterID: "hive-oke",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	s := &HubServer{logger: provTestLogger(), clusters: recoveryClusterMap()}
	s.reconcileProvisioningQueue()

	h := loadSaaSHive(id)
	if h.Status != "running" {
		t.Errorf("status = %q, want running", h.Status)
	}
	if h.ProvisionRequeues != 0 {
		t.Errorf("provision_requeues = %d, want 0", h.ProvisionRequeues)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Error("healthy hive was re-applied; expected no kubectl apply")
	}
}

// TestProvisionWatcherRequeuesNeverAttemptedInsteadOfTimeout proves a
// provisioning record older than the timeout but with no attempted job is
// requeued, not marked "provisioning timed out".
func TestProvisionWatcherRequeuesNeverAttemptedInsteadOfTimeout(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	recoveryKubectl(t, false, false, "") // apply succeeds, deployment not ready
	resetProvisionQueue(t)

	oldInterval := provisionPollInterval
	provisionPollInterval = 15 * time.Millisecond
	defer func() { provisionPollInterval = oldInterval }()

	const id = "hosted-never-ran-repo-abcd"
	if err := saveSaaSHive(&SaaSHive{
		ID: id, Owner: "alice", Org: "acme", Repos: []string{"repo"}, PrimaryRepo: "repo",
		Status: "provisioning", ClusterID: "hive-oke",
		// Older than provisionTimeout, but no job ever started.
		CreatedAt: time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	s := &HubServer{logger: provTestLogger(), clusters: recoveryClusterMap()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.startProvisionWatcher(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		h := loadSaaSHive(id)
		if h == nil {
			break
		}
		if h.Status == "error" {
			cancel()
			<-done
			t.Fatalf("never-attempted record was failed: error=%q", h.Error)
		}
		// Wait for the durable attempt marker, not the requeue counter: the
		// watcher persists provision_requeues when it requeues, but the
		// requeued job stamps provision_attempt_at only once its worker
		// goroutine starts, which can trail the requeue by a scheduler slice.
		// Breaking on the counter alone let the final read below see an empty
		// marker and flake (#25976).
		if h.ProvisionAttemptAt != "" {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	<-done
	// Drain the requeued job so the assertions below read a settled record,
	// the same contract TestReconcileRequeuesQueuedJobLostToRestart uses.
	provisionWG.Wait()

	h := loadSaaSHive(id)
	if h == nil {
		t.Fatal("record vanished")
	}
	if h.Error == "provisioning timed out" || h.Status == "error" {
		t.Fatalf("never-attempted record timed out: status=%q error=%q", h.Status, h.Error)
	}
	if h.ProvisionAttemptAt == "" {
		t.Error("never-attempted record was not requeued (no attempt marker)")
	}
	// The in-memory requeued marker keeps the watcher to one requeue per
	// process while the job waits for a slot, and the attempt marker stops
	// requeues once the job starts; the assertion stays a bound, not an exact
	// count, because what it proves is "requeued at least once, within the
	// retry cap".
	if h.ProvisionRequeues < 1 || h.ProvisionRequeues > maxProvisionRequeues {
		t.Errorf("provision_requeues = %d, want 1..%d", h.ProvisionRequeues, maxProvisionRequeues)
	}
}

// TestFailedApplyIsRecordedAndNotRequeued proves a genuinely failed apply keeps
// its error and is not picked up again by a later reconciliation, because it is
// no longer in provisioning.
func TestFailedApplyIsRecordedAndNotRequeued(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	recoveryKubectl(t, false, true, "") // kubectl apply fails
	resetProvisionQueue(t)

	const id = "hosted-fails-repo-abcd"
	if err := saveSaaSHive(&SaaSHive{
		ID: id, Owner: "alice", Org: "acme", Repos: []string{"repo"}, PrimaryRepo: "repo",
		Status: "provisioning", ClusterID: "hive-oke",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	s := &HubServer{logger: provTestLogger(), clusters: recoveryClusterMap()}
	s.reconcileProvisioningQueue()
	provisionWG.Wait()

	h := loadSaaSHive(id)
	if h == nil {
		t.Fatal("record vanished")
	}
	if h.Status != "error" {
		t.Errorf("status = %q, want error", h.Status)
	}
	if !strings.Contains(h.Error, "provisioning failed") {
		t.Errorf("error = %q, want the apply failure text", h.Error)
	}
	requeues := h.ProvisionRequeues

	// A later startup reconciliation must leave the failed record alone.
	s.reconcileProvisioningQueue()
	h = loadSaaSHive(id)
	if h.ProvisionRequeues != requeues {
		t.Errorf("failed apply was requeued again: requeues %d -> %d", requeues, h.ProvisionRequeues)
	}
}

// TestRequeueIsBounded proves recovery stops at maxProvisionRequeues and
// reports a distinct "requeue failed" error instead of retrying forever.
func TestRequeueIsBounded(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	recoveryKubectl(t, false, false, "")
	resetProvisionQueue(t)

	const id = "hosted-exhausted-repo-abcd"
	if err := saveSaaSHive(&SaaSHive{
		ID: id, Owner: "alice", Org: "acme", Repos: []string{"repo"}, PrimaryRepo: "repo",
		Status: "provisioning", ClusterID: "hive-oke", ProvisionRequeues: maxProvisionRequeues,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	s := &HubServer{logger: provTestLogger(), clusters: recoveryClusterMap()}
	s.reconcileProvisioningQueue()

	h := loadSaaSHive(id)
	if h.Status != "error" {
		t.Errorf("status = %q, want error at the requeue bound", h.Status)
	}
	if !strings.HasPrefix(h.Error, provisionRequeueFailedPrefix) {
		t.Errorf("error = %q, want prefix %q", h.Error, provisionRequeueFailedPrefix)
	}
	if h.ProvisionAttemptAt != "" {
		t.Error("bounded record must not be requeued")
	}
}
