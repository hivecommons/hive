package policies

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The hive waits for a blocker only when the report starts with it, so every
// text that tells a lane worker how to report "blocked" has to say so.
func TestLaneWorkersAreToldToNameTheBlocker(t *testing.T) {
	const want = "blocked <owner/repo>#<n> <why>"
	for _, path := range []string{
		filepath.Join("..", "..", "policies", "scanner.md"),
		filepath.Join("defaults", "scanner.md"),
		filepath.Join("..", "..", "..", "bin", "scanner-worker.sh"),
		filepath.Join("..", "..", "..", "bin", "reviewer-farm.sh"),
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if !strings.Contains(string(data), want) {
			t.Errorf("%s does not say %q", path, want)
		}
	}
}
