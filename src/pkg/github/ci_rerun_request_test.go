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
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/workflows/"+ciRerunRequestWorkflow):
			if f.workflow == "" {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 5, "state": f.workflow})
		case strings.HasSuffix(r.URL.Path, "/dispatches") && r.Method == http.MethodPost:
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
		"setting off":        func(f *ciRerunRequestFixture) { f.c.SetCIRerunRequestEnabled(false) },
		"not installed":      func(f *ciRerunRequestFixture) { f.workflow = "" },
		"disabled":           func(f *ciRerunRequestFixture) { f.workflow = "disabled_manually" },
		"no Contents write":  func(f *ciRerunRequestFixture) { f.refuse = true },
		"earlier unanswered": func(f *ciRerunRequestFixture) { f.askedAgo(ciRerunRequestAnswerWait + time.Minute) },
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

func (f *ciRerunRequestFixture) askedAgo(d time.Duration) {
	f.c.ciRerunRequest.asked = map[ciRerunAttempt]time.Time{{repo: "org/repo", run: 21, attempt: 1}: time.Now().Add(-d)}
}

// A request nobody answered is made again once the repository's cooldown ends.
func TestUnansweredRerunRequestIsRepeatedAfterTheCooldown(t *testing.T) {
	f := newCIRerunRequestFixture(t, failedRun(21, 1))
	f.askedAgo(sharedCIRerunForbiddenTTL + time.Minute)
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
