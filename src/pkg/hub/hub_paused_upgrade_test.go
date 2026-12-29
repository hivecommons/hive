package hub

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
)

func writeFakeKubectl(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// A paused hub deployment: no set image, no watcher, fault surfaced once.
func TestRolloutHubToSHAPausedDeployment(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	writeFakeKubectl(t, "#!/bin/sh\necho \"$*\" >> "+logPath+"\ncase \"$*\" in *spec.paused*) echo true;; esac\nexit 0\n")

	old := hubImageExists
	hubImageExists = func(string, *slog.Logger) bool { return true }
	t.Cleanup(func() { hubImageExists = old })

	s := bulkTestHub(t)
	for i := 0; i < 2; i++ {
		if err := s.rolloutHubToSHA("abc1234"); err == nil {
			t.Fatal("expected an error while the deployment is paused")
		}
	}
	calls, _ := os.ReadFile(logPath)
	if strings.Contains(string(calls), "set image") || strings.Contains(string(calls), "rollout status") {
		t.Fatalf("paused deployment must not be patched or watched, calls:\n%s", calls)
	}
	if got := s.HubUpgradeFault(); got != hubPausedFaultMessage {
		t.Fatalf("fault = %q, want %q", got, hubPausedFaultMessage)
	}
	if s.hubWatcherRunning {
		t.Fatal("no watcher may start for a paused deployment")
	}
}

// The readiness probe must not use the blocking --timeout=0s form and must
// return within a bounded time when the rollout is incomplete.
func TestHubRolloutReadyNonBlocking(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	writeFakeKubectl(t, "#!/bin/sh\necho \"$*\" >> "+logPath+"\nexit 1\n")
	s := bulkTestHub(t)
	start := time.Now()
	if s.hubRolloutReady() {
		t.Fatal("incomplete rollout reported ready")
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("readiness probe did not return promptly")
	}
	calls, _ := os.ReadFile(logPath)
	if !strings.Contains(string(calls), "--watch=false") || strings.Contains(string(calls), "--timeout=0s") {
		t.Fatalf("probe must use --watch=false, got: %s", calls)
	}
}

// Repeated triggers start at most one watcher.
func TestRolloutHubToSHASingleWatcher(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	// rollout status sleeps so the first watcher stays alive across triggers.
	writeFakeKubectl(t, "#!/bin/sh\necho \"$*\" >> "+logPath+"\ncase \"$*\" in *rollout*) sleep 1; exit 1;; esac\nexit 0\n")
	old := hubImageExists
	hubImageExists = func(string, *slog.Logger) bool { return true }
	t.Cleanup(func() { hubImageExists = old })

	s := bulkTestHub(t)
	watchers := stubHubRolloutWatch(t, s)
	if err := s.rolloutHubToSHA("abc1234"); err != nil {
		t.Fatal(err)
	}
	if err := s.rolloutHubToSHA("abc1234"); err != nil {
		t.Fatal(err)
	}
	s.hubUpgradeMu.Lock()
	running := s.hubWatcherRunning
	s.hubUpgradeMu.Unlock()
	if !running {
		t.Fatal("first trigger should have started a watcher")
	}
	// Wait for the goroutine to enter the watcher, then make sure the second
	// trigger did not start another one.
	testutil.Eventually(t, 5*time.Second, func() bool { return watchers() > 0 }, "the rollout watcher never started")
	if n := watchers(); n != 1 {
		t.Fatalf("watchers started = %d, want 1", n)
	}
}

// The watcher goroutine runs the watcher that was installed when the rollout
// was triggered, and never reads the package variable afterwards: a goroutine
// scheduled late would otherwise race the next test replacing it (#27974).
func TestRolloutHubToSHAReadsWatcherBeforeSpawning(t *testing.T) {
	writeFakeKubectl(t, "#!/bin/sh\nexit 0\n")
	oldImg := hubImageExists
	hubImageExists = func(string, *slog.Logger) bool { return true }
	t.Cleanup(func() { hubImageExists = oldImg })
	oldWatch := hubRolloutWatch
	t.Cleanup(func() { hubRolloutWatch = oldWatch })

	called := make(chan string, 1)
	hubRolloutWatch = func(*HubServer, string, string) { called <- "at trigger" }
	if err := bulkTestHub(t).rolloutHubToSHA("abc1234"); err != nil {
		t.Fatal(err)
	}
	// Replaced before anything synchronizes with the watcher goroutine, so the
	// race detector fails this test if the goroutine reads the variable itself.
	hubRolloutWatch = func(*HubServer, string, string) { called <- "replaced later" }

	select {
	case got := <-called:
		if got != "at trigger" {
			t.Fatalf("watcher run = %q, want the one installed at trigger time", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the rollout watcher never started")
	}
}

// stubHubRolloutWatch replaces the rollout watcher for one test so it cannot
// outlive the test (#25121). Each started watcher blocks until the test ends;
// cleanup then releases it and waits for hubWatcherRunning to drop, so no
// goroutine from this test touches package state after it returns. The
// returned func reports how many watchers were started.
func stubHubRolloutWatch(t *testing.T, s *HubServer) func() int {
	t.Helper()
	release := make(chan struct{})
	var mu sync.Mutex
	started := 0
	old := hubRolloutWatch
	hubRolloutWatch = func(*HubServer, string, string) {
		mu.Lock()
		started++
		mu.Unlock()
		<-release
	}
	// Cleanups run last-registered-first: this one runs after the wait below,
	// so the real watcher comes back even when the wait fails the test.
	t.Cleanup(func() { hubRolloutWatch = old })
	t.Cleanup(func() {
		close(release)
		testutil.Eventually(t, 5*time.Second, func() bool {
			s.hubUpgradeMu.Lock()
			defer s.hubUpgradeMu.Unlock()
			return !s.hubWatcherRunning
		}, "rollout watcher still running after the test ended")
	})
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return started
	}
}
