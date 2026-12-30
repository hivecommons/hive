package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

const requestTestHead = "aaaaaaaaaa"

// ciRerunRequestFixture is a repository whose App may not re-run anything.
type ciRerunRequestFixture struct {
	c          *Client
	fake       *sharedCIRerunFake
	workflow   string // state of ci-rerun-request.yml, "" when it is not there
	refuse     bool   // GitHub refuses the dispatch
	failRead   int    // reads of the workflow that answer 502 first
	failSend   int    // dispatches that answer 502 first
	// failedJobs is, per attempt, the jobs that failed; nil answers 404.
	failedJobs map[string][]string
	dispatches []map[string]any
}

func newCIRerunRequestFixture(t *testing.T, runs ...sharedCIRerunRun) *ciRerunRequestFixture {
	t.Helper()
	resetCIShutdownRerunLedgerForTest()
	resetCIHeadRerunMemosForTest()
	f := &ciRerunRequestFixture{workflow: workflowStateActive}
	inner, fake := newSharedCIRerunFake(t, nil, []*sharedCIRerunPR{{Number: 1, SHA: requestTestHead, Runs: runs}})
	fake.forbidRerun = true
	f.fake = fake
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, attempt, isAttempt := strings.Cut(strings.TrimSuffix(r.URL.Path, "/jobs"), "/attempts/")
		switch {
		case isAttempt && f.failedJobs != nil:
			jobs := []map[string]any{{"name": "lint", "conclusion": "success"}}
			for _, name := range f.failedJobs[attempt] {
				jobs = append(jobs, map[string]any{"name": name, "conclusion": "failure"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(jobs), "jobs": jobs})
		case strings.HasSuffix(r.URL.Path, "/actions/workflows/"+ciRerunRequestWorkflow):
			if f.failRead > 0 {
				f.failRead--
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if f.workflow == "" {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 5, "state": f.workflow})
		case strings.HasSuffix(r.URL.Path, "/dispatches") && r.Method == http.MethodPost:
			if f.failSend > 0 {
				f.failSend--
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if f.refuse {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"` + writeForbiddenMessage + `"}`))
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.dispatches = append(f.dispatches, body)
			w.WriteHeader(http.StatusNoContent)
		default:
			inner.Config.Handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	f.c = newTestClient(t, srv, "org", []string{"org/repo"})
	f.c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
	f.c.SetCIRerunRequestEnabled(true)
	return f
}

func (f *ciRerunRequestFixture) rerun(t *testing.T, maxPerHead int) CIShutdownRerunOutcome {
	t.Helper()
	resetCIHeadRerunMemosForTest()
	got, err := f.c.RerunNoChangeHead(context.Background(), "org/repo", 1, requestTestHead, "contributor", maxPerHead)
	if err != nil {
		t.Fatalf("re-run: %v", err)
	}
	return got
}

// GitHub refuses the App's re-run: the repository's workflow is asked, once
// per run attempt, and nobody is told that the re-run is forbidden.
func TestRefusedRerunIsRequestedFromTheWorkflow(t *testing.T) {
	f := newCIRerunRequestFixture(t, failedRun(21, 1), failedRun(22, 2))
	for range 2 {
		if got := f.rerun(t, 2); !got.Rerun || got.Skipped != "" {
			t.Fatalf("outcome = %+v, want a re-run", got)
		}
	}
	if len(f.dispatches) != 2 {
		t.Fatalf("requests = %v, want one per run", f.dispatches)
	}
	want := `{"client_payload":{"head_sha":"aaaaaaaaaa","pr":1,"run_id":21},"event_type":"hive.ci-rerun.v1"}`
	if got, _ := json.Marshal(f.dispatches[0]); string(got) != want {
		t.Fatalf("request = %s, want %s", got, want)
	}
	if f.c.CIRerunRefused("org/repo") {
		t.Fatal("the repository reads as refusing re-runs although the workflow took them")
	}
}

// Without a workflow to ask, the refusal reaches the caller as before.
func TestRefusedRerunStaysForbiddenWithoutTheWorkflow(t *testing.T) {
	for name, set := range map[string]func(*ciRerunRequestFixture){
		"setting off":       func(f *ciRerunRequestFixture) { f.c.SetCIRerunRequestEnabled(false) },
		"not installed":     func(f *ciRerunRequestFixture) { f.workflow = "" },
		"disabled":          func(f *ciRerunRequestFixture) { f.workflow = "disabled_manually" },
		"no Contents write": func(f *ciRerunRequestFixture) { f.refuse = true },
		"earlier unanswered": func(f *ciRerunRequestFixture) {
			f.askedAgo(ciRerunRequestAnswerWait+time.Minute, ciRerunRequestMaxAsks)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCIRerunRequestFixture(t, failedRun(21, 1))
			set(f)
			if got := f.rerun(t, 2); got.Rerun || got.Skipped != CIRerunSkippedForbidden {
				t.Fatalf("outcome = %+v, want %s", got, CIRerunSkippedForbidden)
			}
			if len(f.dispatches) != 0 || !f.c.CIRerunRefused("org/repo") {
				t.Fatalf("requests = %v, refused = %v", f.dispatches, f.c.CIRerunRefused("org/repo"))
			}
		})
	}
}

// askedAgo makes the last of times requests for run 21 d old.
func (f *ciRerunRequestFixture) askedAgo(d time.Duration, times int) {
	f.c.ciRerunRequest.asked = map[ciRerunAttempt]ciRerunAsk{{repo: "org/repo", run: 21, attempt: 1}: {at: time.Now().Add(-d), times: times, sent: true}}
}

// A request nobody answered is made again once the repository's cooldown ends.
func TestUnansweredRerunRequestIsRepeatedAfterTheCooldown(t *testing.T) {
	f := newCIRerunRequestFixture(t, failedRun(21, 1))
	f.askedAgo(sharedCIRerunForbiddenTTL+time.Minute, ciRerunRequestMaxAsks)
	if got := f.rerun(t, 2); !got.Rerun || len(f.dispatches) != 1 {
		t.Fatalf("outcome = %+v, requests = %v, want one request", got, f.dispatches)
	}
}

// The workflow refuses a third re-run, so the hive does not ask for one even
// where max_per_head allows it: the head is exhausted, the repository is not
// marked as refusing re-runs.
func TestRerunRequestStopsAtTheWorkflowsLimit(t *testing.T) {
	run := failedRun(21, 1)
	run.Attempt = ciRerunRequestMaxPerRun + 1
	f := newCIRerunRequestFixture(t, run)
	if got := f.rerun(t, 5); got.Rerun || got.Skipped != CIRerunSkippedExhausted {
		t.Fatalf("outcome = %+v, want %s", got, CIRerunSkippedExhausted)
	}
	if len(f.dispatches) != 0 || f.c.CIRerunRefused("org/repo") {
		t.Fatalf("requests = %v, refused = %v", f.dispatches, f.c.CIRerunRefused("org/repo"))
	}
}

// An App that may re-run does so itself.
func TestAllowedRerunIsNotRequested(t *testing.T) {
	f := newCIRerunRequestFixture(t, failedRun(21, 1))
	f.fake.forbidRerun = false
	if got := f.rerun(t, 2); !got.Rerun || len(f.dispatches) != 0 {
		t.Fatalf("outcome = %+v, requests = %v, want a direct re-run", got, f.dispatches)
	}
}

// The fix loop's transient re-run takes the same way.
func TestTransientRerunIsRequestedFromTheWorkflow(t *testing.T) {
	f := newCIRerunRequestFixture(t, failedRun(21, 1))
	got, err := f.c.RerunTransientCIFailures(context.Background(), PullRequest{Repo: "org/repo", Number: 1, HeadSHA: requestTestHead})
	if err != nil || len(got.RunIDs) != 1 || len(f.dispatches) != 1 {
		t.Fatalf("outcome = %+v, %v, requests = %v, want one requested re-run", got, err, f.dispatches)
	}
}

func (f *ciRerunRequestFixture) transient(t *testing.T) TransientCIRerunOutcome {
	t.Helper()
	got, err := f.c.RerunTransientCIFailures(context.Background(), PullRequest{Repo: "org/repo", Number: 1, HeadSHA: requestTestHead})
	if err != nil {
		t.Fatalf("re-run: %v", err)
	}
	return got
}

// ageAsk moves the last request for run 21 past the wait for its answer.
func (f *ciRerunRequestFixture) ageAsk() {
	key := ciRerunAttempt{repo: "org/repo", run: 21, attempt: 1}
	ask := f.c.ciRerunRequest.asked[key]
	ask.at = ask.at.Add(-ciRerunRequestAnswerWait - time.Minute)
	f.c.ciRerunRequest.asked[key] = ask
}

// hivecommons/hive#28257: one failed read of the workflow, or one failed
// request, is neither a refusal nor a spent re-run. The outcome is unsettled,
// so nobody is asked, and a later pass makes the request.
func TestTransientRerunRequestThatFailedIsMadeAgain(t *testing.T) {
	for name, set := range map[string]func(*ciRerunRequestFixture){
		"workflow could not be read": func(f *ciRerunRequestFixture) { f.failRead = 1 },
		"request failed":             func(f *ciRerunRequestFixture) { f.failSend = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			f := newCIRerunRequestFixture(t, failedRun(21, 1))
			set(f)
			for range 2 {
				if got := f.transient(t); got.Settled || got.Skipped != RerunSkippedRequestRetry {
					t.Fatalf("outcome = %+v, want an unsettled %s", got, RerunSkippedRequestRetry)
				}
			}
			if f.c.CIRerunRefused("org/repo") {
				t.Fatal("one failed call marked the repository as refusing re-runs")
			}
			f.ageAsk()
			if got := f.transient(t); !got.Settled || !got.Requested || len(f.dispatches) != 1 {
				t.Fatalf("outcome = %+v, requests = %d, want the request made on a later pass", got, len(f.dispatches))
			}
		})
	}
}

// A request the workflow never answers is repeated, and a person is asked only
// after ciRerunRequestMaxAsks of them.
func TestUnansweredTransientRerunRequestIsRepeatedBeforeItIsForbidden(t *testing.T) {
	f := newCIRerunRequestFixture(t, failedRun(21, 1))
	for n := 1; n <= ciRerunRequestMaxAsks; n++ {
		if got := f.transient(t); !got.Requested || got.Skipped != "" || len(f.dispatches) != n {
			t.Fatalf("request %d: outcome = %+v, requests = %d", n, got, len(f.dispatches))
		}
		f.ageAsk()
	}
	if got := f.transient(t); !got.Settled || got.Requested || got.Skipped != CIRerunSkippedForbidden || len(f.dispatches) != ciRerunRequestMaxAsks {
		t.Fatalf("outcome = %+v, requests = %d, want %s after %d requests", got, len(f.dispatches), CIRerunSkippedForbidden, ciRerunRequestMaxAsks)
	}
}

// A refusal on one pull request says nothing about the next while the
// repository's workflow can be asked.
func TestTransientRerunIsRequestedDuringTheRepositorysCooldown(t *testing.T) {
	f := newCIRerunRequestFixture(t, failedRun(21, 1))
	f.c.markSharedCIRerunForbidden("org/repo")
	if got := f.transient(t); !got.Requested || len(f.dispatches) != 1 {
		t.Fatalf("outcome = %+v, requests = %d, want one request", got, len(f.dispatches))
	}
	f = newCIRerunRequestFixture(t, failedRun(21, 1))
	f.workflow = ""
	f.c.markSharedCIRerunForbidden("org/repo")
	if got := f.transient(t); !got.Settled || got.Skipped != CIRerunSkippedForbidden {
		t.Fatalf("outcome = %+v, want %s where there is no workflow to ask", got, CIRerunSkippedForbidden)
	}
}

// The row can say why nobody but a person can re-run it, and where.
func TestRefusedRerunRecordsWhy(t *testing.T) {
	for want, set := range map[CIRerunNoWay]func(*ciRerunRequestFixture){
		CIRerunNoWayNoWorkflow:       func(f *ciRerunRequestFixture) { f.workflow = "" },
		CIRerunNoWayWorkflowDisabled: func(f *ciRerunRequestFixture) { f.workflow = "disabled_manually" },
		CIRerunNoWayRequestsOff:      func(f *ciRerunRequestFixture) { f.c.SetCIRerunRequestEnabled(false) },
		CIRerunNoWayRequestRefused:   func(f *ciRerunRequestFixture) { f.refuse = true },
		CIRerunNoWayUnanswered: func(f *ciRerunRequestFixture) {
			f.askedAgo(ciRerunRequestAnswerWait+time.Minute, ciRerunRequestMaxAsks)
		},
	} {
		t.Run(string(want), func(t *testing.T) {
			t.Cleanup(func() { ClearCIRerunRefused("org/repo", 1) })
			f := newCIRerunRequestFixture(t, failedRun(21, 1))
			set(f)
			// The second pass is inside the repository's cooldown.
			for range 2 {
				f.rerun(t, 2)
				if got, ok := CIRerunRefusedAt("org/repo", 1, requestTestHead); !ok || got.NoWay != want || got.RunID != 21 {
					t.Fatalf("refusal = %+v, %v, want %s on run 21", got, ok, want)
				}
			}
			// A person adds the workflow and asks again: no cooldown stands.
			f.workflow, f.refuse = workflowStateActive, false
			f.c.SetCIRerunRequestEnabled(true)
			got, err := f.c.RetryRefusedCIRerun(context.Background(), "org/repo", 1, requestTestHead, "contributor", 2)
			if err != nil || !got.Rerun || len(f.dispatches) != 1 {
				t.Fatalf("asked again: %+v, %v, requests = %v, want one request", got, err, f.dispatches)
			}
			if _, still := CIRerunRefusedAt("org/repo", 1, requestTestHead); still {
				t.Fatal("the refusal still stands after the re-run was accepted")
			}
		})
	}
}

// The same check failing in two attempts in a row is a real failure: no third
// run, and nobody is asked for one, also where GitHub refuses the hive.
func TestACheckThatFailsAgainIsNotRerun(t *testing.T) {
	for name, tc := range map[string]struct {
		attempts  map[string][]string
		workflow  string
		wantAgain bool
	}{
		"same check":                       {map[string][]string{"1": {"unit", "docs"}, "2": {"unit"}}, workflowStateActive, true},
		"same check, no way to re-run":     {map[string][]string{"1": {"unit"}, "2": {"unit"}}, "", true},
		"another check":                    {map[string][]string{"1": {"docs"}, "2": {"unit"}}, workflowStateActive, false},
		"the jobs of a run cannot be read": {nil, workflowStateActive, false},
	} {
		t.Run(name, func(t *testing.T) {
			run := failedRun(21, 1)
			run.Attempt = 2
			f := newCIRerunRequestFixture(t, run)
			f.failedJobs, f.workflow = tc.attempts, tc.workflow
			if tc.workflow == "" {
				f.c.markSharedCIRerunForbidden("org/repo")
			}
			t.Cleanup(func() { NoteCIFailedAgain("org/repo", 1, "", nil); ClearCIRerunRefused("org/repo", 1) })
			got := f.rerun(t, 5)
			if again := got.Skipped == CIRerunSkippedFailedAgain; again != tc.wantAgain || again == got.Rerun {
				t.Fatalf("outcome = %+v, want failed again %v", got, tc.wantAgain)
			}
			if checks := CIFailedAgainAt("org/repo", 1, requestTestHead); (len(checks) == 1 && checks[0] == "unit") != tc.wantAgain {
				t.Fatalf("failed again = %v", checks)
			}
			if _, refused := CIRerunRefusedAt("org/repo", 1, requestTestHead); tc.wantAgain && (refused || len(f.dispatches) != 0) {
				t.Fatalf("refused = %v, requests = %v, want neither", refused, f.dispatches)
			}
		})
	}
}
