package dashboard

import (
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/filelock"
)

// The lane claim ledger takes its lock through the shared helper: a lock held
// elsewhere past its wait leaves the mutation process-local (nil unlock, lock
// not marked held), and a free lock is taken and released.
func TestLaneClaimLedgerLockUsesTheSharedBoundedHelper(t *testing.T) {
	st := newClankerLaneClaimStore()
	st.path = filepath.Join(t.TempDir(), "clanker-lane-claims.json")
	filelock.ResetForTest()
	filelock.MarkBusyForTest(st.path + ".lock")
	t.Cleanup(filelock.ResetForTest)
	st.mu.Lock()
	unlock := st.lockLedgerLocked()
	held := st.lockHeld
	st.mu.Unlock()
	if unlock != nil || held {
		t.Fatal("a busy ledger lock must leave the claim process-local")
	}
	health := filelock.Health()
	if len(health) != 1 || health[0].File != "clanker-lane-claims.json.lock" || !health[0].Busy {
		t.Fatalf("the busy ledger lock must be visible to health: %+v", health)
	}

	filelock.ResetForTest()
	st.mu.Lock()
	unlock = st.lockLedgerLocked()
	held = st.lockHeld
	if unlock != nil {
		unlock()
	}
	released := !st.lockHeld
	st.mu.Unlock()
	if unlock == nil || !held || !released {
		t.Fatalf("a free ledger lock must be taken and released: unlock=%v held=%v released=%v", unlock != nil, held, released)
	}
}
