package github

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// hivecommons/hive#25259, #25332: `dupl (report only)` is a
// continue-on-error job. Its red check run must not make a head "definitely
// red" for the review lane. This is the predicate that decides which heads
// go to rework instead of review, and the same one the dashboard band and
// the review queue payload use.

func TestFailingGatingChecksIgnoresReportOnlyCheck(t *testing.T) {
	// The shape #25259 had: v6 has no required-status-check rule, so the
	// required set is known but empty (RequiredChecksKnown true,
	// RequiredChecksAllReported false), and the only failure is dupl.
	reportOnly := PullRequest{
		CIStatus:      "failure",
		FailingChecks: []string{"dupl (report only)"},
		Protection:    &ProtectionFacts{RequiredChecksKnown: true},
	}
	if got := reportOnly.FailingGatingChecks(); got != nil {
		t.Fatalf("gating checks = %v, want none: a report-only check never gates", got)
	}
	if reportOnly.HasFailingGatingCheck() {
		t.Fatal("a report-only failure made the head red")
	}

	// The control: a real failing check beside it is gating, and the
	// report-only one is not named in the reason.
	mixed := PullRequest{
		CIStatus:      "failure",
		FailingChecks: []string{"dupl (report only)", "unit", "coverage-report"},
		Protection:    &ProtectionFacts{RequiredChecksKnown: true},
	}
	if got, want := mixed.FailingGatingChecks(), []string{"unit"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("gating checks = %v, want %v", got, want)
	}
}

// hivecommons/hive#25546: an approved head whose only red check was the
// reporting-only mobile-shots job was returned to its author as "CI failed".
// v6 has no required checks, so the required set was unknown.
func TestFailingGatingChecksIgnoresDashboardScreenshotJobs(t *testing.T) {
	for _, name := range []string{"mobile-shots", "render-evidence"} {
		pr := PullRequest{CIStatus: "failure", FailingChecks: []string{name}}
		if got := pr.FailingGatingChecks(); got != nil {
			t.Errorf("%s: gating checks = %v, want none: the job is reporting-only", name, got)
		}
		pr.FailingChecks = []string{name, "unit"}
		if got, want := pr.FailingGatingChecks(), []string{"unit"}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s beside a real failure: gating checks = %v, want %v", name, got, want)
		}
	}
}

func TestFailingGatingChecksFollowsTheRequiredSet(t *testing.T) {
	requiredRed := PullRequest{
		CIStatus:      "failure",
		FailingChecks: []string{"build"},
		Protection:    &ProtectionFacts{RequiredChecksKnown: true, FailingRequiredChecks: []string{"build"}},
	}
	if got, want := requiredRed.FailingGatingChecks(), []string{"build"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("gating checks = %v, want %v", got, want)
	}

	// Every required check reported and passing: any remaining failure is
	// non-required, so the head is not red.
	nonRequiredOnly := PullRequest{
		CIStatus:      "failure",
		FailingChecks: []string{"Playwright"},
		Protection: &ProtectionFacts{
			RequiredChecksKnown:       true,
			RequiredChecksAllReported: true,
		},
	}
	if nonRequiredOnly.HasFailingGatingCheck() {
		t.Fatalf("non-required failure made the head red: %v", nonRequiredOnly.FailingGatingChecks())
	}

	// A required check that is itself advisory (a ruleset naming a
	// continue-on-error job) still does not gate.
	advisoryRequired := PullRequest{
		CIStatus:      "failure",
		FailingChecks: []string{"mutation"},
		Protection:    &ProtectionFacts{RequiredChecksKnown: true, FailingRequiredChecks: []string{"mutation"}},
	}
	if advisoryRequired.HasFailingGatingCheck() {
		t.Fatalf("advisory required check made the head red: %v", advisoryRequired.FailingGatingChecks())
	}
}

func TestFailingGatingChecksIgnoresRunningChecks(t *testing.T) {
	pending := PullRequest{CIStatus: "pending", CIChecksRunning: true}
	if pending.HasFailingGatingCheck() {
		t.Fatal("a running head read as red")
	}
	// A shard failed while others still report: the failure is definite
	// evidence and is still gating.
	failedButRunning := PullRequest{
		CIStatus:        "failure",
		FailingChecks:   []string{"unit"},
		CIChecksRunning: true,
	}
	if !failedButRunning.HasFailingGatingCheck() {
		t.Fatal("a definite failure beside running shards read as pending")
	}
}

// The review queue payload says a red head is not waiting on a reviewer.
func TestBuildReviewQueueReportsRedHeadAsReworkRequired(t *testing.T) {
	opened := reviewQueueTestNow.Add(-2 * time.Hour)
	prs := []PullRequest{
		{
			Repo: "acme/app", Number: 20, Title: "fix: nil dereference",
			Author: "alice", HeadSHA: "aaa", CIStatus: "failure",
			FailingChecks: []string{"unit", "lint"},
			// No required-check rule: the empty required set is the
			// unprotected-branch case.
			Protection: &ProtectionFacts{RequiredChecksKnown: true},
			CreatedAt:  opened,
		},
		{
			Repo: "acme/app", Number: 21, Title: "fix: another nil dereference",
			Author: "alice", HeadSHA: "bbb", CIStatus: "failure",
			FailingChecks: []string{"dupl (report only)"},
			Protection:    &ProtectionFacts{RequiredChecksKnown: true},
			CreatedAt:     opened,
		},
	}
	q := BuildReviewQueue(prs, ReviewQueueOptions{Now: reviewQueueTestNow})

	red := findEntry(t, q, "acme/app", 20)
	if red.ReviewState != ReviewQueueStateReworkRequired {
		t.Fatalf("review_state = %q, want %q", red.ReviewState, ReviewQueueStateReworkRequired)
	}
	if !hasReason(red, "rework-required: unit, lint") {
		t.Fatalf("reasons = %v, want the rework reason naming the gating checks", red.Reasons)
	}

	reportOnly := findEntry(t, q, "acme/app", 21)
	if reportOnly.ReviewState != "" {
		t.Fatalf("report-only head review_state = %q, want empty: it is reviewable", reportOnly.ReviewState)
	}
	if !hasReason(reportOnly, "not gating") {
		t.Fatalf("reasons = %v, want the advisory note", reportOnly.Reasons)
	}
	if strings.Contains(strings.Join(reportOnly.Reasons, "|"), ReviewQueueStateReworkRequired) {
		t.Fatalf("report-only head reported as rework: %v", reportOnly.Reasons)
	}
}
