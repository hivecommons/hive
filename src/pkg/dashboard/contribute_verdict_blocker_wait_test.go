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
		{"blocker already closed", "waiting on myorg/repo1#8 to merge", ghpkg.VerdictBlockerClosed, false, false},
		{"blocker does not exist", "waiting on myorg/repo1#8 to merge", ghpkg.VerdictBlockerMissing, false, false},
		{"blocker is a parent or child", "waiting on myorg/repo1#8 to merge", ghpkg.VerdictBlockerRelatedIssue, false, false},
		{"blocker is the issue's own fix", "waiting on myorg/repo1#8 to merge", ghpkg.VerdictBlockerOwnFix, false, false},
		{"closed blocker also names an owner action", "waiting on myorg/repo1#8 to merge; the owner must choose a replacement", ghpkg.VerdictBlockerClosed, false, true},
		{"only mentions an item", "the owner must choose a name, see myorg/repo1#8", ghpkg.VerdictBlockerLinked, false, true},
		{"opens with the task issue", "#7: the owner must pick a name, see myorg/repo1#8", ghpkg.VerdictBlockerMarked, false, true},
		{"repository this hive does not manage", "waiting on elsewhere/tool#8 to be released", ghpkg.VerdictBlockerMarked, false, true},
		{"both wait for each other", "waiting on myorg/repo1#8 to merge", ghpkg.VerdictBlockerMarked, true, false},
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

func TestARefusedRecordingDoesNotClearANewerBlockedVerdict(t *testing.T) {
	_, hub, it := issueFindingServer(t, &stallFallbackGH{})
	entered, release := make(chan struct{}), make(chan struct{})
	hub.verdictBlockerRecorder = func(context.Context, string, int, ghpkg.VerdictBlocker) (ghpkg.VerdictBlockerOutcome, error) {
		close(entered)
		<-release
		return ghpkg.VerdictBlockerClosed, nil
	}
	task := &WSTaskAssign{Kind: "issue", Repo: it.Repo, Number: it.Number}
	hub.markTaskCompletedVerdict(it.Repo, it.Number, "", completionVerdictBlocked, "alice", "waiting on myorg/repo1#8")
	first := make(chan struct{})
	go func() {
		defer close(first)
		hub.recordVerdictBlocker(task, "waiting on myorg/repo1#8")
	}()
	<-entered
	key := task.identityKey()
	newer := time.Now().Add(time.Second)
	hub.completedMu.Lock()
	hub.noWorkVerdicts[key] = noWorkVerdictRecord{
		RecordedAt:    newer,
		SuppressHours: completedTaskCooldownHours,
		Reporter:      "carol",
		Reason:        "waiting on myorg/repo1#9",
		Blocked:       true,
	}
	hub.completedTaskCooldown[key] = completedTaskCooldownHours * time.Hour
	hub.completedMu.Unlock()
	close(release)
	<-first
	rec, ok := hub.noWorkVerdictRecordKey(key)
	if !ok || !rec.Blocked || rec.Reporter != "carol" || !rec.RecordedAt.Equal(newer) {
		t.Fatalf("newer blocked verdict was cleared: record=%+v ok=%v", rec, ok)
	}
	hub.completedMu.Lock()
	cooldown := hub.completedTaskCooldown[key]
	hub.completedMu.Unlock()
	if cooldown != completedTaskCooldownHours*time.Hour {
		t.Fatalf("newer verdict cooldown = %s, want %s", cooldown, completedTaskCooldownHours*time.Hour)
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

// The relay spells the blocker as its reason did, but the cycle walk and the
// recorded Blocker key must match the lane path's canonical spelling: a
// case-divergent spelling in a genuine mutual-block cycle would otherwise
// defeat the cycle check and park both issues on each other.
func TestARelayBlockerKeyIsCanonicalForTheCycleWalk(t *testing.T) {
	fake := &stallFallbackGH{}
	s, hub, it := issueFindingServer(t, fake)
	s.UpdateStatus(statusWith(it.Repo))
	hub.verdictBlockerRecorder = func(context.Context, string, int, ghpkg.VerdictBlocker) (ghpkg.VerdictBlockerOutcome, error) {
		return ghpkg.VerdictBlockerMarked, nil
	}
	// Issue 8, recorded through the canonical spelling a lane worker's report
	// uses, waits on this issue: a mutual block.
	hub.markTaskCompletedVerdict(it.Repo, 8, "", completionVerdictBlocked, "bob", "myorg/repo1#7")
	hub.editNoWorkVerdict("myorg/repo1#8", func(r *noWorkVerdictRecord) { r.WaitsOnBlocker, r.Blocker = true, "myorg/repo1#7" })
	task := &WSTaskAssign{Kind: "issue", Repo: it.Repo, Number: it.Number}
	it.Stage, it.Labels = stagelabels.Excluded.Number(), []string{ghpkg.BlockedLabel}
	const reason = "waiting on MyOrg/Repo1#8 to merge" // case-divergent spelling
	hub.markTaskCompletedVerdict(it.Repo, it.Number, "", completionVerdictBlocked, "alice", reason)
	hub.recordVerdictBlocker(task, reason)
	items := []StageTrackerItem{it}
	s.stageTrackerApplyWorkerFindings(items, time.Now().Add(2*workerFindingLabelLag))
	if _, ok := hub.noWorkVerdictRecordKey(task.identityKey()); ok || items[0].DecisionNeeded != nil {
		t.Fatal("a case-divergent blocker spelling hid a mutual-block cycle: the report should be refused")
	}
}

// A re-delivery that arrives inside the first recording's forge round trip
// must not skip the wait flag: it waits for that round trip to settle, then
// notes the wait with its own reason. The first report here only mentions the
// item, so it records the blocker but does not wait on it; the re-delivery
// opens with the item and must. The dedupe-hit seam holds the re-delivery at
// the entry it found, so the first recording is still in flight when it
// waits — closing the release before the re-delivery reached the entry could
// pass through the settled path instead.
func TestARedeliveryInsideTheRecordingWaitsForIt(t *testing.T) {
	fake := &stallFallbackGH{}
	s, hub, it := issueFindingServer(t, fake)
	entered, release := make(chan struct{}), make(chan struct{})
	hub.verdictBlockerRecorder = func(context.Context, string, int, ghpkg.VerdictBlocker) (ghpkg.VerdictBlockerOutcome, error) {
		entered <- struct{}{}
		<-release
		return ghpkg.VerdictBlockerMarked, nil
	}
	hit := make(chan struct{})
	hub.verdictBlockerDedupeHit = func() { hit <- struct{}{} }
	task := &WSTaskAssign{Kind: "issue", Repo: it.Repo, Number: it.Number}
	it.Stage, it.Labels = stagelabels.Excluded.Number(), []string{ghpkg.BlockedLabel}
	const mentions = "the owner must choose a name, see myorg/repo1#8"
	const opensWith = "waiting on myorg/repo1#8 to merge"
	hub.markTaskCompletedVerdict(it.Repo, it.Number, "", completionVerdictBlocked, "alice", mentions)
	first := make(chan struct{})
	go func() { defer close(first); hub.recordVerdictBlocker(task, mentions) }()
	<-entered // the first recording is now inside its forge round trip
	hub.markTaskCompletedVerdict(it.Repo, it.Number, "", completionVerdictBlocked, "alice", opensWith)
	second := make(chan struct{})
	go func() { defer close(second); hub.recordVerdictBlocker(task, opensWith) }()
	<-hit // the re-delivery has found the first recording's entry, still pending
	close(release)
	<-first
	<-second
	items := []StageTrackerItem{it}
	s.stageTrackerApplyWorkerFindings(items, time.Now().Add(2*workerFindingLabelLag))
	if items[0].DecisionNeeded != nil {
		t.Fatal("a re-delivery inside the first recording's round trip skipped the wait flag: the row asks the owner")
	}
}
