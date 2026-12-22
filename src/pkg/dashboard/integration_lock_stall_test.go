package dashboard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/convergence/integration"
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

// expireIntegrationOpenRetry moves both journals' retry times into the past,
// standing in for integrationOpenRetryInterval going by.
func expireIntegrationOpenRetry(s *Server) {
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
