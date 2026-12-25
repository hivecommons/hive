package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// blockedOnForge records the comments and labels written on myorg/repo1#7, in
// order, as "comment <body>" and "labels <body>".
type blockedOnForge struct {
	mu     sync.Mutex
	writes []string
}

func (f *blockedOnForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const issue = "/repos/myorg/repo1/issues/7"
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	var answer any = map[string]any{"id": 1, "number": 7, "name": "blocked", "state": "open"}
	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, issue+"/") {
		kind := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, issue+"/"), "s")
		f.mu.Lock()
		f.writes = append(f.writes, kind+" "+strings.TrimSpace(string(body)))
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		if kind == "label" {
			answer = []map[string]any{{"name": "blocked"}}
		}
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func (f *blockedOnForge) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.writes)
}

func blockedOnServer(t *testing.T) (*Server, *blockedOnForge, StageTrackerItem) {
	t.Helper()
	s, _, it := issueFindingServer(t, &stallFallbackGH{})
	forge := &blockedOnForge{}
	ts := httptest.NewServer(forge)
	t.Cleanup(ts.Close)
	s.deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, covBLogger())
	s.UpdateStatus(statusWith(it.Repo, map[string]any{"number": float64(it.Number), "title": "x"}))
	return s, forge, it
}

// hivecommons/hive#26745: the worker opened hivecommons/forager#412 and reported
// the issue blocked on it. The hive asked the owner, and still asked after the
// pull request had merged.
func TestALaneReportThatNamesItsBlockerWaitsForIt(t *testing.T) {
	s, forge, it := blockedOnServer(t)
	req := clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: "myorg/repo1#8 carries the change and is waiting for review"}
	if got := s.recordLaneIssueOutcome(it.Repo, req, "bob#1"); got["withheld"] != true {
		t.Fatalf("answer = %v", got)
	}
	writes := forge.all()
	if len(writes) != 2 || !strings.HasPrefix(writes[0], "comment ") || !strings.Contains(writes[0], "hive:blocked-on pr=myorg/repo1#8") ||
		!strings.HasPrefix(writes[1], "label ") || !strings.Contains(writes[1], `"blocked"`) {
		t.Fatalf("writes = %v, want the blocked-on comment and then the blocked label", writes)
	}
	sweep := func(at time.Time) {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, at)
	}
	if sweep(time.Now().Add(2 * verdictSettleTimeout)); len(forge.all()) != 2 {
		t.Fatalf("asked the owner while the label was still on its way: %v", forge.all()[2:])
	}
	// The label never showed up on the row: the owner is asked after all.
	if sweep(time.Now().Add(2 * workerFindingLabelLag)); len(forge.all()) != 4 {
		t.Fatalf("writes = %v, want one question once the wait for the label is over", forge.all())
	}
}

// Only a report that starts with another item of a managed repository waits for
// it. Every other one goes to the owner.
func TestALaneReportWithoutABlockerStillAsksTheOwner(t *testing.T) {
	for _, reason := range []string{
		"needs the owner's signing key",
		"the owner must choose, see myorg/repo1#8",
		"elsewhere/tool#8 has to be released first",
		"myorg/repo1#7 cannot be done",
	} {
		t.Run(reason, func(t *testing.T) {
			s, forge, it := blockedOnServer(t)
			s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: reason}, "bob#1")
			if writes := forge.all(); len(writes) != 0 {
				t.Errorf("writes = %v, want none on release", writes)
			}
			s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, time.Now().Add(2*verdictSettleTimeout))
			if writes := forge.all(); len(writes) != 2 || !strings.Contains(writes[0], "needs-human") {
				t.Errorf("writes = %v, want the owner asked once", writes)
			}
		})
	}
}
