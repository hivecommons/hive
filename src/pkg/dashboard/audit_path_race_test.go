package dashboard

import (
	"path/filepath"
	"testing"
)

// The audit log path is a package-level test seam, and background goroutines
// keep reading it after their own test returns: the stall-fallback sweep
// spawned by UpdateStatusIfFresh reads it through HasOnDiskLog after
// TestStandbyAutoDispatchUsesAcceptedFreshStatusQueue has finished, so a
// later test redirecting the seam raced it under the shuffled -race suite
// (run 50892486875, TestPlanCheckpointDisabledAutoApprovesAndAdvances).
// Redirecting the seam must be safe against those lingering readers.
func TestAuditLogPathRedirectIsSafeForBackgroundReaders(t *testing.T) {
	dir := t.TempDir()
	restore := setAuditLogPathForTest(filepath.Join(dir, "audit.jsonl"))
	defer restore()

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		a := &AuditLog{}
		for {
			select {
			case <-stop:
				return
			default:
			}
			a.HasOnDiskLog("")
			if _, err := VerifyAuditLog(""); err != ErrNoAuditLog {
				t.Errorf("VerifyAuditLog on an empty dir = %v, want ErrNoAuditLog", err)
				return
			}
		}
	}()
	// Flip the seam while the background reader runs: against an unguarded
	// var the race detector flags the read in HasOnDiskLog versus this write.
	for i := 0; i < 100; i++ {
		setAuditLogPathForTest(filepath.Join(dir, "audit.jsonl"))
	}
	close(stop)
	<-done
}
