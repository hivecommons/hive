package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// publishCIPressureForTest publishes levels for the test and clears them and
// the relay's once-per-change log state afterwards.
func publishCIPressureForTest(t *testing.T, byRepo map[string]ghpkg.CIPressureStatus) {
	t.Helper()
	ghpkg.SetCIPressure(byRepo)
	t.Cleanup(func() {
		ghpkg.SetCIPressure(nil)
		ciPressureRelayLog.Range(func(k, _ any) bool {
			ciPressureRelayLog.Delete(k)
			return true
		})
	})
}

func TestCIPressureRelayPaused_ByMode(t *testing.T) {
	hub, s := covK2Hub(t)
	publishCIPressureForTest(t, map[string]ghpkg.CIPressureStatus{
		"repo1": {Level: ghpkg.CIPressureLevelBusy, Queued: 9},
		"repo2": {Level: ghpkg.CIPressureLevelNormal},
	})
	for _, tc := range []struct {
		mode, repo string
		want       bool
	}{
		{config.CIPressureModeEnforce, "myorg/repo1", true},
		{config.CIPressureModeEnforce, "myorg/repo2", false},
		{config.CIPressureModeEnforce, "myorg/unprobed", false},
		{config.CIPressureModeObserve, "myorg/repo1", false},
		{config.CIPressureModeOff, "myorg/repo1", false},
	} {
		s.deps.Config.Governor.CIPressureSetting = config.CIPressureConfig{Mode: tc.mode}
		if got := hub.ciPressureRelayPaused(tc.repo); got != tc.want {
			t.Errorf("mode %s repo %s: paused = %v, want %v", tc.mode, tc.repo, got, tc.want)
		}
	}
}

// In enforce with the repo busy, the relay is offered no new issue: the
// negative-ack names the ci_pressure filter and says fix tasks continue.
func TestSelectTask_CIPressureBusyPausesNewIssues(t *testing.T) {
	hub, s := covK2Hub(t)
	oneActionableIssue(s)
	s.deps.Config.Governor.CIPressureSetting = config.CIPressureConfig{Mode: config.CIPressureModeEnforce, Scope: config.CIPressureScopeOrg}
	publishCIPressureForTest(t, map[string]ghpkg.CIPressureStatus{
		"repo1": {Level: ghpkg.CIPressureLevelBusy, Queued: 12, InProgress: 60},
	})

	msg := hub.selectTask(lockScopeConn(hub, "dave", "c-dave"))
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("expected task_unavailable/%s, got %+v", taskUnavailableNoMatchingWork, msg)
	}
	if msg.Filtered[filterCIPressure] != 1 {
		t.Errorf("filtered[%s] = %d, want 1 (%v)", filterCIPressure, msg.Filtered[filterCIPressure], msg.Filtered)
	}
	if msg.Message != ciPressureRelayIdleMessage {
		t.Errorf("message = %q, want the CI pressure idle message", msg.Message)
	}
}
