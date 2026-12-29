package github

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// CI pipes every Go test log through grep. Without -a, grep takes the log for a
// binary file at the first NUL byte a test prints, and drops every line after
// it: the failure message and the results of all later tests. Observed
// 2026-12-28 on hivecommons/hive#27750.
func TestCITestLogFilterKeepsBinaryOutput(t *testing.T) {
	dir := filepath.Join(filepath.Dir(integrationWorkflowSourcePath(t)), "../../..", ".github/workflows")
	for _, file := range []string{"v2-tests.yml", "integration-technical-v2-tests.yml", "integration-candidate.yml"} {
		body, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		bad := strings.Count(string(body), "grep --line-buffered")
		good := strings.Count(string(body), "grep -a --line-buffered")
		if bad != 0 || good == 0 {
			t.Fatalf("%s: %d test log filters lose the log after a NUL byte (grep without -a), %d keep it", file, bad, good)
		}
	}
}
