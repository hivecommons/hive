package dashboard

import (
	"testing"
	"time"
)

// refusedOpenReport is what bin/gh-wrapper.sh tells a worker to print when the
// hive refused its pull request (hivecommons/hive#27695).
const refusedOpenReport = "the hive claim is not live for myorg/repo#601"

func TestIsWorkerFailureReport(t *testing.T) {
	for reason, want := range map[string]bool{
		refusedOpenReport: true,
		"no live hive claim on myorg/repo#601: the claim has lapsed":                                true,
		"this worker holds no task for the issue: the claim has lapsed or was revoked":              true,
		"the fix is on branch fix/601-x but I could not open the pull request":                      true,
		"the hive refused permission to open a pull request":                                        true,
		"git push was rejected by the remote":                                                       true,
		"already fixed by commit abc1234":                                                           false,
		"merged PR #12 already resolves this; my own push was rejected":                             false,
		"the described behaviour is by design":                                                      false,
		"the push notification code path no longer exists":                                          false,
		"the issue asks to claim the domain, which is done outside this repository":                 false,
		"could not reproduce on v6; the crash report is from a build that is no longer distributed": false,
		"": false,
	} {
		if got := isWorkerFailureReport(reason); got != want {
			t.Errorf("isWorkerFailureReport(%q) = %v, want %v", reason, got, want)
		}
	}
}

// A worker that lost its claim says nothing about the issue: the issue goes
// back on offer and nothing offers to close it.
func TestWorkerFailureReportIsNotANoWorkVerdict(t *testing.T) {
	hub, s := covK2Hub(t)
	pushHoldRepos(s, []int{601, 602}, nil)
	finish := func(id string, number int, reason string) bool {
		c := streakConn(id)
		task := pushHoldAssign(c, idleReclaimRepo, number)
		(&wsSession{h: hub, contributor: c}).handleTaskComplete(WSMessage{
			Type: "task_complete", TaskID: task.TaskID, Result: "completed",
			CompletionSignal: completionSignalVerdict, Verdict: completionVerdictNoWorkNeeded, VerdictReason: reason,
		})
		hub.completedMu.Lock()
		defer hub.completedMu.Unlock()
		_, booked := hub.noWorkVerdicts[noPRKey(idleReclaimRepo, number)]
		return booked
	}
	if finish("ct-lost-claim", 601, refusedOpenReport) {
		t.Fatal("a worker's failure report was booked as nothing left to do")
	}
	if got, want := recordedCooldown(t, hub, noPRKey(idleReclaimRepo, 601)), failedTaskCooldownMinutes*time.Minute; got != want {
		t.Fatalf("cooldown = %v, want %v", got, want)
	}
	if !finish("ct-finding", 602, "the described behaviour is by design") {
		t.Fatal("a finding about the issue must still be booked")
	}
}

// The same for a lane worker, whose report reaches the ledger another way.
func TestLaneFailureReportIsNotANoWorkVerdict(t *testing.T) {
	s := newQueueServer(t, statusWith("acme/repo", map[string]any{"number": float64(1), "title": "x"}))
	simpleMode(s, true)
	got := s.recordLaneIssueOutcome("acme/repo", clankerRoleClaimRequest{Number: 1, Outcome: "no_work_needed", Reason: refusedOpenReport}, "bob#1")
	if got["outcome"] != completionVerdictIdle || got["withheld"] != nil {
		t.Fatalf("answer = %v, want an idle turn", got)
	}
	if rec, ok := s.contributeHub.simpleIssueFinding("acme/repo#1", time.Now()); ok {
		t.Fatalf("the row carries a finding: %+v", rec)
	}
}
