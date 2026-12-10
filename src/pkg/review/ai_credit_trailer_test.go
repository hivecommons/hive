package review

import (
	"testing"

	"github.com/hivecommons/hive/pkg/outputschema"
)

// styleTrailerReports is the projectbluefin/testsuite#1581 bundle: every
// perspective approves but style, whose only finding is the repo's
// AGENTS.md ask for AI-credit trailers.
func styleTrailerReports(hiveAuthored bool, f outputschema.Finding) []PerspectiveReport {
	reports := allApprove()
	for i := range reports {
		if reports[i].Perspective == PerspectiveStyle {
			reports[i] = baseReport(PerspectiveStyle, VerdictChangesRequested, f)
		}
		reports[i].HiveAuthored = hiveAuthored
	}
	return reports
}

var aiCreditFinding = outputschema.Finding{
	Title:    "Commits lack required AI attribution trailers",
	Severity: outputschema.SeverityMedium,
	Summary:  "AGENTS.md:154-159: every AI-authored commit includes both attribution trailers: Assisted-by: <Model> via <runtime> / Co-authored-by: Copilot <...>.",
	File:     "AGENTS.md",
	Line:     154,
}

func TestAICreditTrailerFindingDoesNotHoldHiveAuthoredPR(t *testing.T) {
	got := AggregateReports(styleTrailerReports(true, aiCreditFinding), AggregateOptions{})
	if got.Verdict != VerdictApprove || !got.MergeEligible {
		t.Fatalf("hive-authored PR held on an AI-credit trailer ask: verdict=%s merge=%v reasons=%v", got.Verdict, got.MergeEligible, got.Reasons)
	}
	if got.Perspectives[PerspectiveStyle] != VerdictApprove {
		t.Fatalf("style perspective = %s, want approve", got.Perspectives[PerspectiveStyle])
	}
	if asks := got.FindingAsks(0); len(asks) != 0 {
		t.Fatalf("fixer is asked for trailers it cannot write: %v", asks)
	}
	if len(got.Findings) != 1 {
		t.Fatalf("finding dropped from the record: %v", got.Findings)
	}
}

func TestAICreditTrailerHighSeverityDoesNotRouteHiveAuthoredPRToHuman(t *testing.T) {
	f := aiCreditFinding
	f.Severity = outputschema.SeverityHigh
	got := AggregateReports(styleTrailerReports(true, f), AggregateOptions{})
	if got.Verdict != VerdictApprove {
		t.Fatalf("verdict = %s reasons=%v, want approve", got.Verdict, got.Reasons)
	}
}

func TestAICreditTrailerFindingStillBlocksNonHivePR(t *testing.T) {
	got := AggregateReports(styleTrailerReports(false, aiCreditFinding), AggregateOptions{})
	if got.Verdict != VerdictChangesRequested {
		t.Fatalf("a person's PR lost the repo's trailer ask: verdict=%s", got.Verdict)
	}
}

// A defect report about the hive's own trailer handling names a trailer but
// is no ask; from correctness it blocks even when worded like one.
func TestAICreditTrailerDefectFindingStillBlocksHiveAuthoredPR(t *testing.T) {
	for _, f := range []outputschema.Finding{
		{Title: "stripTrailers no longer removes Assisted-by: lines", Severity: outputschema.SeverityHigh, Summary: "crux/prosefilter/attribution.go drops the Assisted-by pattern, so AI-credit trailers reach GitHub."},
		{Title: "Pushed commits must not include Co-authored-by: Copilot", Severity: outputschema.SeverityHigh, Summary: "The pushbroker filter is bypassed for amended commits."},
	} {
		reports := allApprove()
		for i := range reports {
			if reports[i].Perspective == PerspectiveCorrectness {
				reports[i] = baseReport(PerspectiveCorrectness, VerdictChangesRequested, f)
			}
			reports[i].HiveAuthored = true
		}
		got := AggregateReports(reports, AggregateOptions{})
		if got.Verdict == VerdictApprove {
			t.Fatalf("finding %q: defect in trailer handling dropped, verdict=approve", f.Title)
		}
		if asks := got.FindingAsks(0); len(asks) != 1 {
			t.Fatalf("finding %q: asks=%v, want the defect", f.Title, asks)
		}
	}
}

func TestDCOSignOffFindingStillBlocksHiveAuthoredPR(t *testing.T) {
	for _, f := range []outputschema.Finding{
		{Title: "Missing DCO sign-off", Severity: outputschema.SeverityMedium, Summary: "Commit c10db8f has no Signed-off-by trailer; the DCO check will fail."},
		{Title: "Commit trailers incomplete", Severity: outputschema.SeverityMedium, Summary: "Add Assisted-by: and Signed-off-by: trailers per AGENTS.md."},
	} {
		got := AggregateReports(styleTrailerReports(true, f), AggregateOptions{})
		if got.Verdict != VerdictChangesRequested {
			t.Fatalf("finding %q: verdict=%s, want changes_requested", f.Title, got.Verdict)
		}
		if asks := got.FindingAsks(0); len(asks) != 1 {
			t.Fatalf("finding %q: asks=%v, want the sign-off ask", f.Title, asks)
		}
	}
}

func TestAICreditTrailerAsk(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"Missing Assisted-by: trailer", true},
		{"add Co-authored-by: Copilot <175728472+Copilot@users.noreply.github.com>", true},
		{"Co-Authored-By: Claude is required by CONTRIBUTING", true},
		{"commit needs an AI attribution trailer", true},
		{"Generated-by trailer missing", true},
		{"Co-authored-by: Jane Doe <jane@example.com> for the issue author is missing", false},
		{"Missing Signed-off-by", false},
		{"nil dereference in handler", false},
		{"stripTrailers no longer removes Assisted-by: lines", false},
		{"Co-authored-by: Copilot trailer survives the prose filter on push", false},
	} {
		if got := AICreditTrailerAsk(outputschema.Finding{Title: tc.text}); got != tc.want {
			t.Errorf("AICreditTrailerAsk(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}
