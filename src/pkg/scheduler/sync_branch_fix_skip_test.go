package scheduler

import (
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// A forward-merge sync branch is never handed to the fix lane (#29094).
func TestBuildCIFailingListSkipsForwardMergeSyncBranch(t *testing.T) {
	cfg := &config.Config{Project: config.ProjectConfig{Org: "test-org", Repos: []string{"test-org/console"}}}
	s := New(cfg, slog.Default())
	path := overrideCIFailingPath(t)
	data := `{"ci_failing":[` +
		`{"number":91,"repo":"test-org/console","title":"sync","author":"maint","head_sha":"aaaa","head_ref":"sync/v6-to-v7","failing_checks":["dco"],"reachable_action":"push"},` +
		`{"number":92,"repo":"test-org/console","title":"open","author":"maint","head_sha":"cafe","head_ref":"fix/x","failing_checks":["lint"],"reachable_action":"push"}]}`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	out := s.buildCIFailingListForAgent("scanner", nil)
	if strings.Contains(out, "#91 ") {
		t.Fatalf("sync branch listed in the fix queue:\n%s", out)
	}
	if !strings.Contains(out, "#92 ") {
		t.Fatalf("ordinary red PR missing:\n%s", out)
	}
}
