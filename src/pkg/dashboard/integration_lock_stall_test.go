package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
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
	if err := filelock.WriteOwner(f, filelock.Owner{}); err != nil {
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
	// The retry interval runs from the end of the attempt, which itself
	// waited out the lock.
	if quiet := time.Until(s.integration.openRetryAt); quiet < integrationOpenRetryInterval-time.Second {
		t.Fatalf("only %s of quiet left after a busy open, want about %s", quiet, integrationOpenRetryInterval)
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
	if quiet := time.Until(s.integration.executionOpenRetryAt); quiet < integrationOpenRetryInterval-time.Second {
		t.Fatalf("only %s of quiet left after a busy execution open, want about %s", quiet, integrationOpenRetryInterval)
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
			<-time.After(perAcquisition)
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

// A journal that replay refuses (the limit the frozen-writer tests name: a
// torn record inside the journal itself) does not stop the hive. The
// integration ledger alone is degraded: advisory keeps dispatching with the
// reason recorded, enforce refuses the enrolled scope, the health endpoint
// answers, and the mode can still be switched off.
func TestRefusedIntegrationJournalDegradesOnlyTheLedger(t *testing.T) {
	for _, mode := range []string{config.IntegrationAdvisory, config.IntegrationEnforce} {
		t.Run(mode, func(t *testing.T) {
			s := orchestrationServer(t, mode)
			seed, err := integration.Open(s.integration.path)
			if err != nil {
				t.Fatal(err)
			}
			for n := 1; n <= 2; n++ {
				intent := integration.Intent{Version: integration.SchemaVersion, Key: fmt.Sprintf("o/r#%d", n), Repo: "o/r", Base: "v5",
					Generation: 1, Plan: "unresolved", PlanNode: fmt.Sprintf("o/r#%d", n), Confidence: "unknown",
					Provenance: "dispatch-enumerator", ObservedAt: time.Now()}
				if err := seed.EnsureIntent(intent); err != nil {
					t.Fatal(err)
				}
			}
			f, err := os.OpenFile(s.integration.path, os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteAt([]byte("\x00torn\x00"), 40); err != nil {
				t.Fatal(err)
			}
			_ = f.Close()

			if _, err := s.integrationStore(); err == nil {
				t.Fatal("a journal with a torn record must be refused")
			}
			decision := s.integrationDispatchDecision(worksource.Ref{Repo: "o/r", Number: 1})
			if !decision.WouldBlock || !strings.Contains(decision.Reason, "integration ledger unavailable") ||
				decision.Allowed != (mode == config.IntegrationAdvisory) {
				t.Fatalf("%s decision with a refused journal = %+v", mode, decision)
			}
			if other := s.integrationDispatchDecision(worksource.Ref{Repo: "elsewhere/r", Number: 1}); !other.Allowed || other.WouldBlock {
				t.Fatalf("work outside the enrolled scope must be untouched: %+v", other)
			}
			s.statusMu.Lock()
			s.ready, s.status = true, minimalPayload()
			s.statusMu.Unlock()
			rec := httptest.NewRecorder()
			s.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("/api/health with a refused journal = %d", rec.Code)
			}
			request := httptest.NewRequest(http.MethodPut, "/api/config/integration-orchestration", strings.NewReader(`{"mode":"off"}`))
			request.Header.Set("X-Hive-Role", "owner")
			request.Header.Set(ownerRoleVerifiedHeader, "true")
			response := httptest.NewRecorder()
			s.handleIntegrationConfigPut(response, request)
			if response.Code != http.StatusOK || s.integrationConfig().Mode != config.IntegrationOff {
				t.Fatalf("switching off with a refused journal = %d %s", response.Code, response.Body)
			}
		})
	}
}

// The journal lock settings come from the configuration: they are handed to
// the journal when it is opened and when the configuration is saved, a save
// that leaves them out keeps the stored values, and values out of range are
// refused.
func TestIntegrationLockTimingIsConfigurable(t *testing.T) {
	t.Cleanup(func() {
		integration.SetLockTiming(config.DefaultIntegrationLockWait, config.DefaultIntegrationLockStaleAfter)
	})
	s := orchestrationServer(t, config.IntegrationAdvisory)
	s.deps.Config.IntegrationOrchestration.LockWait = 3 * time.Second
	s.deps.Config.IntegrationOrchestration.LockStaleAfter = 5 * time.Minute
	if _, err := s.integrationStore(); err != nil {
		t.Fatal(err)
	}
	if wait, stale := integration.LockTiming(); wait != 3*time.Second || stale != 5*time.Minute {
		t.Fatalf("lock timing after open = %s %s, want the configured values", wait, stale)
	}
	put := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPut, "/api/config/integration-orchestration", strings.NewReader(body))
		request.Header.Set("X-Hive-Role", "owner")
		request.Header.Set(ownerRoleVerifiedHeader, "true")
		response := httptest.NewRecorder()
		s.handleIntegrationConfigPut(response, request)
		return response
	}
	// A save from the dialog carries no lock settings: the stored ones stay.
	if response := put(`{"mode":"advisory","scopes":[{"repo":"o/r","base":"v5"}]}`); response.Code != http.StatusOK {
		t.Fatalf("save without lock settings = %d %s", response.Code, response.Body)
	}
	stored := s.deps.Config.IntegrationOrchestration
	if stored.LockWait != 3*time.Second || stored.LockStaleAfter != 5*time.Minute {
		t.Fatalf("a save without lock settings reset them: %s %s", stored.LockWait, stored.LockStaleAfter)
	}
	// A save that names them changes them and applies them at once.
	body := fmt.Sprintf(`{"mode":"advisory","scopes":[{"repo":"o/r","base":"v5"}],"lock_wait":%d,"lock_stale_after":%d}`,
		int64(4*time.Second), int64(6*time.Minute))
	if response := put(body); response.Code != http.StatusOK {
		t.Fatalf("save with lock settings = %d %s", response.Code, response.Body)
	}
	if wait, stale := integration.LockTiming(); wait != 4*time.Second || stale != 6*time.Minute {
		t.Fatalf("lock timing after save = %s %s", wait, stale)
	}
	// Out of range is refused and changes nothing.
	body = fmt.Sprintf(`{"mode":"advisory","scopes":[{"repo":"o/r","base":"v5"}],"lock_stale_after":%d}`, int64(time.Second))
	if response := put(body); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "lock bounds invalid") {
		t.Fatalf("save with a stale threshold below the minimum = %d %s", response.Code, response.Body)
	}
	if _, stale := integration.LockTiming(); stale != 6*time.Minute {
		t.Fatalf("a refused save changed the lock timing: %s", stale)
	}
}

// A soak of the board the stall was measured on: 36 relays asking for work
// and 36 status readers, round after round, with a journal lock that costs
// 50ms to take, for the time given in LOCKTEST_SOAK (for example 3m). It is
// skipped without that variable: it is minutes long by design. Every call
// must stay under a latency bound, the journal lock must be taken about once
// per piece of work handed out over the whole run, and the goroutine count
// must come back to where it started.
func TestAdvisoryBoardSoakWithASlowJournalLock(t *testing.T) {
	raw := os.Getenv("LOCKTEST_SOAK")
	if raw == "" {
		t.Skip("set LOCKTEST_SOAK to a duration to run the soak")
	}
	soak, err := time.ParseDuration(raw)
	if err != nil {
		t.Fatalf("LOCKTEST_SOAK=%q: %v", raw, err)
	}
	const (
		lockCost       = 50 * time.Millisecond
		statusReaders  = 36
		callCeiling    = 10 * time.Second
		goroutineSlack = 20
		lockOverhead   = 2
	)
	hub, s := stallBoardHub(t, config.IntegrationAdvisory)
	locks := slowJournalLock(t, s.integration.path, lockCost)
	conns := make([]*ContributorConnection, stallBoardRelays)
	for i := range conns {
		login := fmt.Sprintf("relay-%d", i)
		s.deps.Config.Hub.ClankerAgentGrants = append(s.deps.Config.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: login, Role: "scanner"})
		conns[i] = scannerClankerConn()
		conns[i].profile = &ContributorProfile{GitHubUsername: login, ContributorID: "c-" + login, TrustTier: "trusted"}
	}
	baseline := runtime.NumGoroutine()
	var slowestSelect, slowestStatus atomic.Int64
	observe := func(slowest *atomic.Int64, started time.Time) {
		took := int64(time.Since(started))
		for {
			current := slowest.Load()
			if took <= current || slowest.CompareAndSwap(current, took) {
				return
			}
		}
	}
	handedOut := map[string]bool{}
	var handedMu sync.Mutex
	rounds, peakGoroutines := 0, 0
	deadline := time.Now().Add(soak)
	for time.Now().Before(deadline) {
		rounds++
		var wg sync.WaitGroup
		for i := range conns {
			wg.Add(1)
			go func() {
				defer wg.Done()
				started := time.Now()
				msg := hub.selectTask(conns[i])
				observe(&slowestSelect, started)
				if msg != nil && msg.Type == "task_assign" {
					handedMu.Lock()
					handedOut[fmt.Sprintf("%s#%d", msg.Repo, msg.Number)] = true
					handedMu.Unlock()
				}
			}()
		}
		for range statusReaders {
			wg.Add(1)
			go func() {
				defer wg.Done()
				started := time.Now()
				hub.admissionQueueSnapshot(stallBoardIssues, withheldNone)
				observe(&slowestStatus, started)
			}()
		}
		if n := runtime.NumGoroutine(); n > peakGoroutines {
			peakGoroutines = n
		}
		wg.Wait()
	}
	settled := runtime.NumGoroutine()
	t.Logf("soak %s: %d rounds, %d distinct items handed out, journal lock taken %d times, slowest selection %s, slowest status read %s, goroutines baseline %d peak %d settled %d",
		soak, rounds, len(handedOut), locks.Load(), time.Duration(slowestSelect.Load()).Round(time.Millisecond),
		time.Duration(slowestStatus.Load()).Round(time.Millisecond), baseline, peakGoroutines, settled)
	if slow := time.Duration(slowestSelect.Load()); slow > callCeiling {
		t.Fatalf("slowest selection took %s, ceiling %s", slow, callCeiling)
	}
	if slow := time.Duration(slowestStatus.Load()); slow > callCeiling {
		t.Fatalf("slowest status read took %s, ceiling %s", slow, callCeiling)
	}
	if got := int(locks.Load()); got > len(handedOut)+lockOverhead {
		t.Fatalf("journal lock taken %d times for %d items handed out over %d rounds", got, len(handedOut), rounds)
	}
	if settled > baseline+goroutineSlack {
		t.Fatalf("goroutines did not settle: %d at the start, %d at the end", baseline, settled)
	}
	if peakGoroutines > baseline+stallBoardRelays+statusReaders+goroutineSlack {
		t.Fatalf("goroutines peaked at %d, more than one round's callers over the baseline %d", peakGoroutines, baseline)
	}
}
