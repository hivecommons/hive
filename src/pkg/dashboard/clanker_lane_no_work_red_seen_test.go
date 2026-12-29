package dashboard

import (
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Observed 2026-12-29 on hivecommons/hive#27893 (hive v6): all six red checks
// had failed before a worker was handed the pull request, the worker named them
// in its report, and the report was later lifted with "CI finished red after the
// worker looked". The stored reading was taken while some check still ran.
func TestReportKeepsStandingWhenItsRedFailedBeforeOtherChecksFinished(t *testing.T) {
	s := noWorkLaneTestServer(t)
	running := ghpkg.PullRequest{Number: 25724, Author: "clubanderson", HeadSHA: "aaa", CIStatus: "failure", CIChecksRunning: true,
		FailingChecks: []string{"coverage", "test"}, Labels: []string{"stage/072-returned-to-contributor", "author/clanker"}}
	listPR(s, running)
	if noWork := noWorkRelease(t, s, 25724, map[string]any{"outcome": "no_work_needed", "reason": "coverage and test also fail on the base"}); noWork["withheld"] != true {
		t.Fatalf("no_work = %v", noWork)
	}
	settled := running
	settled.CIChecksRunning = false
	listPR(s, settled)
	if _, held := s.laneNoWorkWithheld(s.clankerLaneClaims(), "hivecommons/hive", 25724, "aaa", "", ""); !held {
		t.Fatal("a red the report was made with lifted it")
	}
	// A check that fails later is still news.
	more := settled
	more.FailingChecks = []string{"coverage", "lint", "test"}
	listPR(s, more)
	if _, held := s.laneNoWorkWithheld(s.clankerLaneClaims(), "hivecommons/hive", 25724, "aaa", "", ""); held {
		t.Fatal("a check that failed after the report is still withheld")
	}
}
