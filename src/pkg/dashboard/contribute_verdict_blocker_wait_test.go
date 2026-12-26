package dashboard

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/forager#469 and hivecommons/docs#954: a relay reported the issue
// blocked on an open item, the hive recorded that item, and the row still asked
// the owner what to do next.
func TestARelayReportThatNamesItsBlockerWaitsForIt(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		outcome      ghpkg.VerdictBlockerOutcome
		cycle        bool // myorg/repo1#8 already waits for this issue
		asks         bool
	}{
		{"open pull request", "waiting on myorg/repo1#8 to merge and a tagged release", ghpkg.VerdictBlockerMarked, false, false},
		{"open issue", "waiting on myorg/repo1#8 (the golden test) to land", ghpkg.VerdictBlockerLinked, false, false},
		{"already recorded", "blocked on https://github.com/myorg/repo1/pull/8.", ghpkg.VerdictBlockerAlreadyMarked, false, false},
		{"blocker already closed", "waiting on myorg/repo1#8 to merge", ghpkg.VerdictBlockerClosed, false, true},
		{"only mentions an item", "the owner must choose a name, see myorg/repo1#8", ghpkg.VerdictBlockerLinked, false, true},
		{"opens with the task issue", "#7: the owner must pick a name, see myorg/repo1#8", ghpkg.VerdictBlockerMarked, false, true},
		{"repository this hive does not manage", "waiting on elsewhere/tool#8 to be released", ghpkg.VerdictBlockerMarked, false, true},
		{"both wait for each other", "waiting on myorg/repo1#8 to merge", ghpkg.VerdictBlockerMarked, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, it := issueFindingServer(t, &stallFallbackGH{})
			hub.verdictBlockerRecorder = func(context.Context, string, int, ghpkg.VerdictBlocker) (ghpkg.VerdictBlockerOutcome, error) {
				return tc.outcome, nil
			}
			if tc.cycle {
				hub.markTaskCompletedVerdict(it.Repo, 8, "", completionVerdictBlocked, "bob", "waiting on myorg/repo1#7")
				hub.editNoWorkVerdict("myorg/repo1#8", func(r *noWorkVerdictRecord) { r.WaitsOnBlocker, r.Blocker = true, "myorg/repo1#7" })
			}
			task := &WSTaskAssign{Kind: "issue", Repo: it.Repo, Number: it.Number}
			it.Stage, it.Labels = stagelabels.Excluded.Number(), []string{ghpkg.BlockedLabel}
			// The second report names the same blocker, which the hub does not
			// record twice (forager#469 was reported twice in two hours).
			for report := 1; report <= 2; report++ {
				hub.markTaskCompletedVerdict(it.Repo, it.Number, "", completionVerdictBlocked, "alice", tc.reason)
				hub.recordVerdictBlocker(task, tc.reason)
				items := []StageTrackerItem{it}
				s.stageTrackerApplyWorkerFindings(items, time.Now().Add(2*workerFindingLabelLag))
				if asks := items[0].DecisionNeeded != nil; asks != tc.asks {
					t.Fatalf("report %d: the row asks the owner = %v, want %v", report, asks, tc.asks)
				}
			}
		})
	}
}

// The dedupe cache holds "recorded" for the life of the hub, long after the
// blocker it recorded closed: a report repeated then must not wait on it
// again, or the row sits on a closed blocker for the full wait limit.
func TestARepeatedReportDoesNotWaitOnAClosedBlocker(t *testing.T) {
	fake := &stallFallbackGH{}
	s, hub, it := issueFindingServer(t, fake)
	hub.verdictBlockerRecorder = func(context.Context, string, int, ghpkg.VerdictBlocker) (ghpkg.VerdictBlockerOutcome, error) {
		return ghpkg.VerdictBlockerMarked, nil
	}
	task := &WSTaskAssign{Kind: "issue", Repo: it.Repo, Number: it.Number}
	it.Stage, it.Labels = stagelabels.Excluded.Number(), []string{ghpkg.BlockedLabel}
	asks := func() bool {
		items := []StageTrackerItem{it}
		s.stageTrackerApplyWorkerFindings(items, time.Now().Add(2*workerFindingLabelLag))
		return items[0].DecisionNeeded != nil
	}
	const reason = "waiting on myorg/repo1#8 to merge"
	hub.markTaskCompletedVerdict(it.Repo, it.Number, "", completionVerdictBlocked, "alice", reason)
	hub.recordVerdictBlocker(task, reason)
	if asks() {
		t.Fatal("report 1: the row asks the owner, want waiting on the open blocker")
	}
	// The blocker closes; a later re-delivery of the same verdict must not
	// park the row on it again.
	fake.mu.Lock()
	fake.blocker8State = "closed"
	fake.mu.Unlock()
	hub.markTaskCompletedVerdict(it.Repo, it.Number, "", completionVerdictBlocked, "alice", reason)
	hub.recordVerdictBlocker(task, reason)
	if !asks() {
		t.Fatal("report 2: the row waits on a blocker that has closed, want the owner asked")
	}
}

// Only an item in a managed repository is read again, and anything but a
// readable open item asks the owner.
func TestVerdictBlockerStillOpenReadsOnlyManagedRepos(t *testing.T) {
	for _, tc := range []struct {
		name, repo, body string
		status           int
		reads            bool
		want             bool
	}{
		{"open", "myorg/repo1", `{"number":8,"state":"open"}`, http.StatusOK, true, true},
		{"closed", "myorg/repo1", `{"number":8,"state":"closed"}`, http.StatusOK, true, false},
		{"missing", "myorg/repo1", `{"message":"Not Found"}`, http.StatusNotFound, true, false},
		{"unreadable", "myorg/repo1", `{"message":"Resource not accessible by integration"}`, http.StatusForbidden, true, false},
		{"repository this hive does not manage", "elsewhere/tool", `{"number":8,"state":"open"}`, http.StatusOK, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer ts.Close()
			deps := testDeps(t)
			deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, covBLogger())
			hub := &ContributeWSHub{server: &Server{deps: deps}, logger: covBLogger()}
			if got := hub.verdictBlockerStillOpen(ghpkg.VerdictBlocker{Repo: tc.repo, Number: 8}); got != tc.want {
				t.Errorf("still open = %v, want %v", got, tc.want)
			}
			if got := reads.Load() > 0; got != tc.reads {
				t.Errorf("read the blocker = %v, want %v", got, tc.reads)
			}
		})
	}
}
