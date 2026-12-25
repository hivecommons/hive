package review

import (
	"path/filepath"
	"testing"
)

// The verdicts and dispatch-state paths are package-level test seams, and
// background goroutines keep reading them after their own test returns: the
// dashboard's status sweeps (spawned by UpdateStatusIfFresh during
// TestStatusCodeScanningAbsentWhenOff) read them through
// LoadArtifact/LoadDispatchState after that test has finished, so the next
// test's fixture redirect raced them under the shuffled -race suite (run
// 51717570375, hivecommons/hive#26892). Redirecting the seams must be safe
// against those lingering readers.
func TestPathRedirectIsSafeForBackgroundReaders(t *testing.T) {
	dir := t.TempDir()
	defer SetDispatchStatePathForTest(filepath.Join(dir, "review-dispatch-state.json"))()
	defer SetVerdictsPathForTest(filepath.Join(dir, "review-verdicts.json"))()

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			// The same defaulting reads the leaked sweeps run: the empty
			// path resolves through the package vars, and a missing file
			// falls back to the legacy vars, so all four reads happen.
			_, _ = LoadArtifact("")
			_, _ = LoadDispatchState("")
		}
	}()
	// Flip the seams while the background reader runs: against unguarded
	// vars the race detector flags the reads above versus these writes.
	for i := 0; i < 100; i++ {
		SetVerdictsPathForTest(filepath.Join(dir, "review-verdicts.json"))
		SetLegacyVerdictsPathForTest(filepath.Join(dir, "legacy-review-verdicts.json"))
		SetDispatchStatePathForTest(filepath.Join(dir, "review-dispatch-state.json"))
		SetLegacyDispatchStatePathForTest(filepath.Join(dir, "legacy-review-dispatch-state.json"))
	}
	close(stop)
	<-done
}
