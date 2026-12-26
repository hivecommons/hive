package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A relay whose disk was full could not write its per-task footer setting. It
// failed every task it was given in 11 seconds, before any agent started, and
// each failure counted as a worker turn: two of them sent a healthy issue to
// Needs decision (hivecommons/hive#27076, hivecommons/forager#484).
func TestRelayThatCannotWriteItsFooterSettingIsNotAWorkerTurn(t *testing.T) {
	const issue = 27076
	hub, s := covK2Hub(t)
	pushHoldRepos(s, []int{issue}, nil)
	simpleMode(s, true)
	hub.stageStore = stagelabels.NewStore("", nil)
	s.stageStore = hub.stageStore
	key := stagelabels.Key("myorg/repo", issue)
	hub.stageStore.Observe(key, stagelabels.Actionable, "")

	c := streakConn("ct-full-disk")
	for range config.SimpleWorkflowMaxIssueTurns {
		c.currentTask = pushHoldTask("myorg/repo", issue)
		failAssignedTask(t, hub, c, "Cannot update contributor footer setting")
	}

	rec, _ := hub.stageStore.Get(key)
	if got := rec.ReworkRequeue.Count; got != 0 {
		t.Errorf("a relay that could not start the task counted %d worker turns on the issue, want 0", got)
	}
	if _, held := hub.contributorQuotaHoldActive(identityOf(c), time.Now()); !held {
		t.Error("the relay must be held out of work")
	}

	for reason, want := range map[string]bool{
		"Cannot update contributor footer setting":                              true,
		"Cannot restore contributor footer setting":                             true,
		"the relay said Cannot update contributor footer setting, so I stopped": false,
		"tests failed": false,
	} {
		if got := isContributorEnvironmentFailure(reason); got != want {
			t.Errorf("isContributorEnvironmentFailure(%q) = %v, want %v", reason, got, want)
		}
	}
}
