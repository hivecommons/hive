package dashboard

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// refusedOpenReport is what bin/gh-wrapper.sh tells a worker to print when the
// hive refused its pull request (hivecommons/hive#27695).
const refusedOpenReport = "the hive claim is not live for myorg/repo#601"

func TestIsWorkerFailureReport(t *testing.T) {
	for reason, want := range map[string]bool{
		refusedOpenReport: true,
		"the hive's claim is not live for this issue":                                               true,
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
		"by design: an expired claim is released, and the claim is dropped once it has expired":     false,
		"works as designed: a non-fast-forward push is rejected by the remote":                      false,
		"the code already handles this: a push that failed is retried":                              false,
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

// hivecommons/hive#27695: every relay pushes under the hive App's one login, so
// a branch pushed that way is taken up only for the session the hub last gave
// the issue to, whatever issue a refused worker names.
func TestRefusedWorkerGetsNoPullRequestForAnotherWorkersBranch(t *testing.T) {
	const repo, number = "myorg/repo1", 7
	owner := prAskWorker("w1", "s1", "ct-1", repo, number)
	other := prAskWorker("w2", "s2", "ct-2", repo, number)
	start := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name    string
		given   []*ContributorConnection
		takenUp bool
	}{
		{name: "the worker the issue was given to", given: []*ContributorConnection{owner}, takenUp: true},
		{name: "a worker that never had the issue", given: []*ContributorConnection{other}},
		{name: "a worker whose issue went to another one later", given: []*ContributorConnection{owner, other}},
		{name: "no record of who had the issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, s := covK2Hub(t)
			var pushRead, issueRead atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/repos/myorg/repo1/activity":
					pushRead.Store(true)
					_, _ = io.WriteString(w, `[{"ref":"refs/heads/fix/7-thing","activity_type":"push","timestamp":"`+
						time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)+`","actor":{"login":"hive-test[bot]"}}]`)
				case r.URL.Path == "/repos/myorg/repo1/issues/7":
					// Read only once a branch was found. Closed ends it here.
					issueRead.Store(true)
					_, _ = io.WriteString(w, `{"number":7,"title":"Fix the thing","state":"closed"}`)
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				}
			}))
			t.Cleanup(srv.Close)
			gh := ghpkg.NewClientForTest(srv.URL, "myorg", []string{"repo1"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			gh.SetAppBotLogin("hive-test[bot]")
			gh.SetParkTextContributor(func(string) bool { return true })
			s.deps.GHClient = gh
			for i, c := range tc.given {
				hub.noteIssueAssigned(c, c.currentTask, start.Add(time.Duration(i)*time.Minute))
			}

			hub.openPushedBranchPRAfterRefusal(owner, repo, number)

			if !pushRead.Load() {
				t.Fatal("the pushes were never read")
			}
			if issueRead.Load() != tc.takenUp {
				t.Fatalf("branch taken up = %v, want %v", issueRead.Load(), tc.takenUp)
			}
		})
	}
}

// A claim someone took from the worker gets no pull request for its branch; one
// the hub itself cleared up is what the pushed branch is rescued for.
func TestWithdrawnClaimGetsNoPullRequest(t *testing.T) {
	const repo, number = "myorg/repo1", 7
	for _, tc := range []struct {
		name    string
		release func(t *testing.T, hub *ContributeWSHub, l *claims.Ledger, c *ContributorConnection)
		opens   bool
	}{
		{name: "a person released it", release: func(t *testing.T, _ *ContributeWSHub, l *claims.Ledger, c *ContributorConnection) {
			l.ReleaseByHolderID(identityOf(c), "stop, this is the wrong fix")
		}},
		{name: "an operator requeued the task", release: func(t *testing.T, hub *ContributeWSHub, _ *claims.Ledger, c *ContributorConnection) {
			hub.bookAndRevokeReleased([]releaseTarget{{conn: c, task: *c.currentTask}}, "wrong fix", "yanked by operator")
		}},
		{name: "the lease ran out", opens: true, release: func(t *testing.T, _ *ContributeWSHub, l *claims.Ledger, c *ContributorConnection) {
			l.ReleaseByHolderID(identityOf(c), claims.ReasonLeaseExpired)
		}},
		{name: "the hub revoked the lease", opens: true, release: func(t *testing.T, hub *ContributeWSHub, _ *claims.Ledger, c *ContributorConnection) {
			hub.revokeLease(identityOf(c), c.currentTask.TaskID)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, s, l := claimsHub(t)
			var pushRead atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/activity") {
					pushRead.Store(true)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `[]`)
			}))
			t.Cleanup(srv.Close)
			gh := ghpkg.NewClientForTest(srv.URL, "myorg", []string{"repo1"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			gh.SetParkTextContributor(func(string) bool { return true })
			s.deps.GHClient = gh
			c := prAskWorker("w1", "s1", "ct-1", repo, number)
			if err := hub.recordLease(identityOf(c), "ct-1", repo, number, "contributor", 3, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := l.Claim(claims.Request{Repo: repo, Issue: number, Holder: "w1", HolderID: identityOf(c), Kind: claims.KindContributor, Session: "s1"}); err != nil {
				t.Fatal(err)
			}
			tc.release(t, hub, l, c)
			if _, held := l.Lookup(repo, number); held {
				t.Fatal("the claim was not released")
			}

			hub.openPushedBranchPRAfterRefusal(c, repo, number)
			if got := pushRead.Swap(false); got != tc.opens {
				t.Fatalf("after a refusal: pushed branch looked for = %v, want %v", got, tc.opens)
			}
			hub.openPushedBranchPRForTask(c, c.currentTask, time.Now().Add(-time.Hour))
			if got := pushRead.Load(); got != tc.opens {
				t.Fatalf("after an idle task: pushed branch looked for = %v, want %v", got, tc.opens)
			}
		})
	}
}

// A real blocker may still be answered by closing the issue; a worker's own
// failure may not (hivecommons/hive#27695).
func TestBlockedFindingOffersCloseUnlessTheWorkerFailed(t *testing.T) {
	for reason, offers := range map[string]bool{
		"":                                    true,
		"the vendor has to publish the key":   true,
		"git push was rejected by the remote": false,
	} {
		got := noWorkVerdictRecord{Blocked: true, Reason: reason}.issueFinding()
		if strings.Contains(got, "or close it?") != offers {
			t.Errorf("reason %q: finding = %q, want a close offer: %v", reason, got, offers)
		}
	}
}

// hivecommons/hive#28202: a forge failure while opening the pull request for a
// pushed branch is tried again instead of leaving the work without one.
func TestOpenPushedBranchPR_RetriesAfterForgeFailure(t *testing.T) {
	const repo, number = "myorg/repo1", 7
	old := pushedBranchRetryDelays
	pushedBranchRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { pushedBranchRetryDelays = old })

	hub, s := covK2Hub(t)
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/activity") {
			if reads.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `{"message":"bad gateway"}`)
				return
			}
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(srv.Close)
	gh := ghpkg.NewClientForTest(srv.URL, "myorg", []string{"repo1"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	gh.SetParkTextContributor(func(string) bool { return true })
	s.deps.GHClient = gh

	hub.openPushedBranchPR(repo, number, "w1", time.Now().Add(-time.Hour))
	if got := reads.Load(); got < 2 {
		t.Fatalf("the pushes were read %d time(s); a forge failure must be tried again", got)
	}
}
