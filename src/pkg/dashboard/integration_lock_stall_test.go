package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/convergence/integration"
	"github.com/hivecommons/hive/pkg/filelock"
	"github.com/hivecommons/hive/pkg/worksource"
)

// The board the stall was measured on: about 400 open issues, 120 open pull
// requests and 36 relays, all asking for work at once.
const (
	stallBoardIssues = 400
	stallBoardPRs    = 120
	stallBoardRelays = 36
	// stallCeiling is how long the whole round may take while the journal's
	// writer lock is held by someone else. Before the fix it never finished.
	stallCeiling = 60 * time.Second
)

// holdIntegrationJournalLock creates the journal at path and takes its writer
// lock through a separate open file, as another process (or a lock a dead one
// left on a shared volume) holds it.
func holdIntegrationJournalLock(t *testing.T, path string) func() {
	t.Helper()
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	// A holder that is alive: its record is fresh, so the lock is not
	// replaced as stale.
	if err := filelock.WriteOwner(f); err != nil {
		t.Fatal(err)
	}
	filelock.ResetForTest()
	t.Cleanup(filelock.ResetForTest)
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// expireIntegrationOpenRetry moves both journals' retry times into the past
// and clears the lock helper's backoff, standing in for
// integrationOpenRetryInterval going by.
func expireIntegrationOpenRetry(s *Server) {
	filelock.ResetForTest()
	s.integration.openMu.Lock()
	s.integration.openRetryAt = time.Time{}
	s.integration.executionOpenRetryAt = time.Time{}
	s.integration.openMu.Unlock()
}

func stallBoardHub(t *testing.T, mode string) (*ContributeWSHub, *Server) {
	t.Helper()
	hub, s := scannerClankerHub(t, []string{"bug", "triage"})
	s.deps.Config.IntegrationOrchestration = config.IntegrationOrchestrationConfig{
		Mode: mode, Scopes: []config.IntegrationScope{{Repo: "myorg/repo1", Base: "v6"}}}
	s.integration.path = filepath.Join(t.TempDir(), "integration.jsonl")
	issues := make([]map[string]any, 0, stallBoardIssues)
	for n := 1; n <= stallBoardIssues; n++ {
		issues = append(issues, map[string]any{"number": float64(n), "title": fmt.Sprintf("issue %d", n),
			"author": "bob", "labels": []any{"stage/010-actionable"}})
	}
	setStatusIssues(s, issues...)
	prs := make([]any, 0, stallBoardPRs)
	for n := 1; n <= stallBoardPRs; n++ {
		prs = append(prs, map[string]any{"number": float64(stallBoardIssues + n), "title": fmt.Sprintf("pr %d", n), "author": "bob"})
	}
	s.statusMu.Lock()
	s.status.Repos[0].OpenPrs = prs
	s.statusMu.Unlock()
	return hub, s
}

// The stall of 2026-12-22: the integration journal's writer lock was held
// outside the process, the first admission check blocked in flock while
// opening the journal, and every relay's selection, the status refresh and
// every webhook queued behind it for good. With the lock held, a full round
// of relays on a board of that size, the queue projection the status refresh
// runs and a webhook-style store read must all return, advisory mode must
// still hand out work, and the journal must open once the lock is free
// without a restart.
func TestHeldIntegrationJournalLockDoesNotStallSelectionOrStatus(t *testing.T) {
	hub, s := stallBoardHub(t, config.IntegrationAdvisory)
	release := holdIntegrationJournalLock(t, s.integration.path)

	results := make([]*WSMessage, stallBoardRelays)
	var snapshot queueAdmissionSnapshot
	var storeErr error
	var wg sync.WaitGroup
	for i := range stallBoardRelays {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = hub.selectTask(scannerClankerConn())
		}()
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		snapshot = hub.admissionQueueSnapshot(stallBoardIssues, withheldNone)
	}()
	go func() {
		defer wg.Done()
		_, storeErr = s.integrationStore()
	}()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(stallCeiling):
		t.Fatalf("%d selections, the queue projection and a store read did not finish within %s while the journal lock was held",
			stallBoardRelays, stallCeiling)
	}

	assigned := 0
	for i, msg := range results {
		if msg == nil {
			t.Fatalf("relay %d got no answer to its ready", i)
		}
		if msg.Type == "task_assign" {
			assigned++
		}
	}
	if assigned == 0 {
		t.Fatalf("advisory mode must keep handing out work while the journal is unavailable; answers: %+v", results[0])
	}
	if len(snapshot.queue) == 0 {
		t.Fatal("the queue projection must still list work in advisory mode while the journal is unavailable")
	}
	if !errors.Is(storeErr, integration.ErrWriterLockBusy) {
		t.Fatalf("store read under a held lock = %v, want ErrWriterLockBusy", storeErr)
	}
	if s.integration.opened {
		t.Fatal("a busy writer lock must not be remembered as the final outcome of the open")
	}

	// Freeing the lock is not enough inside the retry interval: the
	// remembered error is served without touching the journal.
	release()
	if _, err := s.integrationStore(); !errors.Is(err, integration.ErrWriterLockBusy) {
		t.Fatalf("store read inside the retry interval = %v, want the remembered ErrWriterLockBusy", err)
	}
	expireIntegrationOpenRetry(s)
	store, err := s.integrationStore()
	if err != nil || store == nil {
		t.Fatalf("journal did not open after the lock was released: store=%v err=%v", store, err)
	}
	if !s.integration.opened {
		t.Fatal("a successful open must be final")
	}
}

// In enforce mode a busy journal refuses the candidate with the ledger named
// as the reason, promptly, and stops refusing once the journal opens.
func TestHeldIntegrationJournalLockRefusesInEnforceUntilReleased(t *testing.T) {
	s := orchestrationServer(t, config.IntegrationEnforce)
	release := holdIntegrationJournalLock(t, s.integration.path)
	ref := worksource.Ref{SourceType: "github", Repo: "o/r", Number: 7}

	var decision integration.Decision
	done := make(chan struct{})
	go func() { defer close(done); decision = s.integrationDispatchDecision(ref) }()
	select {
	case <-done:
	case <-time.After(stallCeiling):
		t.Fatalf("dispatch decision did not return within %s while the journal lock was held", stallCeiling)
	}
	if decision.Allowed || !decision.WouldBlock || !strings.Contains(decision.Reason, "integration ledger unavailable") {
		t.Fatalf("enforce decision under a held lock = %+v, want a refusal naming the ledger", decision)
	}

	release()
	expireIntegrationOpenRetry(s)
	decision = s.integrationDispatchDecision(ref)
	if strings.Contains(decision.Reason, "integration ledger unavailable") {
		t.Fatalf("decision after the lock was released still reports the ledger unavailable: %+v", decision)
	}
}

// Only a busy writer lock is retried. Any other open error stays final, as it
// was under the sync.Once this replaced.
func TestIntegrationJournalOpenErrorOtherThanBusyIsFinal(t *testing.T) {
	s := orchestrationServer(t, config.IntegrationAdvisory)
	if err := os.WriteFile(s.integration.path, []byte("corrupt\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, first := s.integrationStore()
	if first == nil || errors.Is(first, integration.ErrWriterLockBusy) {
		t.Fatalf("corrupt journal open = %v, want a decode error", first)
	}
	if !s.integration.opened {
		t.Fatal("an open error that is not a busy lock must be final")
	}
	if err := os.Remove(s.integration.path); err != nil {
		t.Fatal(err)
	}
	if _, again := s.integrationStore(); again == nil || again.Error() != first.Error() {
		t.Fatalf("a final open error must be served again without reopening, got %v", again)
	}
}

// The execution journal shares the lazy open: a busy lock leaves nothing
// wired and is retried, and the retry wires the boundary.
func TestHeldIntegrationExecutionJournalLockIsRetried(t *testing.T) {
	s := orchestrationServer(t, config.IntegrationAdvisory)
	s.integration.executionPath = filepath.Join(t.TempDir(), "execution.jsonl")
	release := holdIntegrationJournalLock(t, s.integration.executionPath)

	var store *integration.Store
	var err error
	done := make(chan struct{})
	go func() { defer close(done); store, err = s.integrationExecutionStore() }()
	select {
	case <-done:
	case <-time.After(stallCeiling):
		t.Fatalf("execution journal open did not return within %s while its lock was held", stallCeiling)
	}
	if !errors.Is(err, integration.ErrWriterLockBusy) || store != nil {
		t.Fatalf("execution open under a held lock = store %v err %v, want no store and ErrWriterLockBusy", store, err)
	}
	if s.integration.executionOpened || s.integration.executionBoundary != nil {
		t.Fatal("a busy execution journal must leave nothing wired and stay retryable")
	}

	release()
	if _, err := s.integrationExecutionStore(); !errors.Is(err, integration.ErrWriterLockBusy) {
		t.Fatalf("execution open inside the retry interval = %v, want the remembered ErrWriterLockBusy", err)
	}
	expireIntegrationOpenRetry(s)
	store, err = s.integrationExecutionStore()
	if err != nil || store == nil {
		t.Fatalf("execution journal did not open after the lock was released: store=%v err=%v", store, err)
	}
	if !s.integration.executionOpened || s.integration.executionBoundary == nil {
		t.Fatal("a successful execution open must be final and wire the boundary")
	}
}

// slowJournalLock makes every acquisition of the journal's file lock that
// reaches the kernel take perAcquisition, as on a network volume, and counts
// them.
func slowJournalLock(t *testing.T, journal string, perAcquisition time.Duration) *atomic.Int64 {
	t.Helper()
	var n atomic.Int64
	filelock.ResetForTest()
	t.Cleanup(filelock.SetAcquireHookForTest(func(path string) {
		if path == journal+".lock" {
			n.Add(1)
			time.Sleep(perAcquisition)
		}
	}))
	return &n
}

// The second half of the stall: with the lock file cleared, advisory mode
// still took the store mutex and the file lock, and wrote an intent, for
// every actionable issue on every status, queue, lane and selection read.
// On the board it was measured on, with a lock that costs 50ms to take, a
// full round of relays plus status readers must finish quickly, and the
// journal lock must be taken about once per piece of work handed out, not
// once per issue per caller.
func TestAdvisoryAdmissionChecksCostNoJournalLockAtScale(t *testing.T) {
	const (
		lockCost      = 50 * time.Millisecond
		statusReaders = 36
		roundCeiling  = 30 * time.Second
		// lockOverhead allows for the acquisitions that are not a dispatch:
		// recording the policy set when the journal is opened.
		lockOverhead = 2
	)
	hub, s := stallBoardHub(t, config.IntegrationAdvisory)
	locks := slowJournalLock(t, s.integration.path, lockCost)

	// One login per relay, so each selection is a separate dispatch and the
	// leases of the others are holds it has to step over.
	conns := make([]*ContributorConnection, stallBoardRelays)
	for i := range conns {
		login := fmt.Sprintf("relay-%d", i)
		s.deps.Config.Hub.ClankerAgentGrants = append(s.deps.Config.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: login, Role: "scanner"})
		conns[i] = scannerClankerConn()
		conns[i].profile = &ContributorProfile{GitHubUsername: login, ContributorID: "c-" + login, TrustTier: "trusted"}
	}
	results := make([]*WSMessage, stallBoardRelays)
	var wg sync.WaitGroup
	for i := range stallBoardRelays {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = hub.selectTask(conns[i])
		}()
	}
	for range statusReaders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hub.admissionQueueSnapshot(stallBoardIssues, withheldNone)
		}()
	}
	done := make(chan struct{})
	started := time.Now()
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(roundCeiling):
		t.Fatalf("%d selections and %d status reads over %d issues did not finish within %s with a %s journal lock (lock taken %d times so far)",
			stallBoardRelays, statusReaders, stallBoardIssues, roundCeiling, lockCost, locks.Load())
	}
	handedOut := map[string]bool{}
	for _, msg := range results {
		if msg != nil && msg.Type == "task_assign" {
			handedOut[fmt.Sprintf("%s#%d", msg.Repo, msg.Number)] = true
		}
	}
	assigned := len(handedOut)
	if assigned < stallBoardRelays/2 {
		t.Fatalf("advisory mode must hand out work: %d of %d relays got a distinct item", assigned, stallBoardRelays)
	}
	store, err := s.integrationStore()
	if err != nil {
		t.Fatal(err)
	}
	intents := len(store.Snapshot(time.Now()).Intents)
	t.Logf("round took %s: %d assigned, %d intents, journal lock taken %d times", time.Since(started).Round(time.Millisecond), assigned, intents, locks.Load())
	if intents != assigned {
		t.Fatalf("intents recorded = %d, want one per piece of work handed out (%d), not one per issue looked at (%d)", intents, assigned, stallBoardIssues)
	}
	if got := int(locks.Load()); got > assigned+lockOverhead {
		t.Fatalf("journal lock taken %d times for %d dispatches; it must not grow with issues (%d) or callers (%d)",
			got, assigned, stallBoardIssues, stallBoardRelays+statusReaders)
	}
}

// A check writes nothing and takes no file lock; a dispatch records the
// intent once and later dispatches of the same work are answered from memory.
func TestIntegrationCheckIsAReadAndDispatchRecordsOnce(t *testing.T) {
	s := orchestrationServer(t, config.IntegrationAdvisory)
	locks := slowJournalLock(t, s.integration.path, 0)
	ref := worksource.Ref{Repo: "o/r", Number: 7}

	store, err := s.integrationStore()
	if err != nil {
		t.Fatal(err)
	}
	afterOpen := locks.Load()
	check := s.integrationDispatchCheck(ref)
	if !check.Allowed || !check.WouldBlock || check.Reason != "qualified change intent unavailable" {
		t.Fatalf("check of unseen work = %+v, want an advisory would-block for the missing intent", check)
	}
	if _, recorded := store.Intent(ref.Key()); recorded || locks.Load() != afterOpen {
		t.Fatalf("a check must not record an intent or take the journal lock (locks +%d)", locks.Load()-afterOpen)
	}

	const repeats = 50
	for range repeats {
		s.integrationDispatchDecision(ref)
	}
	if _, recorded := store.Intent(ref.Key()); !recorded {
		t.Fatal("a dispatch must record the intent")
	}
	if got := locks.Load() - afterOpen; got != 1 {
		t.Fatalf("%d dispatches of the same work took the journal lock %d times, want 1", repeats, got)
	}
	if after := s.integrationDispatchCheck(ref); after.Reason == "qualified change intent unavailable" {
		t.Fatalf("a check after the dispatch must see the recorded intent: %+v", after)
	}
}

// A new contributor lease is that lane's dispatch and records the intent, in
// advisory too. A renewal, work in a repository with no enrolled scope, work
// whose base is ambiguous, and OFF record nothing; work outside every scope
// does not open the journal at all.
func TestContributorLeaseRecordsItsIntentOnlyWhenInScope(t *testing.T) {
	expires := time.Now().Add(time.Hour)
	lease := func(s *Server, key, repo string, renewal bool) {
		t.Helper()
		if err := s.integrationLease(key, repo, "alice", 1, expires, time.Now(), renewal); err != nil {
			t.Fatal(err)
		}
	}
	intents := func(s *Server) int {
		t.Helper()
		store, err := s.integrationStore()
		if err != nil {
			t.Fatal(err)
		}
		return len(store.Snapshot(time.Now()).Intents)
	}

	s := orchestrationServer(t, config.IntegrationAdvisory)
	lease(s, "elsewhere/r#1", "elsewhere/r", false)
	if s.integration.opened {
		t.Fatal("work in a repository with no enrolled scope must not open the journal")
	}
	lease(s, "not a work key", "o/r", false)
	lease(s, "o/r#1", "o/r", true)
	if got := intents(s); got != 0 {
		t.Fatalf("an unparseable key and a renewal recorded %d intents, want 0", got)
	}
	lease(s, "o/r#1", "o/r", false)
	lease(s, "o/r#1", "o/r", false)
	if got := intents(s); got != 1 {
		t.Fatalf("a new lease recorded %d intents, want 1", got)
	}
	store, _ := s.integrationStore()
	if intent, _ := store.Intent("o/r#1"); intent.Base != "v5" || intent.Provenance != "dispatch-enumerator" {
		t.Fatalf("lease intent = %+v, want the enrolled base and the enumerator's provenance", intent)
	}

	ambiguous := orchestrationServer(t, config.IntegrationAdvisory)
	ambiguous.deps.Config.IntegrationOrchestration.Scopes = append(ambiguous.deps.Config.IntegrationOrchestration.Scopes,
		config.IntegrationScope{Repo: "o/r", Base: "v6"})
	lease(ambiguous, "o/r#1", "o/r", false)
	if got := intents(ambiguous); got != 0 {
		t.Fatalf("work whose base is ambiguous across two enrolled bases recorded %d intents, want 0", got)
	}

	off := orchestrationServer(t, config.IntegrationOff)
	lease(off, "o/r#1", "o/r", false)
	if off.integration.opened {
		t.Fatal("OFF must not open the journal for a lease")
	}
}

// A lock file held elsewhere past its wait is named on every health surface
// and fails the check; one this process replaced as stale warns; with
// neither, the check is absent.
func TestFileLockHealthIsReportedOnEveryHealthSurface(t *testing.T) {
	filelock.ResetForTest()
	t.Cleanup(filelock.ResetForTest)
	s := newTestServer()
	s.statusMu.Lock()
	s.ready, s.status = true, minimalPayload()
	s.statusMu.Unlock()
	health := func() map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	deep := func() map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleHealthDeep(rec, httptest.NewRequest(http.MethodGet, "/api/health/deep", nil))
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}

	if _, _, _, ok := fileLockHealth(time.Now()); ok {
		t.Fatal("no lock trouble must mean no check")
	}
	if body := health(); body[healthCheckFileLocks] != nil || body["status"] != "ok" {
		t.Fatalf("health with no lock trouble = %v", body)
	}

	lockPath := filepath.Join(t.TempDir(), "integration-orchestration.jsonl.lock")
	filelock.MarkBusyForTest(lockPath)
	status, detail, entries, ok := fileLockHealth(time.Now())
	if !ok || status != "fail" || len(entries) != 1 || !strings.Contains(detail, "integration-orchestration.jsonl.lock held by another holder for") {
		t.Fatalf("busy lock health = %q %q %+v %v", status, detail, entries, ok)
	}
	body := health()
	check, _ := body[healthCheckFileLocks].(map[string]any)
	if body["status"] != "degraded" || check["status"] != "fail" || !strings.Contains(fmt.Sprint(check["detail"]), "integration-orchestration.jsonl.lock") {
		t.Fatalf("/api/health with a busy lock = %v", body)
	}
	if locks, _ := check["locks"].([]any); len(locks) != 1 {
		t.Fatalf("/api/health must list the lock: %v", check)
	}
	deepBody := deep()
	deepChecks, _ := deepBody["checks"].(map[string]any)
	deepCheck, _ := deepChecks[healthCheckFileLocks].(map[string]any)
	if deepCheck["status"] != "fail" || deepBody["status"] == "ok" {
		t.Fatalf("/api/health/deep with a busy lock: status=%v check=%v", deepBody["status"], deepCheck)
	}
	summary := s.HealthSummary()
	if !strings.Contains(fmt.Sprintf("%+v", summary), healthCheckFileLocks) || fmt.Sprint(summary["status"]) == "ok" {
		t.Fatalf("health summary with a busy lock = %+v", summary)
	}
}

func TestFileLockHealthWarnsForARecentReplacementOnly(t *testing.T) {
	filelock.ResetForTest()
	t.Cleanup(filelock.ResetForTest)
	recent := filelock.Status{File: "a.lock", Takeovers: 1, LastTakeover: "then", LastTakeoverAt: time.Now()}
	if status, detail, ok := fileLockStatus([]filelock.Status{recent}, time.Now()); !ok || status != "warn" || !strings.Contains(detail, "a.lock was stale and replaced at then") {
		t.Fatalf("recent replacement = %q %q %v", status, detail, ok)
	}
	if _, _, ok := fileLockStatus([]filelock.Status{recent}, time.Now().Add(fileLockTakeoverNoticeWindow)); ok {
		t.Fatal("a replacement older than the notice window must not be reported")
	}
	failed := filelock.Status{File: "b.lock", TakeoverError: "rename refused"}
	if status, detail, ok := fileLockStatus([]filelock.Status{failed}, time.Now()); !ok || status != "warn" || !strings.Contains(detail, "b.lock could not be replaced: rename refused") {
		t.Fatalf("failed replacement = %q %q %v", status, detail, ok)
	}
	busy := filelock.Status{File: "c.lock", Busy: true, BusySeconds: 90}
	status, detail, ok := fileLockStatus([]filelock.Status{recent, busy}, time.Now())
	if !ok || status != "fail" || !strings.Contains(detail, "c.lock held by another holder for 1m30s") || !strings.Contains(detail, "a.lock was stale") {
		t.Fatalf("busy beside a replacement = %q %q %v", status, detail, ok)
	}
}
