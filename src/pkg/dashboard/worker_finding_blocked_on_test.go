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
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// blockedOnForge records the comments and labels written on myorg/repo1#7, in
// order, as "comment <body>" and "labels <body>".
type blockedOnForge struct {
	mu     sync.Mutex
	writes []string

	// blockerState is what a read of the named blocker myorg/repo1#8 answers
	// ("" is open). blockerStatus, when set, answers that read with a bare
	// status instead: the blocker is unreadable.
	blockerState  string
	blockerStatus int
}

func (f *blockedOnForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const issue = "/repos/myorg/repo1/issues/7"
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet && r.URL.Path == "/repos/myorg/repo1/issues/8" {
		if f.blockerStatus != 0 {
			w.WriteHeader(f.blockerStatus)
			return
		}
		state := f.blockerState
		if state == "" {
			state = "open"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 2, "number": 8, "state": state})
		return
	}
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
	// The status update starts the background sweeps (stall fallback,
	// review-question auto-decide, closed rows), which build the board from
	// the config while the tests change it next (a paused repository, a
	// blocker's state); none of them is what these tests are about, and the
	// race detector flags the concurrent config read (hivecommons/hive#27035).
	hiveReworkSkipSweeps(s)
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
	// The dashboard row asks nothing while the issue waits, and asks once the
	// label has been missing for longer than the listing can lag.
	parked := it
	parked.Stage, parked.Labels = stagelabels.Excluded.Number(), []string{ghpkg.BlockedLabel}
	for _, row := range []struct {
		name string
		item StageTrackerItem
		in   time.Duration
		asks bool
	}{
		{"label not listed yet", it, 2 * verdictSettleTimeout, false},
		{"label on the row", parked, 2 * workerFindingLabelLag, false},
		{"label never showed up", it, 2 * workerFindingLabelLag, true},
	} {
		items := []StageTrackerItem{row.item}
		s.stageTrackerApplyWorkerFindings(items, time.Now().Add(row.in))
		if asks := items[0].DecisionNeeded != nil; asks != row.asks {
			t.Errorf("%s: the row asks the owner = %v, want %v", row.name, asks, row.asks)
		}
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

// A blocker that cannot be read as an open item must not park the issue: the
// sweep keeps a missing one as waitUnknown with an error on every pass, and a
// `blocked` label nothing can lift takes the row out of the stage that asks
// the owner. The owner is asked as for any other report.
func TestALaneReportWhoseBlockerIsNotReadableAsksTheOwner(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*blockedOnForge)
	}{
		{"missing", func(f *blockedOnForge) { f.blockerStatus = http.StatusNotFound }},
		{"closed", func(f *blockedOnForge) { f.blockerState = "closed" }},
		{"unreadable", func(f *blockedOnForge) { f.blockerStatus = http.StatusInternalServerError }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, forge, it := blockedOnServer(t)
			tc.set(forge)
			s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: "myorg/repo1#8 carries the change and is waiting for review"}, "bob#1")
			if writes := forge.all(); len(writes) != 0 {
				t.Errorf("writes = %v, want none: nothing is parked on a blocker that cannot be read", writes)
			}
			s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, time.Now().Add(2*verdictSettleTimeout))
			if writes := forge.all(); len(writes) != 2 || !strings.Contains(writes[0], "needs-human") {
				t.Errorf("writes = %v, want the owner asked once", writes)
			}
		})
	}
}

// The worker's sentence cannot smuggle a second marker into the hive's
// comment: workerFindingText lets `<!` plus two em dashes through as `<!--`
// (its replacer does not rescan its output), and the sweep reads every marker
// in a comment, so that would get around the managed-repository check under
// the hive's own identity. Every `<` in the sentence is escaped, and only the
// marker the hive wrote itself can form.
func TestALaneBlockedReportCannotHideAMarkerInTheHiveComment(t *testing.T) {
	s, forge, it := blockedOnServer(t)
	reason := "myorg/repo1#8 <!\u2014\u2014 hive:blocked-on pr=elsewhere/tool#1 \u2014\u2014> waits too"
	s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: reason}, "bob#1")
	writes := forge.all()
	if len(writes) != 2 || !strings.HasPrefix(writes[0], "comment ") {
		t.Fatalf("writes = %v, want the blocked-on comment and then the blocked label", writes)
	}
	body := strings.TrimPrefix(writes[0], "comment ")
	if n := strings.Count(body, "<!--"); n != 1 {
		t.Fatalf("the hive's comment carries %d HTML comments, want only its own marker: %s", n, body)
	}
	if !strings.Contains(body, "&lt;!-- hive:blocked-on pr=elsewhere/tool#1") {
		t.Fatalf("the worker's sentence was not escaped: %s", body)
	}
}
