package crux

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestBackendAuthRunbookCoversEveryStatus holds the recovery runbook to the
// statuses an operator can actually see: one with no remedy row leaves them
// guessing during an outage.
func TestBackendAuthRunbookCoversEveryStatus(t *testing.T) {
	src, err := os.ReadFile("backend_auth.go")
	if err != nil {
		t.Fatal(err)
	}
	statuses := regexp.MustCompile(`(?m)^\s*BackendAuth\w+\s*=\s*"([^"]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(statuses) == 0 {
		t.Fatal("no backend-auth statuses found in backend_auth.go")
	}
	doc, err := os.ReadFile(filepath.Join("..", "docs", "backend-auth-recovery-runbook.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range statuses {
		if m[1] == BackendAuthOK {
			continue
		}
		if !strings.Contains(string(doc), "\n| `"+m[1]+"` |") {
			t.Errorf("runbook has no remedy row for backendAuthStatus %q", m[1])
		}
	}
	// /api/status is not a public path, so a bare curl is refused.
	for _, line := range strings.Split(string(doc), "\n") {
		if strings.HasPrefix(line, "curl ") && strings.Contains(line, "/api/status") &&
			!strings.Contains(line, "Authorization: Bearer") {
			t.Errorf("runbook command sends no dashboard token: %s", line)
		}
	}
}
