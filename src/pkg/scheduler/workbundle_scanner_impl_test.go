package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// withScannerMode configures the scanner and its replica scanner-4 with mode,
// the way an operator's hive.yaml (after replica expansion) does.
func withScannerMode(s *Scheduler, mode string) {
	s.cfg.Agents = map[string]config.AgentConfig{
		"scanner":   {Role: "scanner", Mode: mode},
		"scanner-4": {Role: "scanner", Mode: mode, ReplicaOf: "scanner"},
	}
}

// A scanner instance that can push implements the issues it is offered
// (hivecommons/hive#22685): its kick must bundle correlated children like
// every implementing lane, not offer them as separate rows.
func TestFormatIssueList_PushCapableScannerBundles(t *testing.T) {
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)
	for _, mode := range []string{"ISSUES_AND_PRS", "ISSUES_PRS_MERGE"} {
		for _, agent := range []string{"scanner", "scanner-4"} {
			// A fresh scheduler per holder: the bundle ledger is shared, so a
			// bundle leased to "scanner" would correctly be withheld from
			// "scanner-4" as another holder's living bundle.
			s := newSchedulerWithIoscan(false)
			withScannerMode(s, mode)
			out, _ := s.formatIssueListLeased("scanner", issues, false, &bundleLease{holder: agent})
			if !strings.Contains(out, "WORK PACKAGE") {
				t.Errorf("mode %s, %s: an implementing scanner kick must carry the work package:\n%s", mode, agent, out)
			}
		}
	}
}

// The exemption stays for the scanner's filing/decomposition kicks: a mode
// that cannot push never implements, so it keeps every issue as its own row.
func TestFormatIssueList_FilingScannerDoesNotBundle(t *testing.T) {
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)
	for _, mode := range []string{"ADVISORY", "ISSUES_ONLY"} {
		s := newSchedulerWithIoscan(false)
		withScannerMode(s, mode)
		out, _ := s.formatIssueListLeased("scanner", issues, false, &bundleLease{holder: "scanner-4"})
		if strings.Contains(out, "WORK PACKAGE") {
			t.Errorf("mode %s: a filing scanner must not be handed implementation bundles:\n%s", mode, out)
		}
	}
}

func TestClaimWorkPackage_PushCapableScannerIsRedirected(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	withScannerMode(s, "ISSUES_AND_PRS")
	withSnapshot(s, correlationFixture(t))

	got, ok := s.ClaimWorkPackage("scanner-4", "test-org/console", 102, nil)
	if !ok || got.Root != 100 || len(got.Children) != 2 {
		t.Fatalf("implementing scanner claim = %+v, %v; want the bundle rooted at #100", got, ok)
	}

	withScannerMode(s, "ISSUES_ONLY")
	if got, ok := s.ClaimWorkPackage("scanner-4", "test-org/console", 102, nil); ok {
		t.Fatalf("filing scanner claim must not be redirected; got %+v", got)
	}
}
