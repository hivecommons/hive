package dashboard

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/filelock"
)

// The durable lane claim ledger (hivecommons/hive#25906): the claim registry
// used to be a process-local map, so a GET served after a restart reported
// claimed_by "-" while the claim POST answered held. These tests pin the
// ledger contract: a claim survives a restart, live stores sharing one file
// refuse the same holders, settlements and the release audit persist too, and
// a lane row distinguishes a real holder from a stale record by its expiry.

// TestLaneClaimLedgerSurvivesRestart pins the acceptance "a claim survives a
// process restart": a claim taken through one store is answered by a fresh
// store built on the same ledger file — the record is visible without
// claiming, a foreign claim is refused by name, and the holder still renews.
func TestLaneClaimLedgerSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	first := newClankerLaneClaimStore()
	first.setLedgerPath(path)
	base := time.Now()
	first.now = func() time.Time { return base }
	if _, status, _ := first.Claim("scanner", "myorg/repo1", 7, "issue_lane", "alice"); status != "claimed" {
		t.Fatalf("claim = %q", status)
	}

	// The restart: a fresh store on the same file knows the claim.
	second := newClankerLaneClaimStore()
	second.setLedgerPath(path)
	rec, ok := second.claimRecord("scanner", "myorg/repo1", 7)
	if !ok || rec.Holder != "alice" || !rec.ExpiresAt.After(base) {
		t.Fatalf("record after restart = %+v ok=%v, want alice holding past base", rec, ok)
	}
	if _, held := second.liveClaim("scanner", "myorg/repo1", 7); !held {
		t.Fatal("claim is not live after restart")
	}
	if _, status, blocked := second.Claim("scanner", "myorg/repo1", 7, "issue_lane", "bob"); status != "held" || blocked == nil || blocked.Holder != "alice" {
		t.Fatalf("foreign claim after restart = %q blocked=%+v, want held by alice", status, blocked)
	}
	renewed, status, _ := second.Renew("scanner", "myorg/repo1", 7, "alice")
	if status != "renewed" || !renewed.ExpiresAt.After(rec.ExpiresAt) {
		t.Fatalf("renew after restart = %q expires %v (was %v)", status, renewed.ExpiresAt, rec.ExpiresAt)
	}

	// The renewal persisted: a third store sees the moved expiry.
	third := newClankerLaneClaimStore()
	third.setLedgerPath(path)
	if rec, ok := third.claimRecord("scanner", "myorg/repo1", 7); !ok || !rec.ExpiresAt.Equal(renewed.ExpiresAt) {
		t.Fatalf("record after renew = %+v ok=%v, want expiry %v", rec, ok, renewed.ExpiresAt)
	}
}

// TestLaneClaimLedgerSharedAcrossLiveStores pins the cross-process contract:
// two live stores on one ledger file see each other's claims and releases, so
// a GET served by one cannot report claimed_by "-" while the claim POST
// answered by the other says held.
func TestLaneClaimLedgerSharedAcrossLiveStores(t *testing.T) {
	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	a := newClankerLaneClaimStore()
	a.setLedgerPath(path)
	b := newClankerLaneClaimStore()
	b.setLedgerPath(path)

	if _, status, _ := a.Claim("scanner", "myorg/repo1", 7, "issue_lane", "alice"); status != "claimed" {
		t.Fatalf("claim = %q", status)
	}
	// b's row read (the stat-gated read path) sees a's claim...
	if rec, ok := b.claimRecord("scanner", "myorg/repo1", 7); !ok || rec.Holder != "alice" {
		t.Fatalf("b's record = %+v ok=%v, want alice", rec, ok)
	}
	// ...and b's claim take (the locked write path) refuses it by name.
	if _, status, blocked := b.Claim("scanner", "myorg/repo1", 7, "issue_lane", "bob"); status != "held" || blocked == nil || blocked.Holder != "alice" {
		t.Fatalf("b's claim = %q blocked=%+v, want held by alice", status, blocked)
	}
	// a's release frees the item for b.
	if status, _ := a.Release("scanner", "myorg/repo1", 7, "alice"); status != "released" {
		t.Fatalf("release = %q", status)
	}
	if _, status, _ := b.Claim("scanner", "myorg/repo1", 7, "issue_lane", "bob"); status != "claimed" {
		t.Fatalf("claim after the other store's release = %q, want claimed", status)
	}
}

// TestLaneClaimLedgerKeepsSettlementsAndReleaseAudit pins that the post-push
// settlement and the release record outlive the process that wrote them.
func TestLaneClaimLedgerKeepsSettlementsAndReleaseAudit(t *testing.T) {
	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	a := newClankerLaneClaimStore()
	a.setLedgerPath(path)
	if _, status, _ := a.Claim("ci-maintainer", "myorg/repo1", 9, "ci_queue", "alice"); status != "claimed" {
		t.Fatalf("claim = %q", status)
	}
	status, _, settled := a.ReleaseWithOutcome("ci-maintainer", "myorg/repo1", 9, "alice", "completed", clankerLaneReleaseHeadPushed, "head1")
	if status != "released" || !settled {
		t.Fatalf("release = %q settled=%v", status, settled)
	}

	b := newClankerLaneClaimStore()
	b.setLedgerPath(path)
	if !b.settledFor("ci-maintainer", "myorg/repo1", 9, "head1") {
		t.Fatal("settlement did not survive the restart")
	}
	releases := b.Releases()
	if len(releases) != 1 || releases[0].Holder != "alice" || releases[0].Outcome != "completed" {
		t.Fatalf("release audit after restart = %+v", releases)
	}
}

// TestLaneClaimRowDistinguishesStaleRecord pins the row contract: a lapsed
// claim is still REPORTED with its holder and its past expiry (a worker can
// tell a stale record from a real holder without attempting a claim), it is
// not live, and the next claim takes the item.
func TestLaneClaimRowDistinguishesStaleRecord(t *testing.T) {
	store := newClankerLaneClaimStore()
	base := time.Now()
	store.now = func() time.Time { return base }
	if _, status, _ := store.Claim("scanner", "myorg/repo1", 7, "issue_lane", "alice"); status != "claimed" {
		t.Fatalf("claim = %q", status)
	}

	after := base.Add(clankerLaneClaimTTL + time.Minute)
	store.now = func() time.Time { return after }
	rec, ok := store.claimRecord("scanner", "myorg/repo1", 7)
	if !ok || rec.Holder != "alice" {
		t.Fatalf("lapsed record vanished: %+v ok=%v", rec, ok)
	}
	if !rec.ExpiresAt.Before(after) {
		t.Fatalf("lapsed record expiry %v must be before %v", rec.ExpiresAt, after)
	}
	if _, held := store.liveClaim("scanner", "myorg/repo1", 7); held {
		t.Fatal("lapsed claim is not live")
	}
	if _, status, _ := store.Claim("scanner", "myorg/repo1", 7, "issue_lane", "bob"); status != "claimed" {
		t.Fatalf("claim past a lapsed record = %q, want claimed", status)
	}
	if rec, ok := store.claimRecord("scanner", "myorg/repo1", 7); !ok || rec.Holder != "bob" {
		t.Fatalf("record after takeover = %+v ok=%v, want bob", rec, ok)
	}
}

// TestRoleWorkGETReportsHolderAcrossServers pins the reported symptom end to
// end: an item claimed through one server's claim endpoint is reported with
// its holder by a second server sharing the contributors data directory —
// the "restart" — instead of claimed_by "-".
func TestRoleWorkGETReportsHolderAcrossServers(t *testing.T) {
	issues := []map[string]any{
		{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1",
			"labels": []any{"stage/010-actionable"}},
	}
	first := roleWorkTestServer(t, issues...)
	claimRec := roleWorkPost(t, first, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1})
	if claimRec.Code != http.StatusOK {
		t.Fatalf("claim status %d: %s", claimRec.Code, claimRec.Body.String())
	}
	var claimBody map[string]any
	if err := json.Unmarshal(claimRec.Body.Bytes(), &claimBody); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if claimBody["status"] != "claimed" {
		t.Fatalf("claim status = %v", claimBody["status"])
	}

	// The second server shares the contributors data directory (both were
	// built under this test's HIVE_CONTRIBUTORS_DIR), so its lane reads the
	// same durable ledger.
	second := roleWorkTestServer(t, issues...)
	rec := roleWorkGet(t, second, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Items) != 1 || resp.Items[0].ClaimedBy != "alice" || resp.Items[0].ClaimExpiresAt.IsZero() {
		t.Fatalf("held item should be reported as held by alice: %+v", resp.Items)
	}
	// And a claim through the second server is refused by name, not taken.
	refused := roleWorkPost(t, second, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1, "instance": "worker-2"})
	if refused.Code != http.StatusConflict {
		t.Fatalf("second worker's claim = %d %s, want 409", refused.Code, refused.Body.String())
	}
}

// TestLaneClaimLedgerLockFailureDoesNotClobberPeers pins that a mutation that
// could not take the file lock stays process-local: it must NOT rewrite the
// shared ledger from a stale view and erase the peer's live claim.
func TestLaneClaimLedgerLockFailureDoesNotClobberPeers(t *testing.T) {
	old := clankerLaneClaimLockWait
	clankerLaneClaimLockWait = 50 * time.Millisecond
	t.Cleanup(func() { clankerLaneClaimLockWait = old })
	// The timed-out lock below is remembered by the lock helper and reported
	// by the health surfaces; forget it so later tests start clean.
	t.Cleanup(filelock.ResetForTest)

	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	a := newClankerLaneClaimStore()
	a.setLedgerPath(path)
	b := newClankerLaneClaimStore()
	b.setLedgerPath(path)
	if _, status, _ := a.Claim("scanner", "myorg/repo1", 7, "issue_lane", "alice"); status != "claimed" {
		t.Fatalf("claim = %q", status)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// A stuck peer holds the lock.
	lf, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	if _, status, _ := b.Claim("scanner", "myorg/repo1", 8, "issue_lane", "bob"); status != "claimed" {
		t.Fatalf("lock-less claim = %q, want a process-local claimed", status)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("lock wait was not bounded")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("a lock-less mutation rewrote the shared ledger:\n%s\n--\n%s", before, after)
	}
	_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
	// alice's claim is still in the file for a fresh reader.
	c := newClankerLaneClaimStore()
	c.setLedgerPath(path)
	if rec, ok := c.claimRecord("scanner", "myorg/repo1", 7); !ok || rec.Holder != "alice" {
		t.Fatalf("alice's claim lost: %+v ok=%v", rec, ok)
	}
}

// TestLaneClaimLedgerUnparseableFileKeepsStateAndHeals pins that a torn or
// corrupt ledger neither drops live holders nor blocks the next persist.
func TestLaneClaimLedgerUnparseableFileKeepsStateAndHeals(t *testing.T) {
	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	a := newClankerLaneClaimStore()
	a.setLedgerPath(path)
	if _, status, _ := a.Claim("scanner", "myorg/repo1", 7, "issue_lane", "alice"); status != "claimed" {
		t.Fatalf("claim = %q", status)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec, ok := a.claimRecord("scanner", "myorg/repo1", 7); !ok || rec.Holder != "alice" {
		t.Fatalf("in-memory claim dropped by a corrupt file: %+v ok=%v", rec, ok)
	}
	if _, status, _ := a.Claim("scanner", "myorg/repo1", 9, "issue_lane", "alice"); status != "claimed" {
		t.Fatalf("claim = %q", status)
	}
	b := newClankerLaneClaimStore()
	b.setLedgerPath(path)
	for _, n := range []int{7, 9} {
		if _, ok := b.claimRecord("scanner", "myorg/repo1", n); !ok {
			t.Fatalf("claim #%d missing after the ledger healed", n)
		}
	}
}

// TestLaneClaimLedgerEmptyClaimKeyBackCompat pins that a record written
// without a claim_key is re-keyed from its role, repo and number.
func TestLaneClaimLedgerEmptyClaimKeyBackCompat(t *testing.T) {
	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	body := `{"version":1,"claims":[{"role":"scanner","repo":"myorg/repo1","number":7,"holder":"alice","expires_at":"` +
		time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	st := newClankerLaneClaimStore()
	st.setLedgerPath(path)
	if rec, ok := st.claimRecord("scanner", "myorg/repo1", 7); !ok || rec.Holder != "alice" {
		t.Fatalf("record = %+v ok=%v, want alice", rec, ok)
	}
}

// TestLaneClaimLedgerConcurrentStoresSerialize pins the flock: many stores
// racing for one item on one ledger produce exactly one winner.
func TestLaneClaimLedgerConcurrentStoresSerialize(t *testing.T) {
	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := 0; i < n; i++ {
		st := newClankerLaneClaimStore()
		st.setLedgerPath(path)
		holder := "w" + strings.Repeat("x", i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, status, _ := st.Claim("scanner", "myorg/repo1", 7, "issue_lane", holder); status == "claimed" {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("%d stores won the same item, want exactly 1", won)
	}
}
