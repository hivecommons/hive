package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#22615: a fix queued for a PR that a stack PR then
// carries is dropped at the task boundary, so the relay gets no fix-pr for
// a constituent whose code the stack already carries and tests.
func TestFixQueueDropsPRCarriedByStack(t *testing.T) {
	hub, _ := covK2Hub(t)
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "alice", TrustTier: "contributor"}); err != nil {
		t.Fatal(err)
	}
	got := captureFixDispatch(hub)
	carried := bareNudge(1600)
	carried.Reason = "ci-a"
	hub.Nudge(context.Background(), carried)
	fixPRStates(hub, nil)
	var asked []string
	hub.fixCarriedHook = func(repo string, number int, head string) (int, bool) {
		asked = append(asked, repo)
		return 1660, number == 1600
	}
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(c); msg != nil {
		t.Fatalf("selectFixTask = %+v, want nil (no fix-pr for a carried PR)", msg)
	}
	if len(*got) != 0 {
		t.Fatalf("dispatched %+v for a carried PR", *got)
	}
	if st := hub.FixQueueStatus("alice"); st.Queued != 0 || st.InFlight != 0 {
		t.Fatalf("status = %+v, want the carried PR out of the queue", st)
	}
	if len(asked) == 0 || asked[0] != "hivecommons/hive" {
		t.Fatalf("carried lookup asked %v, want owner/name hivecommons/hive", asked)
	}
}

// The fix-pr instruction forbids empty retrigger commits and names the
// re-run API, the runner-queue back-off and the native-stack rule
// (hivecommons/hive#22615: a relay answered a runner shutdown with an empty
// "ci: re-run after runner shutdown" commit on 30 carried PRs).
func TestFixPRInstructionRetriggerRulesNameStacksAndQueueBackoff(t *testing.T) {
	text := fixPRInstruction([]WSFixPR{{Repo: "tuna-os/tuna-desktop", Number: 1, HeadSHA: "abc"}}, fixqueue.ModeSpawn)
	for _, want := range []string{
		"NEVER push an empty, no-op or amend-only commit to restart CI",
		"rerun-failed-jobs",
		"gh run rerun <run-id> --failed",
		"status=queued",
		"stack PR",
		"gh stack rebase",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("fix-pr instruction lacks %q:\n%s", want, text)
		}
	}
	rerouted := fixPRInstruction([]WSFixPR{{Repo: "o/r", Number: 2, RerouteFrom: "bob"}}, fixqueue.ModeSpawn)
	if !strings.Contains(rerouted, "NEVER push an empty") {
		t.Errorf("rerouted fix-pr instruction lacks the retrigger rule:\n%s", rerouted)
	}
}

// hivecommons/hive#25505: ghost runs (zero jobs, queued since 2026-12-07)
// held the raw queued total_count above 100, so every fix-pr agent stopped
// "waiting on runners" while the real queue was empty.
func TestFixPRInstructionQueueCheckIgnoresGhostRuns(t *testing.T) {
	text := fixPRInstruction([]WSFixPR{{Repo: "hivecommons/hive", Number: 25476, HeadSHA: "0df08b7fcd7e"}}, fixqueue.ModeSpawn)
	for _, want := range []string{
		"actions/runs?status=queued&per_page=100",
		"(.run_started_at // .created_at) | fromdateiso8601",
		"(now - 86400)",
		"if it is 20 or more, do not re-run",
		"Never use the raw `total_count` for this check",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("fix-pr instruction lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "status=queued&per_page=1' --jq .total_count") {
		t.Errorf("fix-pr instruction still counts the raw queued total_count:\n%s", text)
	}
}
